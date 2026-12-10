package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 规则转发/转发验证的队列行 sent_message_id 是空串。按空串查 delivery_events
// 会把库里所有同类行的收件人和拒收原因混进这条状态（跨账号泄漏）。
func TestDeliveryStatusIgnoresEmptySentMessageID(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, newID("dev"), "smtp-reject:q1:leak@example.test", "smtp", "q1", "", "<leak@example.test>", "leak@example.test", "rejected", "550 no such user", now, now); err != nil {
		t.Fatal(err)
	}
	empty := openAPISendStatus{MessageID: "", Recipients: []string{"someone@example.test"}}
	a.applyDeliveryStatus(ctx, &empty)
	if len(empty.RecipientStatuses) != 0 {
		t.Fatalf("empty sent_message_id picked up %d foreign statuses: %+v", len(empty.RecipientStatuses), empty.RecipientStatuses)
	}
	if empty.Status == "rejected" {
		t.Fatal("empty sent_message_id changed send status via foreign events")
	}
	req := httptest.NewRequest("GET", "/api/v1/mail/sends/q1/events", nil)
	events, err := a.deliveryEvents(req, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("deliveryEvents(\"\") returned %d foreign events", len(events))
	}

	// 非空 Message-ID 仍要能读到自己的回执，守卫不能把正常路径一起关掉。
	own := openAPISendStatus{MessageID: "sent-1", Recipients: []string{"leak@example.test"}}
	if _, err := a.db.Exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, newID("dev"), "smtp-reject:q2:real@example.test", "smtp", "q2", "sent-1", "<real@example.test>", "real@example.test", "rejected", "550 no such user", now, now); err != nil {
		t.Fatal(err)
	}
	a.applyDeliveryStatus(ctx, &own)
	if len(own.RecipientStatuses) != 1 || own.RecipientStatuses[0].Recipient != "real@example.test" {
		t.Fatalf("own delivery events missing: %+v", own.RecipientStatuses)
	}
}

// 没配中继时向外部域发信会被静默丢弃（enqueueSend 直接返回、Sent 副本照存）。
// 所以设置页不允许把已有的 smtpHost 清空——那种状态在 webmail/OpenAPI 上
// 表现为「已发送」但永远发不出去。
func TestSettingsRejectsClearingSMTPHost(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	var body map[string]any
	if code := client.do("POST", "/api/admin/settings", map[string]any{"smtpHost": ""}, &body); code != http.StatusBadRequest {
		t.Fatalf("clearing smtpHost code=%d body=%v, want 400", code, body)
	}
	if got := a.config().SMTPHost; got != "127.0.0.1" {
		t.Fatalf("rejected save changed smtpHost: %q", got)
	}
	// 不带该字段的部分更新仍可保存。
	if code := client.do("POST", "/api/admin/settings", map[string]any{"siteTitle": "Keep Relay"}, &body); code != http.StatusOK {
		t.Fatalf("partial update code=%d body=%v", code, body)
	}
	if got := a.config().SMTPHost; got != "127.0.0.1" {
		t.Fatalf("partial update changed smtpHost: %q", got)
	}
}

// 「结果未知」的失败行不能一键重试：服务器可能已经收下，重试就是重复邮件。
func TestRetrySendQueueRejectsUnknownDeliveryOutcome(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	host, port, _ := startCapturingSMTP(t, 1)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = host })
	a.updateConfig(func(cfg *Config) { cfg.SMTPPort = port })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	id, err := a.enqueueSend(context.Background(), sendQueueInput{
		UserID: user.ID, MailboxID: mb.ID, MessageID: "<unknown-outcome@example.test>", Source: sendSourceWebmail,
		MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{"person@example.test"},
		MIMEBytes: []byte("From: admin@blue-mail.local\r\nTo: person@example.test\r\nSubject: unknown\r\n\r\nbody"), Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	lastError := errDeliveryUnknown.Error() + ": EOF"
	if _, err := a.db.Exec(`UPDATE send_queue SET status=?,attempt_count=3,last_error=?,next_attempt_at=? WHERE id=?`,
		sendQueueStatusFailed, lastError, now.Add(time.Hour).Format(time.RFC3339Nano), id); err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	if code := client.do("POST", "/api/mail/send-queue/"+id+"/retry", nil, &resp); code != http.StatusConflict {
		t.Fatalf("retry unknown-outcome code=%d body=%v, want 409", code, resp)
	}
	var status string
	if err := a.db.QueryRow(`SELECT status FROM send_queue WHERE id=?`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != sendQueueStatusFailed {
		t.Fatalf("unknown-outcome retry requeued the row: %s", status)
	}
	// 普通失败的同一 Message-ID 重投仍要重新入队。
	if _, err := a.db.Exec(`UPDATE send_queue SET last_error='550 mailbox unavailable' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	needs, err := a.smtpResubmitNeedsRequeue(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !needs {
		t.Fatal("expected missing sent id to need requeue")
	}
	if _, err := a.db.Exec(`UPDATE send_queue SET sent_message_id='sent-unknown' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if needs, err = a.smtpResubmitNeedsRequeue(context.Background(), "sent-unknown"); err != nil || !needs {
		t.Fatalf("plain failed row needs requeue: needs=%v err=%v", needs, err)
	}
	if _, err := a.db.Exec(`UPDATE send_queue SET last_error=? WHERE id=?`, lastError, id); err != nil {
		t.Fatal(err)
	}
	if needs, err = a.smtpResubmitNeedsRequeue(context.Background(), "sent-unknown"); err != nil || needs {
		t.Fatalf("unknown-outcome row must not requeue: needs=%v err=%v", needs, err)
	}
}
