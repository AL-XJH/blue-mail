package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type telegramBatchTransport func(*http.Request) (*http.Response, error)

func (f telegramBatchTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func telegramWorkerBatchFixture(t *testing.T, total int) (*App, time.Time, *atomic.Int32) {
	t.Helper()
	a := newTelegramTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	stamp := queueTimestamp(now)
	encoded, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)`, user.ID, encoded, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	t.Cleanup(server.Close)
	a.telegramAPIBaseURL = server.URL
	for i := range total {
		id := fmt.Sprintf("telegram-batch-%03d", i)
		created := queueTimestamp(now.Add(time.Duration(i-total) * time.Second))
		if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,'msg','rule','{"text":"batch fixture"}',?,?,?)`, id, id, user.ID, mailbox.ID, created, created, created); err != nil {
			t.Fatal(err)
		}
	}
	return a, now, &calls
}

func TestTelegramWorkerDrainsDueBatches(t *testing.T) {
	const due = 45
	a, now, calls := telegramWorkerBatchFixture(t, due+2)
	future := queueTimestamp(now.Add(time.Hour))
	if _, err := a.db.Exec("UPDATE telegram_notification_outbox SET next_attempt_at=? WHERE id='telegram-batch-045'", future); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE telegram_notification_outbox SET attempt_count=1,lease_owner='other',lease_token='active',lease_until=? WHERE id='telegram-batch-046'", future); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := a.processDueTelegramNotifications(t.Context()); err != nil {
		t.Fatal(err)
	}
	var completed, attempts int
	if err := a.db.QueryRow(`SELECT COUNT(*),COALESCE(SUM(attempt_count),0) FROM telegram_notification_outbox
 WHERE delivered_at IS NOT NULL AND lease_owner='' AND lease_token='' AND lease_until IS NULL AND last_error=''`).Scan(&completed, &attempts); err != nil {
		t.Fatal(err)
	}
	t.Logf("one wake delivered %d/%d notifications in %s", completed, due, time.Since(started))
	if completed != due || attempts != due || calls.Load() != due {
		t.Fatalf("completed/attempts/POSTs=%d/%d/%d, want %d/%d/%d before the next poll", completed, attempts, calls.Load(), due, due, due)
	}
	var untouched int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_outbox WHERE delivered_at IS NULL AND
 ((id='telegram-batch-045' AND attempt_count=0 AND next_attempt_at=? AND lease_token='') OR
 (id='telegram-batch-046' AND attempt_count=1 AND lease_owner='other' AND lease_token='active' AND lease_until=?))`, future, future).Scan(&untouched); err != nil || untouched != 2 {
		t.Fatalf("future and leased rows unchanged=%d, want 2, err=%v", untouched, err)
	}
	if err := a.processDueTelegramNotifications(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != due {
		t.Fatalf("another wake repeated completed work: calls=%d", calls.Load())
	}
}

func TestTelegramWorkerBatchStopsWithoutProgress(t *testing.T) {
	a, _, calls := telegramWorkerBatchFixture(t, 20)
	if _, err := a.db.Exec(`CREATE TRIGGER block_telegram_batch_claim BEFORE UPDATE OF lease_token ON telegram_notification_outbox
 WHEN NEW.lease_token<>'' BEGIN SELECT RAISE(ABORT,'claim unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	sqlCalls := countDeliverySQL(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := a.processDueTelegramNotifications(ctx); err == nil {
		t.Fatal("claim failures were discarded")
	}
	if got := sqlCalls.Load(); got != 21 {
		t.Fatalf("SQL calls=%d, want one poll and 20 claims", got)
	}
	if calls.Load() != 0 {
		t.Fatalf("unclaimed notifications sent: %d", calls.Load())
	}
}

func TestTelegramWorkerBatchCanceledBeforePoll(t *testing.T) {
	a, _, calls := telegramWorkerBatchFixture(t, 21)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.processDueTelegramNotifications(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled worker returned %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("canceled worker sent %d notifications", calls.Load())
	}
}

func TestTelegramWorkerBatchYieldsAtScanBudget(t *testing.T) {
	a, _, _ := telegramWorkerBatchFixture(t, 45)
	previous := telegramAPIClient
	t.Cleanup(func() { telegramAPIClient = previous })
	var calls int
	telegramAPIClient = &http.Client{Transport: telegramBatchTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		time.Sleep(600 * time.Millisecond)
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":42}}`)), Request: r}, nil
	})}
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		if err := a.processDueTelegramNotifications(t.Context()); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed != 12*time.Second || calls != 20 {
			t.Fatalf("elapsed=%s calls=%d, want a completed 20-item batch in 12s before yielding", elapsed, calls)
		}
	})
}

func TestTelegramWorkerDrainsAroundRetriedNotification(t *testing.T) {
	a, now, _ := telegramWorkerBatchFixture(t, 41)
	previous := telegramAPIClient
	t.Cleanup(func() { telegramAPIClient = previous })
	var calls int
	telegramAPIClient = &http.Client{Transport: telegramBatchTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		status, body := http.StatusOK, `{"ok":true,"result":{"message_id":42}}`
		if calls == 1 {
			status, body = http.StatusTooManyRequests, `{"ok":false,"error_code":429,"description":"retry later","parameters":{"retry_after":120}}`
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	if err := a.processDueTelegramNotifications(t.Context()); err != nil {
		t.Fatal(err)
	}
	var delivered int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM telegram_notification_outbox WHERE delivered_at IS NOT NULL").Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	if delivered != 40 || calls != 41 {
		t.Fatalf("delivered=%d calls=%d, want 40/41", delivered, calls)
	}
	var next string
	var attempt int
	if err := a.db.QueryRow("SELECT next_attempt_at,attempt_count FROM telegram_notification_outbox WHERE id='telegram-batch-000' AND delivered_at IS NULL").Scan(&next, &attempt); err != nil {
		t.Fatal(err)
	}
	if next != queueTimestamp(now.Add(2*time.Minute)) || attempt != 1 {
		t.Fatalf("retry changed: next=%s attempt=%d", next, attempt)
	}
}
