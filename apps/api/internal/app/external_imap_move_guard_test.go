package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// Moving an external-IMAP import into a plain local folder used to return 200 and
// then hide the mail: the external view filters by folder_id, the mapping stayed,
// and sync never re-imported it. The move must be rejected instead.
func TestMovingExternalImportToPlainFolderIsRejected(t *testing.T) {
	dir := newTestDir(t)
	a := newTestAppWithConfig(t, Config{
		Addr:                          ":0",
		DBPath:                        filepath.Join(dir, "blue-mail.db"),
		DataDir:                       filepath.Join(dir, "data"),
		CookieName:                    "blue_mail_test",
		SessionTTLHours:               24,
		AdminEmail:                    "admin@blue-mail.local",
		AdminPassword:                 "ChangeMe123!",
		PublicHostname:                "mail.example.test",
		PublicBaseURL:                 "http://localhost:5173",
		AllowInsecureHTTP:             true,
		ExternalIMAPEnabled:           true,
		ExternalIMAPSecretKey:         "test-secret",
		ExternalIMAPAllowPrivateHosts: true,
	})
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_move_guard"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	mirrorID, err := a.ensureFolder(context.Background(), mailbox.ID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	plainID, err := a.ensureFolder(context.Background(), mailbox.ID, "LocalOnly")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, accountID, "INBOX", mirrorID, 1, 1, now, now, now); err != nil {
		t.Fatal(err)
	}
	messageID, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   mirrorID,
		MessageUID: newID("uid"),
		MessageID:  "<move-guard@example.test>",
		Subject:    "imported",
		From:       "sender@example.test",
		To:         []string{mailbox.Address},
		SentAt:     a.now(),
		ReceivedAt: a.now(),
		Snippet:    "imported",
		BodyText:   "imported",
		IsRead:     true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 1, 1, "<move-guard@example.test>", messageID, 0, now, now); err != nil {
		t.Fatal(err)
	}

	code := admin.do("POST", "/api/mail/messages/"+messageID+"/move", map[string]string{
		"folder":            "LocalOnly",
		"externalAccountId": accountID,
	}, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("move to plain folder code=%d, want 400", code)
	}
	var folderID string
	if err := a.db.QueryRow(`SELECT folder_id FROM messages WHERE id=?`, messageID).Scan(&folderID); err != nil {
		t.Fatal(err)
	}
	if folderID != mirrorID {
		t.Fatalf("message moved to %q (plain folder %q), want it to stay in the mirror folder", folderID, plainID)
	}
}

// 批量「归档」以前只按当前视图账号解析镜像角色；Gmail/QQ 没有 Archive 角色，
// 解析失败后 externalMapped 为空，整批被 ensureFolder("Archive") 搬进普通文件夹，
// 返回 200 且外部视图里再也看不到这些信。批量路径必须和单封一样原位不动并报错。
func TestBulkArchiveExternalImportWithoutArchiveMirrorIsRejected(t *testing.T) {
	dir := newTestDir(t)
	a := newTestAppWithConfig(t, Config{
		Addr:                          ":0",
		DBPath:                        filepath.Join(dir, "blue-mail.db"),
		DataDir:                       filepath.Join(dir, "data"),
		CookieName:                    "blue_mail_test",
		SessionTTLHours:               24,
		AdminEmail:                    "admin@blue-mail.local",
		AdminPassword:                 "ChangeMe123!",
		PublicHostname:                "mail.example.test",
		PublicBaseURL:                 "http://localhost:5173",
		AllowInsecureHTTP:             true,
		ExternalIMAPEnabled:           true,
		ExternalIMAPSecretKey:         "test-secret",
		ExternalIMAPAllowPrivateHosts: true,
	})
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_bulk_archive_guard"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	mirrorID, err := a.ensureFolder(context.Background(), mailbox.ID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, accountID, "INBOX", mirrorID, 1, 1, now, now, now); err != nil {
		t.Fatal(err)
	}
	messageID, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   mirrorID,
		MessageUID: newID("uid"),
		MessageID:  "<bulk-archive-guard@example.test>",
		Subject:    "imported",
		From:       "sender@example.test",
		To:         []string{mailbox.Address},
		SentAt:     a.now(),
		ReceivedAt: a.now(),
		Snippet:    "imported",
		BodyText:   "imported",
		IsRead:     true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 1, 1, "<bulk-archive-guard@example.test>", messageID, 0, now, now); err != nil {
		t.Fatal(err)
	}

	var resp struct {
		Updated int      `json:"updated"`
		Failed  []string `json:"failed"`
		Error   string   `json:"error"`
	}
	code := admin.do("POST", "/api/mail/messages/bulk", map[string]any{
		"ids":               []string{messageID},
		"action":            "archive",
		"externalAccountId": accountID,
	}, &resp)
	if code != http.StatusOK {
		t.Fatalf("bulk archive code=%d, want 200", code)
	}
	if resp.Updated != 0 || len(resp.Failed) != 1 || resp.Failed[0] != messageID {
		t.Fatalf("bulk archive updated=%d failed=%v, want 0 failed and the message rejected", resp.Updated, resp.Failed)
	}
	if resp.Error != errExternalMirrorFolderRequired.Error() {
		t.Fatalf("bulk archive error=%q, want %q", resp.Error, errExternalMirrorFolderRequired.Error())
	}
	var folderID string
	if err := a.db.QueryRow(`SELECT folder_id FROM messages WHERE id=?`, messageID).Scan(&folderID); err != nil {
		t.Fatal(err)
	}
	if folderID != mirrorID {
		t.Fatalf("message moved to %q, want it to stay in the mirror folder %q", folderID, mirrorID)
	}
}
