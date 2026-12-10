package app

import (
	"context"
	"fmt"
	"testing"
)

// UIDVALIDITY 变更后，远端 UID 空间整体重建：
//   - 旧映射行的 UID 在新空间里可能指向另一封信，必须清掉，不能拿去 MOVE/删除/写已读；
//   - 重扫可能跨多轮（每轮上限 externalIMAPSyncMaxPerRun 封），去重必须一直生效，
//     否则第二轮起会把本地的同一封邮件再插一份。
func TestUIDValidityRescanKeepsSingleCopyAcrossRuns(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertUIDValidityRescanAccount(t, a, "ximap_uidv_rescan", mailbox.UserID, mailbox.ID)
	ctx := t.Context()

	const total = externalIMAPSyncMaxPerRun + 1
	oldItems := uidValidityRescanItems("old", 1, 7, total)
	client := &externalIMAPSyncTestClient{items: oldItems}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	for i := 0; i < 2; i++ {
		if _, _, _, err := a.syncExternalIMAPFolder(ctx, account, client, folder); err != nil {
			t.Fatalf("initial sync %d: %v", i+1, err)
		}
	}
	folderID, err := a.mailboxFolderIDByName(ctx, mailbox.ID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatalf("mirror folder: %v", err)
	}
	if got := countMessagesInFolder(t, a, folderID); got != total {
		t.Fatalf("initial import messages=%d, want %d", got, total)
	}
	// 旧 UID 空间里的墓碑在新空间里永远不会再命中，重扫时一并清掉。
	now := a.now().UTC().Format("2006-01-02T15:04:05Z07:00")
	if _, err := a.db.Exec(`INSERT INTO external_imap_deleted_messages(account_id,remote_folder,uid_validity,uid,created_at)
		VALUES(?,?,?,?,?)`, account.ID, "INBOX", 7, 5, now); err != nil {
		t.Fatal(err)
	}

	// 新 UID 空间：同样的 Message-ID，UID 整体换一批。
	newItems := uidValidityRescanItems("old", 201, 8, total)
	client = &externalIMAPSyncTestClient{items: newItems}
	folder = externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 8}

	imported, skipped, _, err := a.syncExternalIMAPFolder(ctx, account, client, folder)
	if err != nil {
		t.Fatalf("rescan run 1: %v", err)
	}
	if imported != 0 || skipped != externalIMAPSyncMaxPerRun {
		t.Fatalf("rescan run 1 imported=%d skipped=%d, want 0 and %d", imported, skipped, externalIMAPSyncMaxPerRun)
	}
	if got := countMessagesInFolder(t, a, folderID); got != total {
		t.Fatalf("after rescan run 1 messages=%d, want %d (Message-ID dedupe reused local rows)", got, total)
	}
	if got := countUIDValidityRows(t, a, account.ID, "INBOX", 7); got != 0 {
		t.Fatalf("stale uid_validity=7 mappings=%d after change, want 0", got)
	}
	var staleTombstones int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id=? AND remote_folder='INBOX' AND uid_validity=7`, account.ID).Scan(&staleTombstones); err != nil {
		t.Fatal(err)
	}
	if staleTombstones != 0 {
		t.Fatalf("stale uid_validity=7 tombstones=%d after change, want 0", staleTombstones)
	}
	if got := folderRescanMarker(t, a, account.ID, "INBOX"); got != 8 {
		t.Fatalf("rescan marker=%d after partial rescan, want 8", got)
	}

	imported, skipped, _, err = a.syncExternalIMAPFolder(ctx, account, client, folder)
	if err != nil {
		t.Fatalf("rescan run 2: %v", err)
	}
	if imported != 0 || skipped != 1 {
		t.Fatalf("rescan run 2 imported=%d skipped=%d, want 0 and 1", imported, skipped)
	}
	if got := countMessagesInFolder(t, a, folderID); got != total {
		t.Fatalf("after rescan run 2 messages=%d, want %d (duplicate imported beyond the per-run cap)", got, total)
	}
	if got := folderRescanMarker(t, a, account.ID, "INBOX"); got != 0 {
		t.Fatalf("rescan marker=%d after complete rescan, want 0", got)
	}
	var validity, uid uint32
	if err := a.db.QueryRow(`SELECT uid_validity,uid FROM external_imap_messages
		WHERE account_id=? AND remote_folder='INBOX' AND message_id=?`, account.ID,
		"<uidv-rescan-old-101@example.test>").Scan(&validity, &uid); err != nil {
		t.Fatalf("mapping for the last message: %v", err)
	}
	if validity != 8 || uid != 301 {
		t.Fatalf("last message mapping uid_validity=%d uid=%d, want 8/301", validity, uid)
	}
}

// 历史版本可能留下同一文件夹、新旧 UIDVALIDITY 各一条映射。远端操作只能挑
// 当前空间里的那条；只剩旧行时宁可不做远端操作。
func TestPrimaryMappingIgnoresStaleUIDValidity(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertUIDValidityRescanAccount(t, a, "ximap_uidv_primary", mailbox.UserID, mailbox.ID)
	ctx := t.Context()
	folderID, err := a.ensureFolder(ctx, mailbox.ID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Format("2006-01-02T15:04:05Z07:00")
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, account.ID, "INBOX", folderID, 8, 300, now, now, now); err != nil {
		t.Fatal(err)
	}
	messageID, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mailbox.ID, FolderID: folderID, MessageUID: newID("uid"),
		MessageID: "<uidv-primary@example.test>", Subject: "synthetic", From: "sender@example.test",
		To: []string{account.Username}, SentAt: a.now(), ReceivedAt: a.now(),
		Snippet: "synthetic", BodyText: "synthetic",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 旧行先插入：没有 UIDVALIDITY 过滤的实现会按行序取到它。
	for _, row := range []struct {
		validity, uid uint32
	}{{7, 42}, {8, 17}} {
		if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
			VALUES(?,?,?,?,?,?,0,?,?)`, account.ID, "INBOX", row.validity, row.uid, "<uidv-primary@example.test>", messageID, now, now); err != nil {
			t.Fatal(err)
		}
	}
	mappings, err := a.externalIMAPMappingsForMessage(ctx, messageID)
	if err != nil {
		t.Fatal(err)
	}
	primary, err := a.externalIMAPPrimaryMapping(ctx, &MailMessage{ID: messageID, FolderID: folderID}, mappings)
	if err != nil {
		t.Fatal(err)
	}
	if primary == nil {
		t.Fatal("primary mapping is nil, want the current UID space row")
	}
	if primary.UIDValidity != 8 || primary.UID != 17 {
		t.Fatalf("primary mapping uid_validity=%d uid=%d, want 8/17 (stale row 7/42 was selected)",
			primary.UIDValidity, primary.UID)
	}

	// 只剩旧行：不能返回它（返回后 MOVE/EXPUNGE 会作用到新空间里另一封信）。
	if _, err := a.db.Exec(`DELETE FROM external_imap_messages WHERE account_id=? AND uid_validity=8`, account.ID); err != nil {
		t.Fatal(err)
	}
	mappings, err = a.externalIMAPMappingsForMessage(ctx, messageID)
	if err != nil {
		t.Fatal(err)
	}
	primary, err = a.externalIMAPPrimaryMapping(ctx, &MailMessage{ID: messageID, FolderID: folderID}, mappings)
	if err != nil {
		t.Fatal(err)
	}
	if primary != nil {
		t.Fatalf("primary mapping=%+v for a stale-only message, want nil", *primary)
	}
}

