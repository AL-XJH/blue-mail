package app

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 停机时 worker ctx 会被取消：成功投递后的 delivered_at 不能因此写不进去，
// 否则下次启动会把同一事件重新 POST（最多 statusWebhookMaxAttempts 次）。
func TestStatusWebhookOutcomeSurvivesCanceledWorkerContext(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"whk_canceled", "evt-canceled", "send.failed", "", `{"synthetic":true}`, now, now, now); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.persistStatusWebhookOutbox(ctx, `UPDATE status_webhook_outbox SET delivered_at=?,updated_at=? WHERE id=?`, now, now, "whk_canceled")
	var delivered sql.NullString
	if err := a.db.QueryRow(`SELECT delivered_at FROM status_webhook_outbox WHERE id=?`, "whk_canceled").Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	if !delivered.Valid {
		t.Fatalf("delivered_at was lost with a canceled worker context")
	}
}

// 终态/重试状态写库失败必须留下日志；旧实现用 `_, _ =` 静默丢弃，HTTP 已 2xx
// 但 outbox 仍是未投递状态，下一轮会重复 POST。
func TestStatusWebhookLogsOutboxStateWriteFailure(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	var logs bytes.Buffer
	a.log = slog.New(slog.NewTextHandler(&logs, nil))
	requests := 0
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	a.updateConfig(func(cfg *Config) { cfg.StatusWebhookURL = receiver.URL })
	a.updateConfig(func(cfg *Config) { cfg.StatusWebhookSecret = "outbox-state-test-secret" })
	a.updateConfig(func(cfg *Config) { cfg.StatusWebhookAllowPrivateHosts = true })
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"whk_state", "evt-state", "send.failed", "", `{"synthetic":true}`, now, now, now); err != nil {
		t.Fatal(err)
	}
	// 只让「写 delivered_at」的 UPDATE 失败，claim 的租约 UPDATE 不受影响。
	if _, err := a.db.Exec(`CREATE TRIGGER test_block_webhook_delivered BEFORE UPDATE ON status_webhook_outbox
		WHEN NEW.delivered_at IS NOT NULL BEGIN SELECT RAISE(ABORT, 'injected webhook state failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueStatusWebhooks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("webhook POSTs=%d, want 1", requests)
	}
	if !strings.Contains(logs.String(), "failed to persist status webhook outbox state") {
		t.Fatalf("terminal outbox write failure was silent, logs=%q", logs.String())
	}
}

func TestStatusWebhookHonorsRetryAfter(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	start := a.now().UTC().Truncate(time.Second)
	resume := start.Add(20 * time.Minute)
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "180")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.Header().Set("Retry-After", resume.Format(http.TimeFormat))
			w.WriteHeader(http.StatusServiceUnavailable)
		case 3:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer receiver.Close()
	a.updateConfig(func(cfg *Config) {
		cfg.StatusWebhookURL = receiver.URL
		cfg.StatusWebhookSecret = "retry-after-test"
		cfg.StatusWebhookAllowPrivateHosts = true
	})
	a.setNow(func() time.Time { return start })
	if err := a.enqueueStatusWebhook(t.Context(), a.db, "test-delay", "send.failed", "", nil); err != nil {
		t.Fatal(err)
	}
	poll := func(now time.Time, want int32, next time.Time) {
		t.Helper()
		a.setNow(func() time.Time { return now })
		if err := a.processDueStatusWebhooks(t.Context()); err != nil {
			t.Fatal(err)
		}
		var scheduled, reason, token string
		var attempts int32
		var delivered sql.NullString
		if err := a.db.QueryRow("SELECT attempt_count,next_attempt_at,last_error,lease_token,delivered_at FROM status_webhook_outbox WHERE event_key='test-delay'").Scan(&attempts, &scheduled, &reason, &token, &delivered); err != nil {
			t.Fatal(err)
		}
		if delivered.Valid != next.IsZero() || token != "" || attempts != want || calls.Load() != want || (!next.IsZero() && scheduled != queueTimestamp(next)) || (delivered.Valid && reason != "") {
			t.Fatalf("at=%v attempts=%d calls=%d next=%s want=%v reason=%q delivered=%v", now, attempts, calls.Load(), scheduled, next, reason, delivered)
		}
	}
	first := start.Add(3 * time.Minute)
	poll(start, 1, first)
	poll(first.Add(-time.Nanosecond), 1, first)
	poll(first, 2, resume)
	poll(resume.Add(-time.Nanosecond), 2, resume)
	last := resume.Add(sendRetryDelay(3))
	poll(resume, 3, last)
	poll(last, 4, time.Time{})
}

func TestStatusWebhookRetryAfterBounds(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		raw  string
		want time.Time
	}{
		{"", time.Time{}}, {"-60", time.Time{}}, {"1.5", time.Time{}}, {"bad value", time.Time{}},
		{now.Add(-time.Hour).Format(http.TimeFormat), time.Time{}},
		{"  180  ", now.Add(3 * time.Minute)},
		{"18446744073709551615", now.Add(24 * time.Hour)},
		{now.Add(72 * time.Hour).Format(http.TimeFormat), now.Add(24 * time.Hour)},
	} {
		if got := httpRetryAt(tc.raw, now); !got.Equal(tc.want) {
			t.Errorf("Retry-After %q: got %v want %v", tc.raw, got, tc.want)
		}
	}
}

func TestStatusWebhookTransportFailureKeepsEndpointSecretsOutOfQueue(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	defer receiver.Close()
	a.updateConfig(func(c *Config) {
		c.StatusWebhookAllowPrivateHosts = true
		c.StatusWebhookURL = receiver.URL + "/private-hook?access_token=credential-value"
		c.StatusWebhookSecret = "signing-secret"
	})
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	if err := a.enqueueStatusWebhook(t.Context(), a.db, "key", "send.failed", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueStatusWebhooks(t.Context()); err != nil {
		t.Fatal(err)
	}
	var reason, next string
	var tries int
	if err := a.db.QueryRow("SELECT last_error,next_attempt_at,attempt_count FROM status_webhook_outbox WHERE event_key='key'").Scan(&reason, &next, &tries); err != nil {
		t.Fatal(err)
	}
	if reason == "" || tries != 1 || next != queueTimestamp(now.Add(sendRetryDelay(1))) {
		t.Errorf("failure not rescheduled: tries=%d next=%s reason=%q", tries, next, reason)
	}
	for _, secret := range []string{"private-hook", "credential-value", "signing-secret"} {
		if strings.Contains(reason, secret) {
			t.Errorf("persisted endpoint secret %q", secret)
		}
	}
}

func TestStatusWebhookShutdownDuringFinalAttempt(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	release := make(chan struct{})
	firstID := make(chan string, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			firstID <- r.Header.Get("X-BlueMail-Webhook-Id")
			cancel()
			<-release
			return
		}
		if id := <-firstID; id == "" || r.Header.Get("X-BlueMail-Webhook-Id") != id {
			t.Error("event ID changed after restart")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	a.updateConfig(func(c *Config) {
		c.StatusWebhookAllowPrivateHosts = true
		c.StatusWebhookURL = receiver.URL
		c.StatusWebhookSecret = "test-secret"
	})
	if err := a.enqueueStatusWebhook(t.Context(), a.db, "shutdown", "send.failed", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE status_webhook_outbox SET attempt_count=?,last_error='previous' WHERE event_key='shutdown'", statusWebhookMaxAttempts-1); err != nil {
		t.Fatal(err)
	}
	err := a.processDueStatusWebhooks(ctx)
	close(release)
	if err != context.Canceled {
		t.Errorf("worker error=%v", err)
	}
	var tries int
	var token, reason, due string
	if err := a.db.QueryRow("SELECT attempt_count,lease_token,last_error,next_attempt_at FROM status_webhook_outbox WHERE event_key='shutdown' AND delivered_at IS NULL AND lease_until IS NULL").Scan(&tries, &token, &reason, &due); err != nil || tries != statusWebhookMaxAttempts-1 || token != "" || reason != "previous" {
		t.Fatalf("tries=%d token=%q reason=%q err=%v", tries, token, reason, err)
	}
	now = parseTime(due)
	if err := a.processDueStatusWebhooks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow("SELECT attempt_count FROM status_webhook_outbox WHERE event_key='shutdown' AND delivered_at IS NOT NULL").Scan(&tries); err != nil || tries != statusWebhookMaxAttempts || calls.Load() != 2 {
		t.Fatalf("tries=%d calls=%d err=%v", tries, calls.Load(), err)
	}
}

func TestStatusWebhookRechecksLeaseBeforePost(t *testing.T) {
	for _, tc := range []struct {
		name, change string
	}{
		{"expired", "UPDATE status_webhook_outbox SET lease_until=NEW.updated_at WHERE id=NEW.id"},
		{"reclaimed", "UPDATE status_webhook_outbox SET lease_owner='other',lease_token='next',attempt_count=attempt_count+1 WHERE id=NEW.id"},
		{"deleted", "DELETE FROM status_webhook_outbox WHERE id=NEW.id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			now := a.now().UTC()
			a.setNow(func() time.Time { return now })
			var posts atomic.Int32
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer receiver.Close()
			a.updateConfig(func(c *Config) {
				c.StatusWebhookAllowPrivateHosts = true
				c.StatusWebhookURL = receiver.URL
				c.StatusWebhookSecret = "test-secret"
			})
			if err := a.enqueueStatusWebhook(t.Context(), a.db, "lease", "send.failed", "", nil); err != nil {
				t.Fatal(err)
			}
			attempts := statusWebhookMaxAttempts - 1
			if tc.name == "reclaimed" {
				attempts--
			}
			if _, err := a.db.Exec("UPDATE status_webhook_outbox SET attempt_count=?,last_error='previous' WHERE event_key='lease'", attempts); err != nil {
				t.Fatal(err)
			}
			// SQLite RETURNING 给出 AFTER 触发器执行前的值，模拟领取后、发请求前状态变化。
			if _, err := a.db.Exec(`CREATE TRIGGER change_webhook_claim AFTER UPDATE OF lease_token ON status_webhook_outbox
    WHEN OLD.lease_token='' AND NEW.lease_token<>'' BEGIN ` + tc.change + `; END`); err != nil {
				t.Fatal(err)
			}
			if err := a.processDueStatusWebhooks(t.Context()); err != nil {
				t.Fatal(err)
			}
			if posts.Load() != 0 {
				t.Fatalf("lost lease still produced %d POSTs", posts.Load())
			}
			var tries int
			var owner, token, reason, due string
			var until, delivered sql.NullString
			err := a.db.QueryRow("SELECT attempt_count,lease_owner,lease_token,lease_until,delivered_at,last_error,next_attempt_at FROM status_webhook_outbox WHERE event_key='lease'").Scan(&tries, &owner, &token, &until, &delivered, &reason, &due)
			if tc.name == "deleted" {
				if err != sql.ErrNoRows {
					t.Fatalf("deleted event: %v", err)
				}
				return
			}
			if err != nil || delivered.Valid || reason != "previous" {
				t.Fatalf("delivered=%v reason=%q err=%v", delivered, reason, err)
			}
			if tc.name == "reclaimed" {
				if tries != statusWebhookMaxAttempts || owner != "other" || token != "next" || !until.Valid || due != queueTimestamp(now) {
					t.Fatalf("replacement modified: tries=%d owner=%q token=%q until=%v due=%s", tries, owner, token, until, due)
				}
				return
			}
			if tries != attempts || owner != "" || token != "" || until.Valid || due != queueTimestamp(now.Add(sendRetryDelay(1))) {
				t.Fatalf("claim not released: tries=%d owner=%q token=%q until=%v due=%s", tries, owner, token, until, due)
			}
			if _, err := a.db.Exec("DROP TRIGGER change_webhook_claim"); err != nil {
				t.Fatal(err)
			}
			now = parseTime(due)
			if err := a.processDueStatusWebhooks(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := a.db.QueryRow("SELECT attempt_count FROM status_webhook_outbox WHERE event_key='lease' AND delivered_at IS NOT NULL").Scan(&tries); err != nil || tries != statusWebhookMaxAttempts || posts.Load() != 1 {
				t.Fatalf("tries=%d posts=%d err=%v", tries, posts.Load(), err)
			}
		})
	}
}

func TestStatusWebhookAcceptedReceiptRecovery(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	a.updateConfig(func(c *Config) {
		c.StatusWebhookAllowPrivateHosts = true
		c.StatusWebhookURL = receiver.URL
		c.StatusWebhookSecret = "test-only"
	})
	for _, key := range []string{"transient", "persistent", "reclaimed"} {
		if err := a.enqueueStatusWebhook(t.Context(), a.db, key, "send.failed", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	// FAIL 保留触发器中已执行的写入，模拟首次保存回执失败及另一 worker 在重试前接管。
	for _, stmt := range []string{
		"CREATE TABLE webhook_writes (event_key TEXT)",
		`CREATE TRIGGER block_webhook_receipt BEFORE UPDATE OF delivered_at ON status_webhook_outbox
   WHEN NEW.event_key='persistent' OR NOT EXISTS (SELECT 1 FROM webhook_writes WHERE event_key=NEW.event_key)
   BEGIN
    INSERT INTO webhook_writes VALUES(NEW.event_key);
    UPDATE status_webhook_outbox SET lease_token='next',lease_owner='other',lease_until='2099-01-01T00:00:00.000000000Z' WHERE id=OLD.id AND OLD.event_key='reclaimed';
    SELECT RAISE(FAIL,'injected receipt failure');
   END`,
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := a.processDueStatusWebhooks(t.Context()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(2 * outboxLeaseDuration)
	}
	if posts := calls.Load(); posts != 3 {
		t.Errorf("POSTs=%d, want 3", posts)
	}
	for _, key := range []string{"transient", "persistent", "reclaimed"} {
		var delivered, leased bool
		var reason string
		var attempts int
		if err := a.db.QueryRow(`SELECT delivered_at IS NOT NULL,attempt_count,last_error,lease_until IS NOT NULL FROM status_webhook_outbox WHERE event_key=?`, key).Scan(&delivered, &attempts, &reason, &leased); err != nil {
			t.Fatal(err)
		}
		switch key {
		case "transient":
			if !delivered || attempts != 1 || leased || reason != "" {
				t.Errorf("transient: delivered=%v attempts=%d leased=%v reason=%q", delivered, attempts, leased, reason)
			}
		case "persistent":
			if delivered || attempts != statusWebhookMaxAttempts || leased || !strings.Contains(reason, "accepted") || strings.Contains(reason, "injected") {
				t.Errorf("persistent: delivered=%v attempts=%d leased=%v reason=%q", delivered, attempts, leased, reason)
			}
		case "reclaimed":
			if delivered || attempts != 1 || !leased || reason != "" {
				t.Errorf("replacement claim overwritten: delivered=%v attempts=%d leased=%v reason=%q", delivered, attempts, leased, reason)
			}
		}
	}
}

func TestStatusWebhookRetriesTooEarlyButStopsOnBadRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		retry  bool
	}{
		{"too early", http.StatusTooEarly, true},
		{"bad request", http.StatusBadRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			start := a.now().UTC()
			a.setNow(func() time.Time { return start })
			type request struct{ id, body string }
			posts := make(chan request, 4)
			var calls atomic.Int32
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost {
					t.Errorf("method=%q, read error=%v", r.Method, err)
				}
				select {
				case posts <- request{r.Header.Get("X-BlueMail-Webhook-Id"), string(body)}:
				default:
					t.Error("unexpected extra POST")
				}
				if calls.Add(1) == 1 {
					w.WriteHeader(tc.status)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer receiver.Close()
			a.updateConfig(func(cfg *Config) {
				cfg.StatusWebhookURL = receiver.URL
				cfg.StatusWebhookSecret = "status-retry-test"
				cfg.StatusWebhookAllowPrivateHosts = true
			})
			if err := a.enqueueStatusWebhook(t.Context(), a.db, "status-retry", "send.failed", "", nil); err != nil {
				t.Fatal(err)
			}
			poll := func(now time.Time, wantCalls int32) {
				t.Helper()
				a.setNow(func() time.Time { return now })
				if err := a.processDueStatusWebhooks(t.Context()); err != nil {
					t.Fatal(err)
				}
				if got := calls.Load(); got != wantCalls {
					t.Fatalf("at %s: POSTs=%d, want %d", now, got, wantCalls)
				}
			}
			check := func(wantAttempts int, wantDue time.Time, wantDelivered bool) {
				t.Helper()
				var attempts int
				var next, token, reason string
				var lease, delivered sql.NullString
				err := a.db.QueryRow("SELECT attempt_count,next_attempt_at,lease_token,lease_until,delivered_at,last_error FROM status_webhook_outbox WHERE event_key='status-retry'").Scan(&attempts, &next, &token, &lease, &delivered, &reason)
				if err != nil || attempts != wantAttempts || next != queueTimestamp(wantDue) || token != "" || lease.Valid || delivered.Valid != wantDelivered || (reason == "") != wantDelivered {
					t.Fatalf("attempts=%d next=%s token=%q lease=%v delivered=%v reason=%q err=%v", attempts, next, token, lease, delivered, reason, err)
				}
			}
			poll(start, 1)
			if !tc.retry {
				check(statusWebhookMaxAttempts, start, false)
				poll(start.Add(time.Hour), 1)
				return
			}
			due := start.Add(sendRetryDelay(1))
			check(1, due, false)
			poll(due.Add(-time.Nanosecond), 1)
			poll(due, 2)
			check(2, due, true)
			first, second := <-posts, <-posts
			if first.id == "" || first.body == "" || first != second {
				t.Error("retry changed the event ID or body")
			}
		})
	}
}
