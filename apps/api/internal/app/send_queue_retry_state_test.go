package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 前端以前只看 status='failed'：退避重试中的行被写成「已停止自动重试」，
// 而尝试次数耗尽 / 永久 5xx 的终态行与它长得一模一样。这里锁住服务端给出的
// 分类，前端文案与重试按钮都改读它。
func TestSendQueueRetryStateClassification(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		status   string
		attempts int
		max      int
		next     time.Time
		want     string
	}{
		{"backoff retry pending", sendQueueStatusFailed, 1, 5, now.Add(30 * time.Second), "scheduled"},
		{"last delay before give-up", sendQueueStatusFailed, 4, 5, now.Add(6 * time.Hour), "scheduled"},
		{"attempts exhausted", sendQueueStatusFailed, 5, 5, now.Add(30 * time.Second), "terminal"},
		{"terminal sentinel", sendQueueStatusFailed, 1, 5, now.Add(365 * 24 * time.Hour), "terminal"},
		{"queued row", sendQueueStatusQueued, 0, 5, now, ""},
		{"delivered row", sendQueueStatusDelivered, 1, 5, now, ""},
	}
	for _, tc := range cases {
		if got := sendQueueRetryState(tc.status, tc.attempts, tc.max, tc.next, now); got != tc.want {
			t.Errorf("%s: retryState=%q want %q", tc.name, got, tc.want)
		}
	}
}

// 451 后（退避重试已排期）与 550 后（终态）在列表里必须能区分；报文被 7 天
// 清理任务清掉的行必须标记为不可重试，否则前端的「重试」按钮点了必然 409。
func TestSendQueueListDistinguishesRetryBackoffFromTerminalFailure(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setRcptCode("ok@example.test", 451)
	a, retryingID := queueFixture(t, smtp)
	smtp.setRcptCode("permanent@example.test", 550)

	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	var userID string
	if err := a.db.QueryRow(`SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		t.Fatalf("load mailbox owner: %v", err)
	}
	terminalID, err := a.enqueueSend(ctx, sendQueueInput{
		UserID:     userID,
		MailboxID:  mailboxID,
		MessageID:  "<queue-terminal@example.test>",
		Source:     sendSourceWebmail,
		MailFrom:   "sender@example.test",
		HeaderFrom: "Sender <sender@example.test>",
		Recipients: []string{"permanent@example.test"},
		MIMEBytes:  []byte("From: sender@example.test\r\nTo: permanent@example.test\r\nSubject: terminal\r\n\r\nbody\r\n"),
		Now:        a.now().UTC(),
	})
	if err != nil {
		t.Fatalf("enqueue terminal: %v", err)
	}

	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("process queue: %v", err)
	}
	if status, attempts, _, next := queueRow(t, a, retryingID); status != sendQueueStatusFailed || attempts != 1 || !next.After(a.now().UTC()) {
		t.Fatalf("retrying row status=%q attempts=%d next=%v, want failed/1/future", status, attempts, next)
	}
	if status, _, _, next := queueRow(t, a, terminalID); status != sendQueueStatusFailed || next.Before(a.now().UTC().Add(sendQueueTerminalAttemptHorizon)) {
		t.Fatalf("terminal row status=%q next=%v, want failed with a far-future next_attempt_at", status, next)
	}

	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}

	load := func() map[string]SendQueueEntry {
		t.Helper()
		var list struct {
			Items []SendQueueEntry `json:"items"`
		}
		if code := client.do("GET", "/api/mail/send-queue", nil, &list); code != http.StatusOK {
			t.Fatalf("list send queue code=%d", code)
		}
		byID := map[string]SendQueueEntry{}
		for _, item := range list.Items {
			byID[item.ID] = item
		}
		return byID
	}

	items := load()
	retrying, ok := items[retryingID]
	if !ok {
		t.Fatalf("retrying row missing from list: %+v", items)
	}
	if retrying.RetryState != "scheduled" {
		t.Fatalf("retrying row retryState=%q want scheduled (next_attempt_at=%v)", retrying.RetryState, retrying.NextAttemptAt)
	}
	if !retrying.Retryable || !retrying.PayloadAvailable {
		t.Fatalf("retrying row retryable=%v payloadAvailable=%v want true/true", retrying.Retryable, retrying.PayloadAvailable)
	}
	terminal, ok := items[terminalID]
	if !ok {
		t.Fatalf("terminal row missing from list")
	}
	if terminal.RetryState != "terminal" {
		t.Fatalf("terminal row retryState=%q want terminal (next_attempt_at=%v)", terminal.RetryState, terminal.NextAttemptAt)
	}
	if !terminal.Retryable {
		t.Fatal("terminal 5xx row should still allow a manual retry (payload is intact)")
	}

	// 7 天清理任务把失败行的报文清空后，接口必须说「不可重试」。
	if _, err := a.db.Exec(`UPDATE send_queue SET mime_base64='' WHERE id=?`, terminalID); err != nil {
		t.Fatalf("prune payload: %v", err)
	}
	items = load()
	pruned, ok := items[terminalID]
	if !ok {
		t.Fatalf("pruned row missing from list")
	}
	if pruned.PayloadAvailable || pruned.Retryable {
		t.Fatalf("pruned row payloadAvailable=%v retryable=%v want false/false", pruned.PayloadAvailable, pruned.Retryable)
	}
}

// 「正文写完但没读到最终 250」的行重发可能造成重复投递，接口必须标成不可重试。
func TestSendQueueListMarksUnknownOutcomeNotRetryable(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	ctx := context.Background()
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	if _, err := a.enqueueSend(ctx, sendQueueInput{
		UserID:     user.ID,
		MailboxID:  mb.ID,
		MessageID:  "<queue-unknown@example.test>",
		Source:     sendSourceWebmail,
		MailFrom:   mb.Address,
		HeaderFrom: mb.Address,
		Recipients: []string{"unknown@example.test"},
		MIMEBytes:  []byte("Subject: unknown\r\n\r\nbody"),
		Now:        now,
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if _, err := a.db.Exec(`UPDATE send_queue SET status=?,last_error=?,next_attempt_at=? WHERE message_id=?`,
		sendQueueStatusFailed, "smtp: delivery outcome unknown", now.Add(365*24*time.Hour).Format(time.RFC3339Nano), "<queue-unknown@example.test>"); err != nil {
		t.Fatalf("mark unknown: %v", err)
	}
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	var list struct {
		Items []SendQueueEntry `json:"items"`
	}
	if code := client.do("GET", "/api/mail/send-queue", nil, &list); code != http.StatusOK {
		t.Fatalf("list code=%d", code)
	}
	var found bool
	for _, item := range list.Items {
		if item.LastError == "smtp: delivery outcome unknown" {
			found = true
			if item.Retryable || item.RetryState != "terminal" {
				t.Fatalf("unknown-outcome row retryable=%v retryState=%q want false/terminal", item.Retryable, item.RetryState)
			}
		}
	}
	if !found {
		t.Fatal("unknown-outcome row missing from list")
	}
}
