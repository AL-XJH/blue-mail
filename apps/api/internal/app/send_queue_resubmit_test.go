package app

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// SMTP 客户端重投同一个 Message-ID 时，队列行可能正被 worker 投递（status=sending）。
// 旧代码既不刷新载荷也不报错，直接 return existingID, nil —— 调用方以为新的
// 正文/收件人已经替换，实际发出去的还是旧报文。现在必须明确拒绝，让客户端稍后重试。
func TestEnqueueSendRejectsResubmitWhileInFlight(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	mb := createTestMailbox(t, admin, domainID, "resubmit", "Resubmit", "Password123!", nil)

	ctx := context.Background()
	now := a.now().UTC()
	in := sendQueueInput{
		UserID: mb.UserID, MailboxID: mb.ID, SentMessageID: "mail_resubmit_1", MessageID: "<dup@example.test>",
		Source: sendSourceSubmission, MailFrom: mb.Address, HeaderFrom: mb.Address,
		Recipients: []string{"peer@example.test"}, MIMEBytes: []byte("Subject: first\r\n\r\nfirst body"), Now: now,
	}
	id, err := a.enqueueSend(ctx, in)
	if err != nil {
		t.Fatalf("first enqueue: %v", err)
	}
	// worker claim：状态变 sending，带着租约。
	if _, err := a.db.Exec(`UPDATE send_queue SET status=?,lease_owner=?,lease_token=?,lease_until=? WHERE id=?`,
		sendQueueStatusSending, "worker", "lease-x", now.Add(10*time.Minute).Format(time.RFC3339Nano), id); err != nil {
		t.Fatal(err)
	}

	in.MIMEBytes = []byte("Subject: edited\r\n\r\nnew body")
	in.Recipients = []string{"someone-else@example.test"}
	if _, err := a.enqueueSend(ctx, in); !errors.Is(err, errSendQueueInFlight) {
		t.Fatalf("resubmit while sending returned %v, want errSendQueueInFlight", err)
	}

	var payload, recipients string
	if err := a.db.QueryRow(`SELECT mime_base64,recipients_json FROM send_queue WHERE id=?`, id).Scan(&payload, &recipients); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "Subject: first\r\n\r\nfirst body" {
		t.Fatalf("queued payload was replaced while in flight: %q", raw)
	}
	if recipients != `["peer@example.test"]` {
		t.Fatalf("queued recipients were replaced while in flight: %s", recipients)
	}

	// 投递结束后重投仍要能刷新载荷（守卫不能把正常重发一起挡掉）。
	if _, err := a.db.Exec(`UPDATE send_queue SET status=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=?`, sendQueueStatusDelivered, id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.enqueueSend(ctx, in); err != nil {
		t.Fatalf("resubmit after delivery: %v", err)
	}
	if err := a.db.QueryRow(`SELECT mime_base64 FROM send_queue WHERE id=?`, id).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if raw, err = base64.StdEncoding.DecodeString(payload); err != nil {
		t.Fatal(err)
	}
	if string(raw) != "Subject: edited\r\n\r\nnew body" {
		t.Fatalf("resubmit after delivery did not refresh payload: %q", raw)
	}
}

// 信已入队后请求 ctx 被取消时，读回详情会失败。旧代码 `msg, _ :=` 把 nil
// 当成功返回（webmail 201+null、OpenAPI 解引用 panic）；兜底对象必须带全
// 刚写下的关键字段。
func TestSentMessageFallbackCarriesStoredFields(t *testing.T) {
	now := time.Now().UTC()
	base := storedMessage{
		MailboxID: "mb_1", FolderID: "fld_sent", MessageUID: "uid_1", MessageID: "<fallback@example.test>",
		InReplyTo: "<parent@example.test>", References: "<root@example.test> <parent@example.test>",
		Subject: "fallback subject", From: "sender@example.test", FromName: "Sender",
		To: []string{"peer@example.test"}, CC: []string{"cc@example.test"},
		SentAt: now, ReceivedAt: now, Snippet: "snippet", BodyText: "text", BodyHTML: "<p>text</p>",
	}
	msg := sentMessageFallback(base, "mail_fallback")
	if msg == nil {
		t.Fatal("fallback returned nil message")
	}
	if msg.ID != "mail_fallback" || msg.Folder != "Sent" || !msg.IsRead {
		t.Fatalf("fallback identity/folder wrong: %+v", msg)
	}
	if msg.Subject != base.Subject || msg.MessageID != base.MessageID || msg.BodyHTML != base.BodyHTML {
		t.Fatalf("fallback lost stored fields: %+v", msg)
	}
	if len(msg.To) != 1 || msg.To[0] != "peer@example.test" || len(msg.CC) != 1 {
		t.Fatalf("fallback lost recipients: to=%v cc=%v", msg.To, msg.CC)
	}
	if msg.InReplyTo != base.InReplyTo || msg.References != base.References {
		t.Fatalf("fallback lost threading headers: %+v", msg)
	}
}
