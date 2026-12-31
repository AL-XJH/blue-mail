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
		"allowAttachments": false, "expiresInDays": 0,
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
	// 3 封、点进去只有 1 封，还暴露了未共享 Sent 里存在同会话邮件。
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
	// 同一会话中的隐藏正文、附件名和外部导入邮件均不能触发共享列表命中。
	if _, err := a.db.Exec("INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES('hidden-file',?,'confidential-Q3.pdf','application/pdf',42,'','')", inboxMessageID); err != nil {
		t.Fatal(err)
	}
	insertExternalIMAPPendingTestAccount(t, a, "thread_external", ownerMailbox.UserID, ownerMailbox.ID)
	imported := insert(inboxID, "onlyexternal")
	if _, err := a.db.Exec("INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at) VALUES('thread_external','INBOX',1,1,'<onlyexternal@example.test>',?,0,'','')", imported); err != nil {
		t.Fatal(err)
	}
	base := "/api/mail/threads?mailboxId=" + ownerMailbox.ID + "&"
	for _, q := range []string{"q=thread-sent", "q=confidential", "attachment=confidential", "q=Q3"} {
		if got := getMailMessagePage(t, owner, base+q); len(got.Items) != 1 || got.Items[0].ThreadCount != 3 {
			t.Fatalf("owner %s: %+v", q, got)
		}
		assertMailMessageIDs(t, getMailMessagePage(t, target, base+q).Items, nil)
	}
	for _, reader := range []*testClient{owner, target} {
		assertMailMessageIDs(t, getMailMessagePage(t, reader, base+"q=onlyexternal").Items, nil)
	}
	assertMailMessageIDs(t, getMailMessagePage(t, target, base+"q=thread-inbox&from=sender").Items, []string{inboxMessageID})

	// 搜索标记只能来自可见成员，不能通过 ID 推断未共享的文件夹、附件名或导入件。
	for _, query := range []string{"q=thread-sent", "attachment=confidential", "q=onlyexternal", "q=thread-inbox&participant=sender"} {
		var detail struct {
			Items   []MailMessage
			Matches []string `json:"matchedMessageIds"`
		}
		if code := target.do("GET", "/api/mail/messages/"+inboxMessageID+"/thread?"+query, nil, &detail); code != http.StatusOK {
			t.Fatalf("%s status=%d", query, code)
		}
		assertMailMessageIDs(t, detail.Items, []string{inboxMessageID})
		if query == "q=thread-inbox&participant=sender" {
			if len(detail.Matches) != 1 || detail.Matches[0] != inboxMessageID {
				t.Errorf("visible matches=%v", detail.Matches)
			}
		} else if detail.Matches == nil || len(detail.Matches) != 0 {
			t.Errorf("%s matches=%#v", query, detail.Matches)
		}
	}

}