// 标记已读推远端时同样不能带旧 UID：STORE 会把新空间里编号相同的另一封
// 标成已读。
func TestReadStateSyncSkipsStaleUIDValidity(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID, _, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{41})
	now := a.now().UTC().Format("2006-01-02T15:04:05Z07:00")
	// 历史遗留：同一文件夹新旧 UIDVALIDITY 各一条映射。
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		SELECT account_id,remote_folder,8,99,message_id,local_message_id,is_read,?,? FROM external_imap_messages
		WHERE account_id=? AND uid_validity=7`, now, now, accountID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE external_imap_folder_states SET uid_validity=8 WHERE account_id=? AND remote_folder='INBOX'`, accountID); err != nil {
		t.Fatal(err)
	}
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{}}
	a.externalIMAP = factory

	a.externalIMAPSyncReadStateNow(context.Background(), []string{ids[0]}, true)

	calls := factory.client.reads
	if len(calls) != 1 {
		t.Fatalf("remote read calls=%+v, want one batch", calls)
	}
	if len(calls[0].UIDs) != 1 || calls[0].UIDs[0] != 99 {
		t.Fatalf("remote SetRead uids=%v, want [99] (stale uid 41 must not be stored)", calls[0].UIDs)
	}
}

// 生产是已有 SQLite 库：CREATE TABLE IF NOT EXISTS 不会补列，必须靠启动迁移
// 的 ALTER TABLE。这里模拟旧库（删掉列）再跑一次 migrate，证明列会补回来。
func TestExternalIMAPRescanColumnAddedToLegacyDatabase(t *testing.T) {
	a := newTestApp(t)
	ctx := t.Context()
	if _, err := a.db.Exec(`ALTER TABLE external_imap_folder_states DROP COLUMN rescan_uid_validity`); err != nil {
		t.Fatalf("drop column: %v", err)
	}
	if err := a.migrate(ctx); err != nil {
		t.Fatalf("migrate legacy database: %v", err)
	}
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('external_imap_folder_states') WHERE name='rescan_uid_validity'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rescan_uid_validity column count=%d after migrate, want 1", n)
	}
}

