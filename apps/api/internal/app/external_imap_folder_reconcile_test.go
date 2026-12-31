package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

func TestSelectExternalIMAPFolderPreservesCaseSensitiveNames(t *testing.T) {
	folders := []externalIMAPRemoteFolder{
		{Name: "Archive", UIDValidity: 11},
		{Name: "archive", UIDValidity: 22},
	}
	selected, found, ambiguous := selectExternalIMAPFolder(folders, "archive")
	if !found || ambiguous || selected.UIDValidity != 22 {
		t.Fatalf("exact folder selection = (%+v, %v, %v), want lowercase folder", selected, found, ambiguous)
	}
	selected, found, ambiguous = selectExternalIMAPFolder(folders, "ARCHIVE")
	if found || !ambiguous {
		t.Fatalf("case-folded ambiguous selection = (%+v, %v, %v), want ambiguity", selected, found, ambiguous)
	}
	selected, found, ambiguous = selectExternalIMAPFolder(folders[:1], "ARCHIVE")
	if !found || ambiguous || selected.UIDValidity != 11 {
		t.Fatalf("unique compatibility selection = (%+v, %v, %v), want Archive", selected, found, ambiguous)
	}
}

func reconcileTestFolder(t *testing.T, a *App, mailboxID, name, role string) string {
	t.Helper()
	id, err := a.ensureFolder(context.Background(), mailboxID, name)
	if err != nil {
		t.Fatalf("ensure folder %s: %v", name, err)
	}
	return id
}

func reconcileTestState(t *testing.T, a *App, accountID, remoteFolder, localFolderID string, uidValidity uint32) {
	t.Helper()
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(context.Background(), `INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, accountID, remoteFolder, localFolderID, uidValidity, 0, now, now); err != nil {
		t.Fatalf("insert folder state %s: %v", remoteFolder, err)
	}
}

func reconcileTestMapping(t *testing.T, a *App, accountID, remoteFolder string, uidValidity, uid uint32, messageID string) {
	t.Helper()
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(context.Background(), `INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,is_starred,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, accountID, remoteFolder, uidValidity, uid, messageID, "mail_"+messageID, 0, 0, now, now); err != nil {
		t.Fatalf("insert mapping %s: %v", messageID, err)
	}
}

func reconcileTestMessage(t *testing.T, a *App, mailboxID, folderID, messageID string) {
	t.Helper()
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(context.Background(), `INSERT INTO messages(id,mailbox_id,recipient_addr,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,raw_path,folder_id,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "mail_"+messageID, mailboxID, "user@example.test", newID("uid"), "<"+messageID+">", "s", "a@example.test", "[]", now, now, "", "body", "", "", folderID, now, now); err != nil {
		t.Fatalf("insert message %s: %v", messageID, err)
	}
}

// 远端把 Sent 改名成 Sent Items：状态行和映射必须跟着挪到新名字上，
// 本地镜像文件夹还是同一个，不能变成「旧文件夹冻结 + 新空文件夹」。
func TestReconcileExternalIMAPFoldersFollowsRename(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_rename"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "rename", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	localID := reconcileTestFolder(t, a, mailbox.ID, "外部 · Sent", "sent")
	reconcileTestState(t, a, accountID, "Sent", localID, 42)
	reconcileTestMessage(t, a, mailbox.ID, localID, "renamed@example.test")
	reconcileTestMapping(t, a, accountID, "Sent", 42, 5, "renamed@example.test")

	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: accountID, MailboxID: mailbox.ID, StorageMode: externalIMAPStorageLocal}}
	a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{
		{Name: "INBOX", UIDValidity: 1},
		{Name: "Sent Items", UIDValidity: 42},
	})

	var stateFolder, stateLocal string
	if err := a.db.QueryRowContext(ctx, `SELECT remote_folder, local_folder_id FROM external_imap_folder_states WHERE account_id=?`, accountID).Scan(&stateFolder, &stateLocal); err != nil {
		t.Fatalf("folder state missing after rename: %v", err)
	}
	if stateFolder != "Sent Items" || stateLocal != localID {
		t.Fatalf("state must follow the rename and keep the local mirror: folder=%q local=%q", stateFolder, stateLocal)
	}
	var mappingFolder string
	if err := a.db.QueryRowContext(ctx, `SELECT remote_folder FROM external_imap_messages WHERE account_id=? AND uid=5`, accountID).Scan(&mappingFolder); err != nil {
		t.Fatalf("mapping missing after rename: %v", err)
	}
	if mappingFolder != "Sent Items" {
		t.Fatalf("mapping must point at the new remote name, got %q", mappingFolder)
	}
	// 本地文件夹名由下一轮 syncExternalIMAPFolder 就地改；这里它不能被删。
	var folderCount int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE id=?`, localID).Scan(&folderCount); err != nil || folderCount != 1 {
		t.Fatalf("local mirror folder must survive the rename: count=%d err=%v", folderCount, err)
	}
}

