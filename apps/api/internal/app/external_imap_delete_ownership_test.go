package app

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// 删除外部账号必须先校验归属。旧实现先调 deleteExternalIMAPLocalData 再按
// id+user_id 删账号：别人拿一个账号 id 发 DELETE，数据（映射、UID 游标）会被
// 清掉，最后只收到 404。这里用管理员去删另一个用户的账号，断言 404 且对方
// 数据一行没少。
func TestDeleteExternalIMAPAccountRejectsOtherOwnerWithoutTouchingData(t *testing.T) {
	dir := newTestDir(t)
	a := newTestAppWithConfig(t, Config{
		Addr:                ":0",
		DBPath:              filepath.Join(dir, "blue-mail.db"),
		DataDir:             filepath.Join(dir, "data"),
		CookieName:          "blue_mail_test",
		SessionTTLHours:     24,
		AdminEmail:          "admin@blue-mail.local",
		AdminPassword:       "ChangeMe123!",
		PublicHostname:      "mail.example.test",
		PublicBaseURL:       "http://localhost:5173",
		AllowInsecureHTTP:   true,
		ExternalIMAPEnabled: true,
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	adminClient := &testClient{t: t, server: ts}
	if code := adminClient.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	adminUser, adminMailbox := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	now := a.now().UTC()
	nowText := now.Format(time.RFC3339Nano)

	var passwordHash, domainID string
	if err := a.db.QueryRow(`SELECT password_hash FROM users WHERE id=?`, adminUser.ID).Scan(&passwordHash); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT domain_id FROM mailboxes WHERE id=?`, adminMailbox.ID).Scan(&domainID); err != nil {
		t.Fatal(err)
	}
	otherUserID := newID("usr")
	if _, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,disabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		otherUserID, "other@blue-mail.local", "Other", "user", passwordHash, 0, nowText, nowText); err != nil {
		t.Fatal(err)
	}
	otherMailboxID := newID("mbx")
	if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,quota_mb,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		otherMailboxID, otherUserID, domainID, "other", "other@blue-mail.local", "Other", passwordHash, 1024, "active", nowText, nowText); err != nil {
		t.Fatal(err)
	}
	accountID := "ximap_other_owner"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, otherUserID, otherMailboxID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", nowText, nowText); err != nil {
		t.Fatal(err)
	}
	folderID, err := a.ensureFolder(ctx, otherMailboxID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, accountID, "INBOX", folderID, 1, 5, nowText, nowText); err != nil {
		t.Fatal(err)
	}
	messageID, err := a.insertMessage(ctx, storedMessage{
		MailboxID: otherMailboxID, FolderID: folderID, MessageUID: newID("uid"),
		MessageID: "<other-owner@example.test>", Subject: "other owner's mail",
		From: "sender@example.test", To: []string{"other@blue-mail.local"},
		SentAt: now, ReceivedAt: now, BodyText: "body", Snippet: "body",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 1, 5, "<other-owner@example.test>", messageID, 0, nowText, nowText); err != nil {
		t.Fatal(err)
	}

	if code := adminClient.do("DELETE", "/api/me/external-imap-accounts/"+accountID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("cross-owner delete code=%d, want 404", code)
	}
	for name, query := range map[string]string{
		"account":       `SELECT COUNT(*) FROM external_imap_accounts WHERE id=?`,
		"mapping":       `SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?`,
		"folder state":  `SELECT COUNT(*) FROM external_imap_folder_states WHERE account_id=?`,
		"other message": `SELECT COUNT(*) FROM messages WHERE id=?`,
	} {
		arg := any(accountID)
		if name == "other message" {
			arg = messageID
		}
		var count int
		if err := a.db.QueryRow(query, arg).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		if count != 1 {
			t.Fatalf("%s rows=%d after rejected delete, want 1", name, count)
		}
	}
}
