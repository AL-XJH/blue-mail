package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 共享里关掉附件下载时，邮件详情也不能回附件文件名/大小（下载 404 但元数据照发明细）。
func TestShareWithoutAttachmentsHidesAttachmentMetadata(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	domainID := mustDefaultDomainID(t, a)
	ownerMailbox := createTestMailbox(t, admin, domainID, "meta-owner", "Meta Owner", "Password123!", nil)
	targetMailbox := createTestMailbox(t, admin, domainID, "meta-target", "Meta Target", "Password123!", nil)

	ctx := context.Background()
	inboxID, err := a.ensureFolder(ctx, ownerMailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	messageID, err := a.insertMessage(ctx, storedMessage{
		MailboxID: ownerMailbox.ID, FolderID: inboxID, MessageUID: newID("uid"),
		MessageID: "<share-meta@example.test>", Subject: "contract",
		From: "sender@example.test", To: []string{ownerMailbox.Address},
		SentAt: a.now(), ReceivedAt: a.now(), Snippet: "contract", BodyText: "contract",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.config().DataDir, "attachments", messageID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	attachmentPath := filepath.Join(dir, "contract-2026.pdf")
	if err := os.WriteFile(attachmentPath, []byte("pdf"), 0o600); err != nil {
		t.Fatal(err)
	}
	attachmentID := newID("att")
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES(?,?,?,?,?,?,?)`,
		attachmentID, messageID, "contract-2026.pdf", "application/pdf", 3, attachmentPath, a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	owner := loginAs(t, ts, ownerMailbox.Address, "Password123!")
	var share MailboxShare
	if code := owner.do("POST", "/api/me/mailbox-shares", map[string]any{
		"mailboxId": ownerMailbox.ID, "sharedWithUserId": targetMailbox.UserID, "scope": "all",
		"folderIds": []string{}, "labelIds": []string{}, "includeStarred": false,
		"allowAttachments": false, "expiresInDays": 0,
	}, &share); code != http.StatusCreated {
		t.Fatalf("create share=%d", code)
	}
	target := loginAs(t, ts, targetMailbox.Address, "Password123!")

	var sharedView MailMessage
	if code := target.do("GET", "/api/mail/messages/"+messageID, nil, &sharedView); code != http.StatusOK {
		t.Fatalf("shared detail code=%d", code)
	}
	if len(sharedView.Attachments) != 0 {
		t.Fatalf("share without attachments leaked %d attachment(s): %+v", len(sharedView.Attachments), sharedView.Attachments)
	}
	if code := target.do("GET", "/api/mail/attachments/"+attachmentID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("attachment download code=%d, want 404", code)
	}

	var ownerView MailMessage
	if code := owner.do("GET", "/api/mail/messages/"+messageID, nil, &ownerView); code != http.StatusOK {
		t.Fatalf("owner detail code=%d", code)
	}
	if len(ownerView.Attachments) != 1 {
		t.Fatalf("owner lost attachment metadata: %+v", ownerView.Attachments)
	}
}

// 只共享一个文件夹时，列表行上的会话计数不能把未共享的 Sent 也算进去。
func TestSharedListThreadCountHonorsShareScope(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	domainID := mustDefaultDomainID(t, a)
	ownerMailbox := createTestMailbox(t, admin, domainID, "thread-owner", "Thread Owner", "Password123!", nil)
	targetMailbox := createTestMailbox(t, admin, domainID, "thread-target", "Thread Target", "Password123!", nil)

	ctx := context.Background()
	inboxID, err := a.ensureFolder(ctx, ownerMailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	sentID, err := a.ensureFolder(ctx, ownerMailbox.ID, "Sent")
	if err != nil {
		t.Fatal(err)
	}
	const threadID = "<share-thread@example.test>"
	insert := func(folderID, subject string) string {
		t.Helper()
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID: ownerMailbox.ID, FolderID: folderID, MessageUID: newID("uid"),
			MessageID: "<" + subject + "@example.test>", ThreadID: threadID, Subject: subject,
			From: "sender@example.test", To: []string{ownerMailbox.Address},
			SentAt: a.now(), ReceivedAt: a.now(), Snippet: subject, BodyText: subject,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	inboxMessageID := insert(inboxID, "thread-inbox")
	insert(sentID, "thread-sent-1")
	insert(sentID, "thread-sent-2")

	owner := loginAs(t, ts, ownerMailbox.Address, "Password123!")
	var share MailboxShare
	if code := owner.do("POST", "/api/me/mailbox-shares", map[string]any{
		"mailboxId": ownerMailbox.ID, "sharedWithUserId": targetMailbox.UserID, "scope": "custom",
		"folderIds": []string{inboxID}, "labelIds": []string{}, "includeStarred": false,
		"allowAttachments": true, "expiresInDays": 0,
	}, &share); code != http.StatusCreated {
		t.Fatalf("create share=%d", code)
	}
	target := loginAs(t, ts, targetMailbox.Address, "Password123!")

	var ownerList struct {
		Items []MailMessage `json:"items"`
	}
	if code := owner.do("GET", "/api/mail/messages?mailboxId="+ownerMailbox.ID+"&folder=Inbox", nil, &ownerList); code != http.StatusOK || len(ownerList.Items) != 1 {
		t.Fatalf("owner list code=%d items=%d", code, len(ownerList.Items))
	}
	if ownerList.Items[0].ThreadCount != 3 {
		t.Fatalf("owner threadCount=%d, want 3", ownerList.Items[0].ThreadCount)
	}

	var sharedList struct {
		Items []MailMessage `json:"items"`
	}
	if code := target.do("GET", "/api/mail/messages?mailboxId="+ownerMailbox.ID+"&folder=Inbox", nil, &sharedList); code != http.StatusOK || len(sharedList.Items) != 1 {
		t.Fatalf("shared list code=%d items=%+v", code, sharedList.Items)
	}
	if sharedList.Items[0].ThreadCount != 1 {
		t.Fatalf("shared threadCount=%d, want 1 (unshared Sent must not be counted)", sharedList.Items[0].ThreadCount)
	}

	var thread struct {
		Items []MailMessage `json:"items"`
	}
	if code := target.do("GET", "/api/mail/messages/"+inboxMessageID+"/thread", nil, &thread); code != http.StatusOK {
		t.Fatalf("shared thread code=%d", code)
	}
	if len(thread.Items) != sharedList.Items[0].ThreadCount {
		t.Fatalf("thread returned %d items but list threadCount=%d", len(thread.Items), sharedList.Items[0].ThreadCount)
	}

	// /api/mail/threads 的「会话 N 封」以前按整个邮箱数，共享接收方会看到
	// 3 封、点进去只有 1 封，还泄露了未共享 Sent 里存在同会话邮件。
	var ownerThreads struct {
		Items []MailMessage `json:"items"`
	}
	if code := owner.do("GET", "/api/mail/threads?mailboxId="+ownerMailbox.ID, nil, &ownerThreads); code != http.StatusOK || len(ownerThreads.Items) != 1 {
		t.Fatalf("owner threads code=%d items=%d", code, len(ownerThreads.Items))
	}
	if ownerThreads.Items[0].ThreadCount != 3 {
		t.Fatalf("owner /mail/threads threadCount=%d, want 3", ownerThreads.Items[0].ThreadCount)
	}

	var sharedThreads struct {
		Items []MailMessage `json:"items"`
	}
	if code := target.do("GET", "/api/mail/threads?mailboxId="+ownerMailbox.ID, nil, &sharedThreads); code != http.StatusOK || len(sharedThreads.Items) != 1 {
		t.Fatalf("shared threads code=%d items=%d", code, len(sharedThreads.Items))
	}
	if sharedThreads.Items[0].ThreadCount != 1 {
		t.Fatalf("shared /mail/threads threadCount=%d, want 1 (unshared Sent must not be counted)", sharedThreads.Items[0].ThreadCount)
	}
}
