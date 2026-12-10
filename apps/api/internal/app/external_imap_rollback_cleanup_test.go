package app

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 外部导入时附件文件在事务里就落盘了。事务回滚会连 attachments 行一起抹掉，
// 之后再没有任何行引用这些文件；不显式回收就会永久留在 DataDir/attachments 下。
func TestExternalIMAPImportRollbackRemovesAttachmentFiles(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_rollback_cleanup"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "Gmail", "imap.gmail.com", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(ctx, mailbox.ID, "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	account, err := a.externalIMAPAccountByID(ctx, accountID)
	if err != nil {
		t.Fatal(err)
	}
	// 让第二阶段的映射 UPDATE 失败：此时 messages/attachments 行已写入事务，
	// 附件文件也已经落盘，回滚后必须把文件一起清掉。
	if _, err := a.db.ExecContext(ctx, `CREATE TRIGGER fail_external_mapping_update BEFORE UPDATE ON external_imap_messages BEGIN SELECT RAISE(ABORT,'boom'); END`); err != nil {
		t.Fatal(err)
	}
	defer a.db.ExecContext(context.Background(), `DROP TRIGGER IF EXISTS fail_external_mapping_update`)
	_, _, err = a.insertExternalIMAPMessageOnce(ctx, account, "INBOX",
		externalIMAPRemoteMessage{UID: 42, UIDValidity: 9},
		storedMessage{MailboxID: mailbox.ID, FolderID: inboxID, MessageID: "<rollback@example.test>", Subject: "rollback", From: "sender@example.test", ReceivedAt: a.now().UTC()},
		[]AttachmentInput{{Filename: "payload.txt", ContentType: "text/plain", ContentBase64: base64.StdEncoding.EncodeToString([]byte("synthetic attachment"))}},
		false, false)
	if err == nil {
		t.Fatal("expected the mapping update failure to surface")
	}
	var messages, orphanAttachments int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id='<rollback@example.test>'`, mailbox.ID).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachments WHERE message_id NOT IN (SELECT id FROM messages)`).Scan(&orphanAttachments); err != nil {
		t.Fatal(err)
	}
	if messages != 0 || orphanAttachments != 0 {
		t.Fatalf("rolled back import left rows: messages=%d orphan attachments=%d", messages, orphanAttachments)
	}
	// 反查磁盘：attachments 下不能出现没有行引用的目录。
	entries, err := os.ReadDir(filepath.Join(a.config().DataDir, "attachments"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	referenced := map[string]bool{}
	rows, err := a.db.QueryContext(ctx, `SELECT DISTINCT message_id FROM attachments`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		referenced[id] = true
	}
	rows.Close()
	for _, entry := range entries {
		if entry.IsDir() && !referenced[entry.Name()] {
			t.Fatalf("rollback left attachment directory with no rows: %s", entry.Name())
		}
	}
}
