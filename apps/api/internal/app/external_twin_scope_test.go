package app

import (
	"context"
	"testing"
	"time"
)

// 同 Message-ID 不等于同一份数据：同一封信发给两个外部地址时两个账号各导入
// 一行，本地 Sent 也可能有一份。删除 A 账号镜像里的邮件只该处理「同文件夹的
// 旧副本」和「A 账号自己的其它镜像副本」，不能把本地 Sent 里自己发出的一封
// 顺手搬进回收站（更不能对 B 账号的远端做 MOVE/EXPUNGE）。
func TestApplyMessageDeleteLeavesUnrelatedSameMessageIDRows(t *testing.T) {
	a := newTestApp(t)
	dir := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = dir })
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)

	const accountID = "ximap_twin_scope"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "Gmail", "imap.gmail.com", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	const mirrorName = "外部 · Gmail · 收件箱"
	mirrorID, err := a.ensureFolder(ctx, mailbox.ID, mirrorName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, accountID, "INBOX", mirrorID, 7, 3, now, now); err != nil {
		t.Fatal(err)
	}
	sentID, err := a.ensureFolder(ctx, mailbox.ID, "Sent")
	if err != nil {
		t.Fatal(err)
	}

	insert := func(id, folderID string) {
		if _, err := a.db.ExecContext(ctx, `INSERT INTO messages(id,mailbox_id,folder_id,recipient_addr,message_uid,message_id,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,sent_at,received_at,snippet,body_text,body_html,is_read,is_starred,has_attachments,size_bytes,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, mailbox.ID, folderID, "", "uid-"+id, "<shared-id@example.test>", "shared", "sender@example.test", "", "[]", "[]", "[]", now, now, "", "", "", 0, 0, 0, 0, now, now); err != nil {
			t.Fatal(err)
		}
	}
	insert("msg_imported", mirrorID)
	insert("msg_sent_local", sentID)
	insert("msg_same_folder_dup", mirrorID)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 7, 3, "<shared-id@example.test>", "msg_imported", 0, now, now); err != nil {
		t.Fatal(err)
	}

	msg := &MailMessage{ID: "msg_imported", MailboxID: mailbox.ID, FolderID: mirrorID, Folder: mirrorName, MessageID: "<shared-id@example.test>"}
	if err := a.applyMessageDelete(ctx, msg); err != nil {
		t.Fatalf("delete: %v", err)
	}

	folderOf := func(id string) string {
		var name string
		if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(f.name,'') FROM messages m LEFT JOIN folders f ON f.id=m.folder_id WHERE m.id=?`, id).Scan(&name); err != nil {
			t.Fatalf("folder of %s: %v", id, err)
		}
		return name
	}
	if got := folderOf("msg_sent_local"); got != "Sent" {
		t.Fatalf("deleting an external import moved the local Sent copy to %q; same Message-ID is not the same email", got)
	}
	// 同文件夹里的旧副本仍要一起处理，否则「删了回收站里那份、收件箱还留着」。
	if got := folderOf("msg_same_folder_dup"); got != "Trash" {
		t.Fatalf("same-folder duplicate copy folder=%q, want Trash (it is the same import)", got)
	}
}
