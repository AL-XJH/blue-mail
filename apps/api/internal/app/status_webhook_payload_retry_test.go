package app

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStatusWebhookPayloadTooLargeRetryAfter(t *testing.T) {
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, retryAfter string
		retry            bool
		delay            time.Duration
	}{
		{"seconds", "120", true, 2 * time.Minute},
		{"date", start.Add(2 * time.Minute).Format(http.TimeFormat), true, 2 * time.Minute},
		{"shorter than backoff", "1", true, 0},
		{"zero seconds", "0", true, 0},
		{"bounded seconds", "18446744073709551615", true, 24 * time.Hour},
		{"bounded date", start.Add(72 * time.Hour).Format(http.TimeFormat), true, 24 * time.Hour},
		{"missing", "", false, 0},
		{"blank", "  ", false, 0},
		{"invalid", "retry later", false, 0},
		{"negative", "-120", false, 0},
		{"fractional", "1.5", false, 0},
		{"overflow", "18446744073709551616", false, 0},
		{"past date", start.Add(-time.Minute).Format(http.TimeFormat), false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.setNow(func() time.Time { return start })
			type request struct{ id, body string }
			posts := make(chan request, 2)
			var calls atomic.Int32
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost {
					t.Errorf("method=%q, body read error=%v", r.Method, err)
				}
				select {
				case posts <- request{r.Header.Get("X-BlueMail-Webhook-Id"), string(body)}:
				default:
					t.Error("unexpected extra POST")
				}
				if calls.Add(1) == 1 {
					w.Header().Set("Retry-After", tc.retryAfter)
					w.WriteHeader(http.StatusRequestEntityTooLarge)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer receiver.Close()
			a.updateConfig(func(cfg *Config) {
				cfg.StatusWebhookURL = receiver.URL
				cfg.StatusWebhookSecret = "payload-retry-test"
				cfg.StatusWebhookAllowPrivateHosts = true
			})
			if err := a.enqueueStatusWebhook(t.Context(), a.db, "payload-retry", "send.failed", "", strings.Repeat("x", 8<<10)); err != nil {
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
				var next, reason, owner, token string
				var lease, delivered sql.NullString
				err := a.db.QueryRow(`SELECT attempt_count,next_attempt_at,last_error,lease_owner,lease_token,lease_until,delivered_at
					FROM status_webhook_outbox WHERE event_key='payload-retry'`).Scan(&attempts, &next, &reason, &owner, &token, &lease, &delivered)
				if err != nil || attempts != wantAttempts || next != queueTimestamp(wantDue) || owner != "" || token != "" || lease.Valid || delivered.Valid != wantDelivered {
					t.Fatalf("attempts=%d next=%s owner=%q token=%q lease=%v delivered=%v err=%v", attempts, next, owner, token, lease, delivered, err)
				}
				if (wantDelivered && reason != "") || (!wantDelivered && !strings.Contains(reason, "413")) {
					t.Fatalf("delivered=%v reason=%q", delivered, reason)
				}
			}
			poll(start, 1)
			if !tc.retry {
				check(statusWebhookMaxAttempts, start, false)
				poll(start.Add(48*time.Hour), 1)
				check(statusWebhookMaxAttempts, start, false)
				return
			}
			due := start.Add(max(sendRetryDelay(1), tc.delay))
			check(1, due, false)
			poll(due.Add(-time.Nanosecond), 1)
			check(1, due, false)
			poll(due, 2)
			check(2, due, true)
			poll(due.Add(24*time.Hour), 2)
			first, second := <-posts, <-posts
			if first.id == "" || len(first.body) < 8<<10 || first != second {
				t.Error("retry changed the event ID or payload")
			}
		})
	}
}

func TestStatusWebhookPayloadTooLargeRetryAttemptLimit(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	start := a.now().UTC()
	a.setNow(func() time.Time { return start })
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	}))
	defer receiver.Close()
	a.updateConfig(func(cfg *Config) {
		cfg.StatusWebhookURL = receiver.URL
		cfg.StatusWebhookSecret = "payload-limit-test"
		cfg.StatusWebhookAllowPrivateHosts = true
	})
	if err := a.enqueueStatusWebhook(t.Context(), a.db, "payload-limit", "send.failed", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE status_webhook_outbox SET attempt_count=? WHERE event_key='payload-limit'", statusWebhookMaxAttempts-1); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueStatusWebhooks(t.Context()); err != nil {
		t.Fatal(err)
	}
	var due, reason string
	var attempts int
	var delivered, lease sql.NullString
	var token string
	if err := a.db.QueryRow(`SELECT attempt_count,next_attempt_at,last_error,delivered_at,lease_until,lease_token
		FROM status_webhook_outbox WHERE event_key='payload-limit'`).Scan(&attempts, &due, &reason, &delivered, &lease, &token); err != nil {
		t.Fatal(err)
	}
	wantDue := start.Add(max(sendRetryDelay(statusWebhookMaxAttempts), 2*time.Minute))
	if attempts != statusWebhookMaxAttempts || due != queueTimestamp(wantDue) || !strings.Contains(reason, "413") || delivered.Valid || lease.Valid || token != "" {
		t.Fatalf("attempts=%d next=%s want=%s reason=%q delivered=%v lease=%v token=%q", attempts, due, wantDue, reason, delivered, lease, token)
	}
	a.setNow(func() time.Time { return wantDue.Add(time.Hour) })
	if err := a.processDueStatusWebhooks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("POSTs=%d after final attempt, want 1", got)
	}
}