func insertUIDValidityRescanAccount(t *testing.T, a *App, accountID, userID, mailboxID string) externalIMAPAccountRecord {
	t.Helper()
	now := a.now().UTC().Format("2006-01-02T15:04:05Z07:00")
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, userID, mailboxID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	return externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{
		ID: accountID, UserID: userID, MailboxID: mailboxID, Name: "Gmail",
		Username: "remote@example.test", StorageMode: externalIMAPStorageLocal,
	}}
}

// uidValidityRescanItems 生成 count 封带独立 Message-ID 的远端邮件，UID 从
// firstUID 起连续递增。prefix 固定，保证新旧 UID 空间里是同一批邮件。
func uidValidityRescanItems(prefix string, firstUID, uidValidity uint32, count int) []externalIMAPRemoteMessage {
	items := make([]externalIMAPRemoteMessage, 0, count)
	for i := 1; i <= count; i++ {
		items = append(items, externalIMAPRemoteMessage{
			UID: firstUID + uint32(i) - 1, UIDValidity: uidValidity, Folder: "INBOX",
			Raw: []byte(fmt.Sprintf("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: synthetic %d\r\nMessage-ID: <uidv-rescan-%s-%d@example.test>\r\n\r\nbody",
				i, prefix, i)),
		})
	}
	return items
}

func (a *App) mailboxFolderIDByName(ctx context.Context, mailboxID, name string) (string, error) {
	var id string
	err := a.db.QueryRowContext(ctx, `SELECT id FROM folders WHERE mailbox_id=? AND name=?`, mailboxID, name).Scan(&id)
	return id, err
}

func countMessagesInFolder(t *testing.T, a *App, folderID string) int {
	t.Helper()
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE folder_id=?`, folderID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func countUIDValidityRows(t *testing.T, a *App, accountID, folder string, uidValidity uint32) int {
	t.Helper()
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_messages WHERE account_id=? AND remote_folder=? AND uid_validity=?`,
		accountID, folder, uidValidity).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func folderRescanMarker(t *testing.T, a *App, accountID, folder string) uint32 {
	t.Helper()
	var marker uint32
	if err := a.db.QueryRow(`SELECT rescan_uid_validity FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?`,
		accountID, folder).Scan(&marker); err != nil {
		t.Fatal(err)
	}
	return marker
}
