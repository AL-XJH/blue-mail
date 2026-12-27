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

func TestMaildirCleanupIsolatesScheduledBatchesAndRollsBack(t *testing.T) {
	a, mailboxID, _, _, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	drafts, err := a.ensureFolder(ctx, mailboxID, "Drafts")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := insertCrashFixtureMessage(t, a, mailboxID, drafts, "<cleanup-draft@example.test>")
	if err := os.Remove(trackedRawPath(t, a, id)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET updated_at='2001-01-01' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,disabled,created_at,updated_at) VALUES('other','other@example.test','Other','user','x',0,'','')`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id, user string
		draft    any
	}{{"primary", mb.UserID, id}, {"sibling", mb.UserID, nil}, {"foreign", "other", nil}} {
		if _, err := a.db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,batch_id,payload_json,send_at,created_at,updated_at) VALUES(?,?,?,?,'same-batch','{}','2099-01-01','','')`, row.id, row.user, mailboxID, row.draft); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := a.scheduledSendBatchDraftID(ctx, "other", mailboxID, "same-batch"); err != nil || got != "" {
		t.Fatalf("foreign batch saw draft %q: %v", got, err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER block_cancel BEFORE UPDATE OF status ON scheduled_sends BEGIN SELECT RAISE(ABORT,'cancel failed'); END`); err != nil {
		t.Fatal(err)
	}
	if n, _, err := a.cleanupMissingMaildirMessages(ctx, nil, nil, nil, true, nil); err == nil || n != 0 {
		t.Fatalf("failed cancellation deleted %d, err=%v", n, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_cancel"); err != nil {
		t.Fatal(err)
	}
	// 取消成功后，文件夹版本更新失败也不能丢掉草稿和整批排期。
	if _, err := a.db.Exec(`CREATE TRIGGER block_cleanup_modseq BEFORE UPDATE OF highest_modseq ON folders BEGIN SELECT RAISE(ABORT,'modseq failed'); END`); err != nil {
		t.Fatal(err)
	}
	if n, changed, err := a.cleanupMissingMaildirMessages(ctx, nil, nil, nil, true, nil); err == nil || n != 0 || len(changed) != 0 {
		t.Fatalf("modseq failure deleted %d changed=%v err=%v", n, changed, err)
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM scheduled_sends WHERE status='pending' AND (id='sibling' OR (id='primary' AND draft_id=?))`, id).Scan(&pending); err != nil || pending != 2 {
		t.Fatalf("pending=%d err=%v", pending, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_cleanup_modseq"); err != nil {
		t.Fatal(err)
	}
	var before, after int64
	if err := a.db.QueryRow("SELECT highest_modseq FROM folders WHERE id=?", drafts).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if n, _, err := a.cleanupMissingMaildirMessages(ctx, nil, nil, nil, true, nil); err != nil || n != 1 {
		t.Fatalf("retry deleted %d, err=%v", n, err)
	}
	if err := a.db.QueryRow("SELECT highest_modseq FROM folders WHERE id=?", drafts).Scan(&after); err != nil || after != before+1 {
		t.Fatalf("modseq %d -> %d err=%v", before, after, err)
	}
	for key, want := range map[string]string{"primary": "canceled", "sibling": "canceled", "foreign": "pending"} {
		var status string
		if err := a.db.QueryRow("SELECT status FROM scheduled_sends WHERE id=?", key).Scan(&status); err != nil || status != want {
			t.Fatalf("%s status=%q want=%q err=%v", key, status, want, err)
		}
	}
}