// 远端删掉 Archive：状态行与映射必须清掉（否则之后每次移动/删除都打向不存在的
// 文件夹），但本地邮件和本地文件夹是用户数据，必须留下，并标记成已断开。
func TestReconcileExternalIMAPFoldersDetachesDeletedFolder(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_delete"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "delete", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	localID := reconcileTestFolder(t, a, mailbox.ID, "外部 · Archive", "archive")
	reconcileTestState(t, a, accountID, "Archive", localID, 9)
	reconcileTestMessage(t, a, mailbox.ID, localID, "archived@example.test")
	reconcileTestMapping(t, a, accountID, "Archive", 9, 7, "archived@example.test")

	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: accountID, MailboxID: mailbox.ID, StorageMode: externalIMAPStorageLocal}}
	a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{{Name: "INBOX", UIDValidity: 1}})

	var states, mappings, messages int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_folder_states WHERE account_id=?`, accountID).Scan(&states); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?`, accountID).Scan(&mappings); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE folder_id=?`, localID).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if states != 0 || mappings != 0 {
		t.Fatalf("a deleted remote folder must drop its state and mappings: states=%d mappings=%d", states, mappings)
	}
	if messages != 1 {
		t.Fatalf("local copies must be preserved when the remote folder disappears: %d", messages)
	}
	var name string
	if err := a.db.QueryRowContext(ctx, `SELECT name FROM folders WHERE id=?`, localID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(name, externalIMAPDetachedFolderSuffix) {
		t.Fatalf("detached mirror folder must be marked, got %q", name)
	}
}

// 两个目录中的 UID 1 是两封不同的信。远端只剩 B 时，旧 B 是否仍在取决于其代次。
func TestExternalIMAPReconcileExistingTarget(t *testing.T) {
	for _, driver := range []string{databaseDriverSQLite, databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver+"/same-generation", func(t *testing.T) {
			testExternalIMAPReconcileTarget(t, driver, 7, "B")
		})
		t.Run(driver+"/replaced-generation", func(t *testing.T) {
			testExternalIMAPReconcileTarget(t, driver, 8, "A")
		})
	}
}

func testExternalIMAPReconcileTarget(t *testing.T, driver string, oldValidity uint32, live string) {
	var a *App
	var account externalIMAPAccountRecord
	if driver == databaseDriverSQLite {
		a = newTestApp(t)
		stopTestWorkers(a)
		_, account = seedExternalIMAPUIDBatch(t, a, 0)
	} else {
		a = labelFixture(t, driver)
		a.log = slog.Default()
		account = insertExternalIMAPPendingTestAccount(t, a, "remote", "u", "a")
	}
	ctx := t.Context()
	stamp := queueTimestamp(a.now())
	local := map[string]string{}
	cursor := map[string]uint32{"A": 41, "B": 2}
	for name, validity := range map[string]uint32{"A": 7, "B": oldValidity} {
		local[name] = reconcileTestFolder(t, a, account.MailboxID, "Mirror "+name, "")
		if err := a.saveExternalIMAPFolderState(ctx, account.ID, name, local[name], validity, cursor[name], stamp); err != nil {
			t.Fatal(err)
		}
		reconcileTestMessage(t, a, account.MailboxID, local[name], name)
		reconcileTestMapping(t, a, account.ID, name, validity, 1, name)
		if _, err := a.db.Exec(`INSERT INTO external_imap_pending_fetches(account_id,remote_folder,uid_validity,uid,attempts,next_attempt_at,created_at,updated_at)
 VALUES(?,?,?,?,1,?,?,?)`, account.ID, name, validity, cursor[name], stamp, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec(`INSERT INTO external_imap_deleted_messages(account_id,remote_folder,uid_validity,uid,created_at) VALUES(?,?,?,?,?)`, account.ID, name, validity, cursor[name]+1, stamp); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec(`INSERT INTO external_imap_folder_order(account_id,remote_folder,position,created_at) VALUES(?,?,?,?)`, account.ID, name, cursor[name], stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.replaceExternalIMAPHiddenFolders(ctx, account.ID, []string{"A"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{{Name: "B", UIDValidity: 7}})
	}
	states, err := a.externalIMAPFolderStates(ctx, account.ID)
	if err != nil || len(states) != 1 || states[0].RemoteFolder != "B" || states[0].LocalFolderID != local[live] || states[0].UIDValidity != 7 || states[0].LastUID != cursor[live] {
		t.Errorf("expected mirror %s at UID %d, states=%+v err=%v", live, cursor[live], states, err)
	}
	counts, err := a.externalIMAPMirrorFolderCounts(ctx, account, []string{"B"}, true)
	if err != nil || counts["B"] != [2]int{1, 1} {
		t.Errorf("B counts=%v err=%v", counts, err)
	}
	for name, id := range local {
		var folder string
		err := a.db.QueryRow("SELECT f.name FROM messages m JOIN folders f ON f.id=m.folder_id WHERE m.id=? AND f.id=?", "mail_"+name, id).Scan(&folder)
		if err != nil || strings.HasSuffix(folder, externalIMAPDetachedFolderSuffix) != (name != live) {
			t.Errorf("original message %s in folder %q err=%v", name, folder, err)
		}
	}
	for table, uid := range map[string]uint32{"external_imap_messages": 1, "external_imap_pending_fetches": cursor[live], "external_imap_deleted_messages": cursor[live] + 1} {
		var total, matching int
		query := "SELECT COUNT(*),COUNT(CASE WHEN remote_folder='B' AND uid_validity=7 AND uid=? THEN 1 END) FROM " + table + " WHERE account_id=?"
		if err := a.db.QueryRow(query, uid, account.ID).Scan(&total, &matching); err != nil || total != 1 || matching != 1 {
			t.Errorf("%s total=%d matching=%d err=%v", table, total, matching, err)
		}
	}
	var mapped string
	if err := a.db.QueryRow("SELECT local_message_id FROM external_imap_messages WHERE account_id=? AND remote_folder='B' AND uid=1 AND uid_validity=7", account.ID).Scan(&mapped); err != nil || mapped != "mail_"+live {
		t.Errorf("B UID 1 points at %q, want mail_%s err=%v", mapped, live, err)
	}
	hidden, err := a.externalIMAPHiddenFolderSet(ctx, account.ID)
	if err != nil || hidden["A"] || hidden["B"] != (live == "A") {
		t.Errorf("hidden folders=%v err=%v", hidden, err)
	}
	var pos uint32
	if err := a.db.QueryRow("SELECT position FROM external_imap_folder_order WHERE account_id=? AND remote_folder='B'", account.ID).Scan(&pos); err != nil || pos != cursor[live] {
		t.Errorf("B order=%d err=%v", pos, err)
	}
}

func TestExternalIMAPReconcileKeepsSharedMirrorName(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	local := reconcileTestFolder(t, a, account.MailboxID, "Shared", "")
	reconcileTestState(t, a, account.ID, "A", local, 7)
	reconcileTestState(t, a, account.ID, "B", local, 0)
	a.reconcileExternalIMAPFolders(t.Context(), account, []externalIMAPRemoteFolder{{Name: "B", UIDValidity: 7}})
	current, err := a.loadExternalIMAPFolderState(t.Context(), account.ID, "B")
	if err != nil || current.LocalFolderName != "Shared" || current.UIDValidity != 0 {
		t.Fatalf("unknown target generation must keep the shared mirror: %+v err=%v", current, err)
	}
}

func TestExternalIMAPRenameReplacementRollsBackWithStaleSource(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	ctx := t.Context()
	for name, validity := range map[string]uint32{"A": 7, "B": 8} {
		local := reconcileTestFolder(t, a, account.MailboxID, name, "")
		reconcileTestState(t, a, account.ID, name, local, validity)
		reconcileTestMapping(t, a, account.ID, name, validity, 1, name)
	}
	states, err := a.externalIMAPFolderStates(ctx, account.ID)
	if err != nil || len(states) != 2 {
		t.Fatalf("states=%v err=%v", states, err)
	}
	src, dst := states[0], states[1]
	if src.RemoteFolder != "A" {
		src, dst = dst, src
	}
	if _, err := a.db.Exec("UPDATE external_imap_folder_states SET last_uid=9 WHERE account_id=? AND remote_folder='A'", account.ID); err != nil {
		t.Fatal(err)
	}
	a.renameExternalIMAPFolderState(ctx, account, src, "B", &dst)
	current, err := a.loadExternalIMAPFolderState(ctx, account.ID, "B")
	if err != nil || current.LocalFolderID != dst.LocalFolderID || current.LocalFolderName != "B" || current.UIDValidity != 8 || !a.externalIMAPRemoteMessageExists(ctx, account.ID, "B", 8, 1) {
		t.Fatalf("replacement must roll back old B: %+v err=%v", current, err)
	}
}

// LIST 返回空列表多半是服务器抽风，不是「文件夹全被删了」：这时必须一个都不动。
func TestReconcileExternalIMAPFoldersIgnoresEmptyListing(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_empty_list"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "empty", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	localID := reconcileTestFolder(t, a, mailbox.ID, "外部 · INBOX", "inbox")
	reconcileTestState(t, a, accountID, "INBOX", localID, 3)
	reconcileTestMapping(t, a, accountID, "INBOX", 3, 1, "keep@example.test")

	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: accountID, MailboxID: mailbox.ID, StorageMode: externalIMAPStorageLocal}}
	a.reconcileExternalIMAPFolders(ctx, account, nil)

	var states, mappings int
	_ = a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_folder_states WHERE account_id=?`, accountID).Scan(&states)
	_ = a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?`, accountID).Scan(&mappings)
	if states != 1 || mappings != 1 {
		t.Fatalf("empty listing must not delete anything: states=%d mappings=%d", states, mappings)
	}
}

func TestMergeDetachedExternalIMAPFolderPreservesMappedDuplicateOnly(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	target := reconcileTestFolder(t, a, mailbox.ID, "外部 · Archive", "archive")
	orphan := reconcileTestFolder(t, a, mailbox.ID, "外部 · Archive（远端已删除）", "")
	now := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES('ximap_merge',?,?,?,'imap.example.test',993,?,'remote@example.test','ciphertext',?,1,1,'idle',?,?)`, mailbox.UserID, mailbox.ID, "merge", externalIMAPTLS, externalIMAPStorageLocal, now, now); err != nil {
		t.Fatal(err)
	}
	reconcileTestMessage(t, a, mailbox.ID, orphan, "mapped@example.test")
	reconcileTestMessage(t, a, mailbox.ID, orphan, "duplicate@example.test")
	reconcileTestMessage(t, a, mailbox.ID, orphan, "ordinary@example.test")
	reconcileTestMapping(t, a, "ximap_merge", "Archive", 7, 1, "mapped@example.test")

	a.mergeDetachedExternalIMAPFolder(context.Background(), target, orphan, "外部 · Archive（远端已删除）", mailbox.ID, map[string]bool{
		"mail_mapped@example.test":    true,
		"mail_duplicate@example.test": true,
	})

	var targetCount, duplicateCount, orphanCount int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE folder_id=?`, target).Scan(&targetCount); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, "mail_duplicate@example.test").Scan(&duplicateCount); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM folders WHERE id=?`, orphan).Scan(&orphanCount); err != nil {
		t.Fatal(err)
	}
	if targetCount != 2 || duplicateCount != 0 || orphanCount != 0 {
		t.Fatalf("merge target=%d duplicate=%d orphan=%d, want 2, 0, 0", targetCount, duplicateCount, orphanCount)
	}
}

