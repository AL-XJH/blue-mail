package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func insertQueueRowForTest(t *testing.T, a *App, id, status, payload, lastError string, updatedAt time.Time) {
	t.Helper()
	user, mb := defaultAdminUserAndMailbox(t, a)
	stamp := updatedAt.UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,attempt_count,max_attempts,next_attempt_at,last_error,created_at,updated_at,delivered_at,lease_owner,lease_token,lease_until)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, user.ID, mb.ID, "", "", sendSourceWebmail, mb.Address, mb.Address, `["person@example.test"]`, payload, status, 0, 5, stamp, lastError, stamp, stamp, nil, "", "", nil); err != nil {
		t.Fatal(err)
	}
}

// 报文被清理/写坏的队列行绝不能发出去：以前 claim 后 base64 解码空串得到 0 字节，
// 照样走 SMTP，等于给收件人发一封空信。
func TestSendQueueClaimWithoutPayloadFails(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	host, port, received := startCapturingSMTP(t, 1)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = host })
	a.updateConfig(func(cfg *Config) { cfg.SMTPPort = port })
	insertQueueRowForTest(t, a, "payload-missing", sendQueueStatusQueued, "", "", a.now().UTC())

	if err := a.processDueSendQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	var status, lastError string
	if err := a.db.QueryRow(`SELECT status,last_error FROM send_queue WHERE id=?`, "payload-missing").Scan(&status, &lastError); err != nil {
		t.Fatal(err)
	}
	if status != sendQueueStatusFailed || lastError != "stored message payload is missing" {
		t.Fatalf("status=%q last_error=%q", status, lastError)
	}
	select {
	case body := <-received:
		t.Fatalf("empty payload was delivered over SMTP: %q", body)
	case <-time.After(300 * time.Millisecond):
	}
}

// 报文清理后「重试」必须明确拒绝，而不是重发一封空信。
func TestRetrySendQueueRejectsPrunedPayload(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	a.updateConfig(func(cfg *Config) { cfg.SMTPPort = "1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	insertQueueRowForTest(t, a, "pruned-payload", sendQueueStatusFailed, "", "550 mailbox unavailable", a.now().UTC())
	var body map[string]any
	if code := client.do("POST", "/api/mail/send-queue/pruned-payload/retry", nil, &body); code != http.StatusConflict {
		t.Fatalf("retry pruned payload code=%d body=%v, want 409", code, body)
	}
	var status string
	if err := a.db.QueryRow(`SELECT status FROM send_queue WHERE id=?`, "pruned-payload").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != sendQueueStatusFailed {
		t.Fatalf("status=%q, want failed", status)
	}
}

func TestSendQueueRetrySurvivesRelayPause(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setRcptCode("ok@example.test", 451)
	a, id := queueFixture(t, smtp)
	ctx := t.Context()
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatal(err)
	}
	status, attempts, _, next := queueRow(t, a, id)
	now := a.now().UTC()
	if status != sendQueueStatusFailed || attempts != 1 || !next.After(now) {
		t.Fatalf("expected a scheduled retry after 451, got %s, attempts=%d, next=%v", status, attempts, next)
	}

	host := a.config().SMTPHost
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "" })
	for _, days := range []int{8, 31} {
		a.setNow(func() time.Time { return now.AddDate(0, 0, days) })
		if err := a.processDueSendQueue(ctx); err != nil {
			t.Fatal(err)
		}
		a.cleanupExpiredRows(ctx)
		var size int
		if err := a.db.QueryRowContext(ctx, `SELECT LENGTH(mime_base64) FROM send_queue WHERE id=?`, id).Scan(&size); err != nil {
			t.Fatalf("day %d: load retry: %v", days, err)
		}
		if size == 0 {
			t.Errorf("day %d: pending retry lost its payload", days)
		}
	}

	smtp.setRcptCode("ok@example.test", 250)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = host })
	for range 2 {
		if err := a.processDueSendQueue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	status, attempts, _, _ = queueRow(t, a, id)
	if _, accepted := smtp.snapshot(); status != sendQueueStatusDelivered || attempts != 2 || accepted != 1 {
		t.Fatalf("after resume: status=%s attempts=%d accepted=%d, want delivered, 2, 1", status, attempts, accepted)
	}
}

// 一周后清永久失败行的报文，但别动刚失败的行、也不要动还在排队的行。
func TestCleanupPrunesOldFailedPayload(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC()
	insertQueueRowForTest(t, a, "failed-old", sendQueueStatusFailed, "cGF5bG9hZA==", "550 rejected", now.Add(-8*24*time.Hour))
	insertQueueRowForTest(t, a, "failed-new", sendQueueStatusFailed, "cGF5bG9hZA==", "550 rejected", now.Add(-time.Hour))
	insertQueueRowForTest(t, a, "queued-old", sendQueueStatusQueued, "cGF5bG9hZA==", "", now.Add(-8*24*time.Hour))
	if _, err := a.db.Exec(`UPDATE send_queue SET attempt_count=1,next_attempt_at=? WHERE id IN ('failed-old','failed-new')`, sendQueueNoAutoRetryAt); err != nil {
		t.Fatal(err)
	}

	a.cleanupExpiredRows(context.Background())

	payloadLen := func(id string) int {
		t.Helper()
		var n int
		if err := a.db.QueryRow(`SELECT LENGTH(COALESCE(mime_base64,'')) FROM send_queue WHERE id=?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := payloadLen("failed-old"); got != 0 {
		t.Fatalf("old failed row still stores %d bytes", got)
	}
	if got := payloadLen("failed-new"); got == 0 {
		t.Fatal("recent failed row lost its payload (retry impossible)")
	}
	if got := payloadLen("queued-old"); got == 0 {
		t.Fatal("queued row was pruned")
	}

	a.setNow(func() time.Time { return now.Add(24 * 24 * time.Hour) })
	a.cleanupExpiredRows(t.Context())
	var remaining int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_queue WHERE id='failed-old'`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 || payloadLen("failed-new") != 0 || payloadLen("queued-old") == 0 {
		t.Fatal("expected only expired terminal rows to be deleted and remaining old failures to lose their payloads")
	}
}
