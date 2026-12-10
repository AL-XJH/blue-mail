package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 用户在第三方 IMAP 客户端里删掉镜像文件夹里的信时，Dovecot 只把 maildir 文件
// 删掉；maildir 同步的 cleanup 删了 messages 行，却没写远端 UID 墓碑、也没摘
// 掉 external_imap_messages 映射。下一轮同步前 pruneOrphanExternalIMAPMessages
// 看到孤儿映射，会把该文件夹的 last_uid 归零重扫，同一封信被当成「没导入过」
// 重新拉回来——用户眼里就是「删掉的信过一会自己回来」，而且每删一封都会触发
// 一次整文件夹重扫（重复下载/解析）。
func TestMaildirCleanupTombstonesDroppedExternalImport(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)

	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_cleanup_tombstone"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mb.UserID, mb.ID, "cleanup tombstone", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	const folderName = "外部 · Gmail · 收件箱"
	folderID, err := a.ensureFolder(ctx, mb.ID, folderName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_folder_states(account_id,remote_folder,last_uid,uid_validity,local_folder_id,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, accountID, "INBOX", 42, 7, folderID, now, now); err != nil {
		t.Fatal(err)
	}

	parts := strings.SplitN(mb.Address, "@", 2)
	base := filepath.Join(root, parts[1], parts[0], "Maildir")
	dir := maildirFolderPath(base, folderName)
	for _, sub := range []string{"cur", "new"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// 文件故意不创建：模拟用户在 IMAP 客户端里把这封信删掉了。
	rawPath := filepath.Join(dir, "cur", "777.M9P9.hostname:2,S")
	old := a.now().UTC().Add(-10 * time.Minute).Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO messages(id,mailbox_id,folder_id,recipient_addr,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,raw_path,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "mail_imap_deleted", mb.ID, folderID, mb.Address, newID("uid"), "<imap-deleted@example.test>", "deleted elsewhere", "sender@example.test", "[]", now, now, "body", "body", "", rawPath, now, old); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 7, 42, "<imap-deleted@example.test>", "mail_imap_deleted", 0, now, now); err != nil {
		t.Fatal(err)
	}

	if _, err := a.syncMaildirOnce(ctx); err != nil {
		t.Fatal(err)
	}

	var remaining int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE id=?`, "mail_imap_deleted").Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatal("cleanup did not remove the row whose maildir file disappeared")
	}
	var tombstones int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`, accountID, "INBOX", 7, 42).Scan(&tombstones); err != nil {
		t.Fatal(err)
	}
	if tombstones != 1 {
		t.Fatalf("missing tombstone for the dropped external import: got %d", tombstones)
	}
	var mappings int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_messages WHERE local_message_id=?`, "mail_imap_deleted").Scan(&mappings); err != nil {
		t.Fatal(err)
	}
	if mappings != 0 {
		t.Fatalf("orphan mapping left behind after cleanup: %d", mappings)
	}

	// 映射已摘掉，prune 不应再把文件夹游标归零触发整箱重扫。
	a.pruneOrphanExternalIMAPMessages(ctx, accountID)
	var lastUID int
	if err := a.db.QueryRowContext(ctx, `SELECT last_uid FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?`, accountID, "INBOX").Scan(&lastUID); err != nil {
		t.Fatal(err)
	}
	if lastUID != 42 {
		t.Fatalf("folder cursor reset to %d after an IMAP-client deletion, want 42", lastUID)
	}
}