func BenchmarkExternalIMAPRenameOverlap(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	_, account := seedExternalIMAPUIDBatch(b, a, 1000)
	src, dst := "INBOX", "Renamed"
	if err := a.saveExternalIMAPFolderState(b.Context(), account.ID, src, "", 7, 1000, queueTimestamp(a.now())); err != nil {
		b.Fatal(err)
	}
	var total int64
	for b.Loop() {
		b.StopTimer()
		if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at)
 SELECT account_id,?,uid_validity,uid,'copy-'||uid,created_at,updated_at FROM external_imap_messages WHERE account_id=? AND remote_folder=?`, dst, account.ID, src); err != nil {
			b.Fatal(err)
		}
		states, err := a.externalIMAPFolderStates(b.Context(), account.ID)
		if err != nil || len(states) != 1 || states[0].RemoteFolder != src {
			b.Fatalf("states=%v err=%v", states, err)
		}
		calls.Store(0)
		b.StartTimer()
		a.renameExternalIMAPFolderState(b.Context(), account, states[0], dst, nil)
		total += calls.Load()
		src, dst = dst, src
	}
	b.ReportMetric(float64(total)/float64(b.N), "sql/op")
	var kept int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_messages WHERE remote_folder=? AND local_message_id=''`, src).Scan(&kept); err != nil || kept != 500 {
		b.Fatalf("kept=%d err=%v", kept, err)
	}
}

