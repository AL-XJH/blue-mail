package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 共享附件必须和正文走同一套可见性判断。
//
// handleAttachment 以前只校验「邮箱所有者或 allowAttachments」，没有
// mailboxShareCanReadMessage：scope=custom 只共享 Archive 的接收人，只要知道
// 附件 id，就能下载 Inbox / Sent 里没有共享的附件。
func TestSharedAttachmentRequiresMessageInShareScope(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	ownerMailbox := createTestMailbox(t, admin, domainID, "attach-owner", "Attach Owner", "Password123!", nil)
	targetMailbox := createTestMailbox(t, admin, domainID, "attach-target", "Attach Target", "Password123!", nil)

	owner := &testClient{t: t, server: ts}
	if code := owner.do("POST", "/api/auth/login", map[string]string{"email": ownerMailbox.Address, "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("owner login=%d", code)
	}
	if code := admin.do("POST", "/api/mail/send", map[string]any{
		"to": []string{ownerMailbox.Address}, "subject": "private attachment", "text": "private",
	}, nil); code != http.StatusCreated {
		t.Fatalf("seed message=%d", code)
	}
	var inbox struct {
		Items []MailMessage `json:"items"`
	}
	if code := owner.do("GET", "/api/mail/messages?mailboxId="+ownerMailbox.ID+"&folder=Inbox", nil, &inbox); code != http.StatusOK || len(inbox.Items) != 1 {
		t.Fatalf("owner inbox code=%d items=%+v", code, inbox.Items)
	}
	messageID := inbox.Items[0].ID
	dir := filepath.Join(a.config().DataDir, "attachments", messageID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	attachmentPath := filepath.Join(dir, "private.txt")
	if err := os.WriteFile(attachmentPath, []byte("private attachment"), 0o600); err != nil {
		t.Fatal(err)
	}
	attachmentID := newID("att")
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES(?,?,?,?,?,?,?)`,
		attachmentID, messageID, "private.txt", "text/plain", 18, attachmentPath, a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	var folders struct {
		Items []MailFolder `json:"items"`
	}
	if code := owner.do("GET", "/api/mail/folders?mailboxId="+ownerMailbox.ID, nil, &folders); code != http.StatusOK {
		t.Fatalf("owner folders=%d", code)
	}
	archiveID := ""
	for _, folder := range folders.Items {
		if folder.Name == "Archive" {
			archiveID = folder.ID
		}
	}
	if archiveID == "" {
		t.Fatal("archive folder not found")
	}
	var share MailboxShare
	if code := owner.do("POST", "/api/me/mailbox-shares", map[string]any{
		"mailboxId": ownerMailbox.ID, "sharedWithUserId": targetMailbox.UserID, "scope": "custom",
		"folderIds": []string{archiveID}, "labelIds": []string{}, "includeStarred": false,
		"allowAttachments": true, "expiresInDays": 0,
	}, &share); code != http.StatusCreated {
		t.Fatalf("create share=%d share=%+v", code, share)
	}

	target := &testClient{t: t, server: ts}
	if code := target.do("POST", "/api/auth/login", map[string]string{"email": targetMailbox.Address, "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("target login=%d", code)
	}
	if code := target.do("GET", "/api/mail/attachments/"+attachmentID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("attachment from unshared folder=%d, want 404", code)
	}
	if code := owner.do("GET", "/api/mail/attachments/"+attachmentID, nil, nil); code != http.StatusOK {
		t.Fatalf("owner attachment=%d, want 200", code)
	}
}

// 停用邮箱后，按 message id 直接进行的写操作也必须拒绝。
//
// 列表和正文读取都要求邮箱 active，但 loadMessageForRequest 只校验归属，
// 于是停用邮箱里的邮件仍可被标已读/星标/移动/删除（OpenAPI 单封读取也走这里）。
func TestDisabledMailboxRejectsMessageMutations(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	box := createTestMailbox(t, admin, domainID, "disabled-owner", "Disabled Owner", "Password123!", nil)
	owner := &testClient{t: t, server: ts}
	if code := owner.do("POST", "/api/auth/login", map[string]string{"email": box.Address, "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("owner login=%d", code)
	}
	if code := admin.do("POST", "/api/mail/send", map[string]any{
		"to": []string{box.Address}, "subject": "disabled target", "text": "body",
	}, nil); code != http.StatusCreated {
		t.Fatalf("seed message=%d", code)
	}
	var inbox struct {
		Items []MailMessage `json:"items"`
	}
	if code := owner.do("GET", "/api/mail/messages?mailboxId="+box.ID+"&folder=Inbox", nil, &inbox); code != http.StatusOK || len(inbox.Items) != 1 {
		t.Fatalf("owner inbox code=%d items=%+v", code, inbox.Items)
	}
	messageID := inbox.Items[0].ID

	var body map[string]any
	if code := admin.do("POST", "/api/admin/mailboxes/"+box.ID, map[string]any{"status": "disabled"}, &body); code != http.StatusOK {
		t.Fatalf("disable mailbox=%d body=%v", code, body)
	}
	if code := owner.do("POST", "/api/mail/messages/"+messageID+"/star", map[string]any{"starred": true}, &body); code != http.StatusNotFound {
		t.Fatalf("star in disabled mailbox=%d body=%v, want 404", code, body)
	}
	if code := owner.do("POST", "/api/mail/messages/"+messageID+"/mark-read", map[string]any{"read": true}, &body); code != http.StatusNotFound {
		t.Fatalf("mark-read in disabled mailbox=%d body=%v, want 404", code, body)
	}
	// 重新启用后恢复。
	if code := admin.do("POST", "/api/admin/mailboxes/"+box.ID, map[string]any{"status": "active"}, &body); code != http.StatusOK {
		t.Fatalf("re-enable mailbox=%d body=%v", code, body)
	}
	if code := owner.do("POST", "/api/mail/messages/"+messageID+"/star", map[string]any{"starred": true}, &body); code != http.StatusOK {
		t.Fatalf("star after re-enable=%d body=%v, want 200", code, body)
	}
}
