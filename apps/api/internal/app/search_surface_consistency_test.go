package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func insertSearchProbeMessage(t *testing.T, a *App, mailboxID, folderID, messageID, subject string, cc []string, attachments []AttachmentInput) string {
	t.Helper()
	now := a.now().UTC()
	id, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  mailboxID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  messageID,
		Subject:    subject,
		From:       "sender@example.test",
		To:         []string{"admin@blue-mail.local"},
		CC:         cc,
		SentAt:     now,
		ReceivedAt: now,
		Snippet:    "synthetic",
		BodyText:   "synthetic body without the probe token",
	}, attachments)
	if err != nil {
		t.Fatalf("insert %s: %v", messageID, err)
	}
	return id
}

func pageHasMessageID(page mailMessagePage, messageID string) bool {
	for _, item := range page.Items {
		if item.MessageID == messageID {
			return true
		}
	}
	return false
}

// 管理端搜索的 1–2 字 LIKE 分支以前没有 cc/bcc，附件名也只在 webmail 有：
// 同一个查询在 webmail 能中、到管理端就 0 条。这里锁住两个面。
func TestAdminSearchMatchesShortCCAndAttachmentName(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	server := httptest.NewServer(a.Router())
	defer server.Close()
	client := &testClient{t: t, server: server}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	insertSearchProbeMessage(t, a, mailbox.ID, folderID, "<admin-cc-probe@example.test>", "quarterly numbers", []string{"zz9cc@example.test"}, nil)
	payload := base64.StdEncoding.EncodeToString([]byte("synthetic pdf bytes"))
	insertSearchProbeMessage(t, a, mailbox.ID, folderID, "<admin-attachment-probe@example.test>", "invoice", nil,
		[]AttachmentInput{{Filename: "report_zz9.pdf", ContentType: "application/pdf", ContentBase64: payload}})

	short := getAdminMessagePage(t, client, "/api/admin/messages?mailboxId="+mailbox.ID+"&q=zz")
	if !pageHasMessageID(short, "<admin-cc-probe@example.test>") {
		t.Fatalf("admin short search q=zz missed the Cc-only address")
	}
	long := getAdminMessagePage(t, client, "/api/admin/messages?mailboxId="+mailbox.ID+"&q=report_zz9")
	if !pageHasMessageID(long, "<admin-attachment-probe@example.test>") {
		t.Fatalf("admin search q=report_zz9 missed the attachment filename")
	}
}

// OpenAPI 的短查询 LIKE 分支缺 recipient_addr（envelope 收件人），FTS 分支
// 也不看附件名。两个面都补上，避免同一封邮件在不同入口搜得到/搜不到。
func TestOpenAPISearchMatchesEnvelopeRecipientAndAttachmentName(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	server := httptest.NewServer(a.Router())
	defer server.Close()
	client := &testClient{t: t, server: server}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	folderID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	if _, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mailbox.ID, FolderID: folderID, MessageUID: newID("uid"),
		MessageID: "<envelope-probe@example.test>", RecipientAddr: "zz9envelope@example.test",
		Subject: "envelope only", From: "sender@example.test", To: []string{"someone-else@example.test"},
		SentAt: now, ReceivedAt: now, BodyText: "no probe token here",
	}, nil); err != nil {
		t.Fatal(err)
	}
	payload := base64.StdEncoding.EncodeToString([]byte("synthetic pdf bytes"))
	insertSearchProbeMessage(t, a, mailbox.ID, folderID, "<openapi-attachment-probe@example.test>", "invoice", nil,
		[]AttachmentInput{{Filename: "statement_zz9.pdf", ContentType: "application/pdf", ContentBase64: payload}})

	token := createTestAPITokenWithScopes(t, client, "openapi-search-consistency", []string{"messages:read"})
	get := func(query string) []MailMessage {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, server.URL+"/api/open/v1/mailboxes/"+mailbox.ID+"/messages?folder=Inbox&q="+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("open api search q=%s status=%d", query, resp.StatusCode)
		}
		var listed struct {
			Items []MailMessage `json:"items"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return listed.Items
	}
	found := func(items []MailMessage, messageID string) bool {
		for _, item := range items {
			if item.MessageID == messageID {
				return true
			}
		}
		return false
	}
	if items := get("zz"); !found(items, "<envelope-probe@example.test>") {
		t.Fatalf("open api short search q=zz missed the envelope recipient")
	}
	if items := get("statement_zz9"); !found(items, "<openapi-attachment-probe@example.test>") {
		t.Fatalf("open api search q=statement_zz9 missed the attachment filename")
	}
}

// q 里的 NUL 以前会进 FTS5 MATCH，SQLite 报语法错误 → HTTP 500。
func TestMessageSearchRejectsNULByte(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	server := httptest.NewServer(a.Router())
	defer server.Close()
	client := &testClient{t: t, server: server}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	var body map[string]any
	if code := client.do("GET", "/api/mail/messages?mailboxId="+mailbox.ID+"&folder=Inbox&q=a%00b", nil, &body); code != http.StatusBadRequest {
		t.Fatalf("NUL query code=%d want %d body=%v", code, http.StatusBadRequest, body)
	}
}