func TestExternalIMAPRenameConflictsScopedAndAtomic(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	_, account := seedExternalIMAPUIDBatch(t, a, 1000)
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at)
 SELECT account_id,'New',uid_validity,uid,'copy-'||uid,created_at,updated_at FROM external_imap_messages WHERE account_id=?`, account.ID); err != nil {
		t.Fatal(err)
	}
	reconcileTestMapping(t, a, account.ID, "New", 8, 1, "other-validity")
	reconcileTestMapping(t, a, account.ID, "New", 7, 2, "other-uid")
	reconcileTestMapping(t, a, account.ID, "Other", 7, 1, "other-folder")
	tx, err := a.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	calls.Store(0)
	ids, err := a.deleteExternalIMAPRenameConflicts(t.Context(), tx, account.ID, "INBOX", "New")
	if err != nil || len(ids) != 500 || !ids["copy-1"] || !ids["copy-999"] || calls.Load() != 1 {
		t.Fatalf("IDs=%d SQL=%d err=%v", len(ids), calls.Load(), err)
	}
	var kept int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM external_imap_messages WHERE remote_folder='INBOX' OR local_message_id LIKE 'mail_%'`).Scan(&kept); err != nil || kept != 503 {
		t.Fatalf("kept=%d err=%v", kept, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_messages WHERE remote_folder='New'`).Scan(&kept); err != nil || kept != 502 {
		t.Fatalf("rollback count=%d err=%v", kept, err)
	}
}

func TestExternalIMAPRenameMergesPendingTombstonesAndPreferences(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	ctx := t.Context()
	local := reconcileTestFolder(t, a, account.MailboxID, "Old mirror", "")
	reconcileTestState(t, a, account.ID, "Old", local, 7)
	stamp := queueTimestamp(a.now())
	for _, name := range []string{"Old", "New"} {
		start := 1
		if name == "New" {
			start = 2
		}
		for uid := start; uid <= start+1; uid++ {
			if _, err := a.db.Exec(`INSERT INTO external_imap_pending_fetches(account_id,remote_folder,uid_validity,uid,attempts,next_attempt_at,created_at,updated_at) VALUES(?,?,7,?,?,?,?,?)`, account.ID, name, uid, start, stamp, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`INSERT INTO external_imap_deleted_messages(account_id,remote_folder,uid_validity,uid,created_at) VALUES(?,?,7,?,?)`, account.ID, name, uid+10, stamp); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := a.replaceExternalIMAPHiddenFolders(ctx, account.ID, []string{"New"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO external_imap_folder_order(account_id,remote_folder,position,created_at) VALUES(?,'Old',2,?)", account.ID, stamp); err != nil {
		t.Fatal(err)
	}
	a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{{Name: "New", UIDValidity: 7}})
	for table, want := range map[string]int{"external_imap_pending_fetches": 3, "external_imap_deleted_messages": 3, "external_imap_hidden_folders": 1, "external_imap_folder_order": 1, "external_imap_folder_states": 1} {
		var old, current int
		if err := a.db.QueryRow("SELECT COUNT(CASE WHEN remote_folder='Old' THEN 1 END), COUNT(CASE WHEN remote_folder='New' THEN 1 END) FROM "+table+" WHERE account_id=?", account.ID).Scan(&old, &current); err != nil || old != 0 || current != want {
			t.Errorf("%s old=%d new=%d want=%d err=%v", table, old, current, want, err)
		}
	}
	var attempts int
	if err := a.db.QueryRow("SELECT attempts FROM external_imap_pending_fetches WHERE account_id=? AND remote_folder='New' AND uid=2", account.ID).Scan(&attempts); err != nil || attempts != 2 {
		t.Errorf("target retry attempts=%d err=%v", attempts, err)
	}
}

// 两个实例读到了同一份目录。晚到的改名、解除关联不能清掉已经迁移的镜像。
func TestExternalIMAPReconcileStaleSource(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	ctx := t.Context()
	for _, action := range []string{"repeat-rename", "late-detach", "advanced-cursor", "new-generation"} {
		t.Run(action, func(t *testing.T) {
			src, dst := "Old-"+action, "New-"+action
			local := reconcileTestFolder(t, a, account.MailboxID, src, "")
			reconcileTestState(t, a, account.ID, src, local, 7)
			reconcileTestMapping(t, a, account.ID, src, 7, 1, action)
			states, err := a.externalIMAPFolderStates(ctx, account.ID)
			if err != nil {
				t.Fatal(err)
			}
			var stale externalIMAPFolderStateRow
			for _, state := range states {
				if state.RemoteFolder == src {
					stale = state
				}
			}
			if stale.LocalFolderID != local {
				t.Fatal("missing source snapshot")
			}
			want := dst
			validity, last := uint32(7), uint32(0)
			switch action {
			case "repeat-rename", "late-detach":
				a.renameExternalIMAPFolderState(ctx, account, stale, dst, nil)
			case "advanced-cursor", "new-generation":
				want = src
				if action == "advanced-cursor" {
					last = 4
				} else {
					validity = 8
				}
				if _, err := a.db.Exec("UPDATE external_imap_folder_states SET uid_validity=?,last_uid=? WHERE account_id=? AND remote_folder=?", validity, last, account.ID, src); err != nil {
					t.Fatal(err)
				}
			}
			if action == "late-detach" || action == "new-generation" {
				a.detachExternalIMAPFolder(ctx, account, stale)
			} else {
				a.renameExternalIMAPFolderState(ctx, account, stale, dst, nil)
			}
			current, err := a.loadExternalIMAPFolderState(ctx, account.ID, want)
			if err != nil || !current.present || current.LocalFolderID != local || current.LocalFolderName != src || current.LastUID != last || current.UIDValidity != validity {
				t.Errorf("stale %s changed mirror: %+v err=%v", action, current, err)
			}
			var mapped string
			if err := a.db.QueryRow("SELECT remote_folder FROM external_imap_messages WHERE account_id=? AND message_id=?", account.ID, action).Scan(&mapped); err != nil || mapped != want {
				t.Errorf("mapping=%q want=%q err=%v", mapped, want, err)
			}
		})
	}
}

func TestExternalIMAPRenameRechecksTarget(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	ctx := t.Context()
	for _, name := range []string{"Old", "New"} {
		local := reconcileTestFolder(t, a, account.MailboxID, name, "")
		reconcileTestState(t, a, account.ID, name, local, 7)
		reconcileTestMapping(t, a, account.ID, name, 7, 1, name)
	}
	states, err := a.externalIMAPFolderStates(ctx, account.ID)
	if err != nil || len(states) != 2 {
		t.Fatalf("snapshot=%v err=%v", states, err)
	}
	src, dst := states[0], states[1]
	if src.RemoteFolder != "Old" {
		src, dst = dst, src
	}
	if _, err := a.db.Exec("UPDATE external_imap_folder_states SET last_uid=9 WHERE account_id=? AND remote_folder='New'", account.ID); err != nil {
		t.Fatal(err)
	}
	// 快照中目标不存在、目标已推进时，都不得删除新状态。
	for _, previous := range []*externalIMAPFolderStateRow{nil, &dst} {
		a.renameExternalIMAPFolderState(ctx, account, src, "New", previous)
		for _, state := range states {
			current, err := a.loadExternalIMAPFolderState(ctx, account.ID, state.RemoteFolder)
			if err != nil || current.LocalFolderName != state.RemoteFolder || current.LocalFolderID != state.LocalFolderID || state.RemoteFolder == "New" && current.LastUID != 9 {
				t.Fatalf("cursor=%+v err=%v", current, err)
			}
		}
		var count int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_messages WHERE account_id=? AND message_id=remote_folder", account.ID).Scan(&count); err != nil || count != 2 {
			t.Fatalf("mappings=%d err=%v", count, err)
		}
	}
	// 重新读取快照且服务器明确给出旧名后，仍能合并提前同步的目标。
	a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{{Name: "New", UIDValidity: 7, oldName: "Old"}})
	current, err := a.loadExternalIMAPFolderState(ctx, account.ID, "New")
	if err != nil || current.LocalFolderID != src.LocalFolderID {
		t.Fatalf("fresh rename=%+v err=%v", current, err)
	}
}

func TestExternalIMAPRenameMissingStatus(t *testing.T) {
	for _, mode := range []string{"account", "folder"} {
		t.Run(mode, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			_, account := seedExternalIMAPUIDBatch(t, a, 0)
			id := reconcileTestFolder(t, a, account.MailboxID, "Old mirror", "")
			reconcileTestState(t, a, account.ID, "Old", id, 7)
			reconcileTestMessage(t, a, account.MailboxID, id, "rename")
			reconcileTestMapping(t, a, account.ID, "Old", 7, 1, "rename")
			if err := a.replaceExternalIMAPHiddenFolders(ctx, account.ID, []string{"Old"}); err != nil {
				t.Fatal(err)
			}
			stamp := queueTimestamp(a.now())
			if _, err := a.db.Exec("INSERT INTO external_imap_pending_fetches(account_id,remote_folder,uid_validity,uid,attempts,next_attempt_at,created_at,updated_at) VALUES(?,'Old',7,2,1,?,?,?)", account.ID, queueTimestamp(a.now().Add(time.Hour)), stamp, stamp); err != nil {
				t.Fatal(err)
			}
			for _, step := range []string{"unavailable", "missing-validity", "recovered"} {
				a.externalIMAP = &externalIMAPWorkerTestFactory{client: renameMissingStatusClient(t, step)}
				var run ExternalIMAPSyncRun
				var err error
				if mode == "account" {
					run, err = a.syncExternalIMAPAccount(ctx, account.ID)
				} else {
					run, err = a.syncExternalIMAPAccountFolder(ctx, account.ID, "New")
				}
				want := "Old"
				if step == "recovered" {
					want = "New"
					if err != nil || run.Status != "ok" {
						t.Errorf("recovery status=%s err=%v", run.Status, err)
					}
				} else if err == nil || run.Status == "ok" {
					t.Errorf("%s status=%s err=%v", step, run.Status, err)
				}
				states, err := a.externalIMAPFolderStates(ctx, account.ID)
				if err != nil || len(states) != 1 || states[0].RemoteFolder != want || states[0].LocalFolderID != id {
					t.Errorf("%s expected original mirror under %s, states=%+v err=%v", step, want, states, err)
				}
				for _, table := range []string{"external_imap_messages", "external_imap_hidden_folders", "external_imap_pending_fetches"} {
					var name string
					if err := a.db.QueryRow("SELECT remote_folder FROM "+table+" WHERE account_id=?", account.ID).Scan(&name); err != nil || name != want {
						t.Errorf("%s %s folder=%q want=%q err=%v", step, table, name, want, err)
					}
				}
			}
		})
	}
}

func TestExternalIMAPIncompleteRenameKeepsSyncingUnrelatedFolders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	id := reconcileTestFolder(t, a, account.MailboxID, "Old mirror", "")
	reconcileTestState(t, a, account.ID, "Old", id, 7)
	a.saveExternalIMAPFolderSnapshot(ctx, account.ID, []externalIMAPRemoteFolder{{Name: "Old", UIDValidity: 7}})
	client := &externalIMAPWorkerTestClient{listFolders: func(context.Context) ([]externalIMAPRemoteFolder, error) {
		return []externalIMAPRemoteFolder{{Name: "New", UIDValidity: 7}, {Name: "Unknown"}, {Name: "INBOX", UIDValidity: 1}}, nil
	}}
	a.externalIMAP = &externalIMAPWorkerTestFactory{client: client}
	run, err := a.syncExternalIMAPAccount(ctx, account.ID)
	if err == nil || run.Status != "partial" || run.Failed != 2 || client.fetchCalls != 1 {
		t.Fatalf("status=%s failed=%d fetches=%d err=%v", run.Status, run.Failed, client.fetchCalls, err)
	}
	states, err := a.externalIMAPFolderStates(ctx, account.ID)
	if err != nil || len(states) != 2 {
		t.Fatalf("states=%+v err=%v", states, err)
	}
	for _, state := range states {
		if state.RemoteFolder != "INBOX" && !(state.RemoteFolder == "Old" && state.LocalFolderID == id) {
			t.Fatalf("unexpected mirror %+v", state)
		}
	}
	if snapshot, _, ok := a.loadExternalIMAPFolderSnapshot(ctx, account.ID); !ok || len(snapshot) != 1 || snapshot[0].Name != "Old" {
		t.Fatalf("previous snapshot lost: %+v", snapshot)
	}
}

func renameMissingStatusClient(t *testing.T, step string) *goExternalIMAPClient {
	t.Helper()
	conn, peer := net.Pipe()
	t.Cleanup(func() { peer.Close() })
	_ = peer.SetDeadline(time.Now().Add(5 * time.Second))
	client := imapclient.New(conn, nil)
	go func() {
		defer peer.Close()
		fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		lines := bufio.NewScanner(peer)
		for lines.Scan() {
			tag, cmd, _ := strings.Cut(lines.Text(), " ")
			switch {
			case strings.HasPrefix(cmd, "LIST "):
				fmt.Fprintf(peer, "* LIST () \"/\" New\r\n%s OK listed\r\n", tag)
			case strings.HasPrefix(cmd, "STATUS "):
				fmt.Fprintf(peer, "%s NO unavailable\r\n", tag)
			case strings.HasPrefix(cmd, "SELECT "):
				switch step {
				case "unavailable":
					fmt.Fprintf(peer, "%s NO unavailable\r\n", tag)
				case "missing-validity":
					fmt.Fprintf(peer, "* 0 EXISTS\r\n%s OK selected\r\n", tag)
				case "recovered":
					fmt.Fprintf(peer, "* OK [UIDVALIDITY 7] valid\r\n* 0 EXISTS\r\n%s OK selected\r\n", tag)
				}
			case cmd == "LOGOUT":
				fmt.Fprintf(peer, "* BYE bye\r\n%s OK logout\r\n", tag)
				return
			default:
				fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
			}
		}
	}()
	if err := client.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	return &goExternalIMAPClient{client: client}
}

func TestExternalIMAPListOldNameIsTransient(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()
	_ = peer.SetDeadline(time.Now().Add(5 * time.Second))
	client := imapclient.New(conn, nil)
	defer client.Close()
	go func() {
		defer peer.Close()
		fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1 LIST-STATUS] ready\r\n")
		line, _ := bufio.NewReader(peer).ReadString('\n')
		tag, cmd, _ := strings.Cut(line, " ")
		if strings.HasPrefix(cmd, "LIST ") {
			fmt.Fprintf(peer, "* LIST () \"/\" New (OLDNAME (Old))\r\n* STATUS New (MESSAGES 1 UNSEEN 1 UIDVALIDITY 7)\r\n%s OK listed\r\n", tag)
		}
	}()
	if err := client.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	remote := &goExternalIMAPClient{client: client}
	folders, err := remote.ListFolders(t.Context())
	if err != nil || len(folders) != 1 || folders[0].oldName != "Old" || folders[0].UIDValidity != 7 {
		t.Fatalf("LIST folders=%+v err=%v", folders, err)
	}
	payload, err := json.Marshal(folders)
	if err != nil || strings.Contains(string(payload), "Old") {
		t.Fatalf("saved LIST must omit old name: %s err=%v", payload, err)
	}
}
