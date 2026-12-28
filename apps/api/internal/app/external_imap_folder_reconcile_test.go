package app

import (
	"context"
	"strings"
	"testing"
	"time"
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
	// 重新读取快照后可正常合并。
	a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{{Name: "New", UIDValidity: 7}})
	current, err := a.loadExternalIMAPFolderState(ctx, account.ID, "New")
	if err != nil || current.LocalFolderID != src.LocalFolderID {
		t.Fatalf("fresh rename=%+v err=%v", current, err)
	}
}
