package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type statusWebhookBatchTransport func(*http.Request) (*http.Response, error)

func (f statusWebhookBatchTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func statusWebhookWorkerBatchFixture(t *testing.T, count int, respond func(*http.Request) int) (*App, time.Time, *atomic.Int32) {
	t.Helper()
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	a.updateConfig(func(cfg *Config) {
		cfg.StatusWebhookURL = "http://127.0.0.1:1/status"
		cfg.StatusWebhookSecret = "worker-batch-test"
		cfg.StatusWebhookAllowPrivateHosts = true
	})
	var calls atomic.Int32
	a.statusWebhookClient = &http.Client{Transport: statusWebhookBatchTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var payload statusWebhookEnvelope
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		if r.Method != http.MethodPost || payload.ID == "" || payload.ID != r.Header.Get("X-BlueMail-Webhook-Id") || payload.Type != "send.failed" {
			t.Error("request method, event ID or type changed")
		}
		calls.Add(1)
		status := http.StatusNoContent
		if respond != nil {
			status = respond(r)
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
	})}
	tx, err := a.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := range count {
		if err := a.enqueueStatusWebhook(t.Context(), tx, fmt.Sprintf("worker-batch-%03d", i), "send.failed", "", map[string]int{"index": i}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return a, now, &calls
}

func statusWebhookWorkerDeliveredCount(t *testing.T, a *App) int {
	t.Helper()
	var delivered int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM status_webhook_outbox WHERE delivered_at IS NOT NULL").Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	return delivered
}

func TestStatusWebhookWorkerDrainsDueBatches(t *testing.T) {
	const total = 65
	var seen sync.Map
	a, now, calls := statusWebhookWorkerBatchFixture(t, total+2, func(r *http.Request) int {
		if _, loaded := seen.LoadOrStore(r.Header.Get("X-BlueMail-Webhook-Id"), true); loaded {
			t.Error("event was delivered more than once")
		}
		return http.StatusNoContent
	})
	if _, err := a.db.Exec(`UPDATE status_webhook_outbox SET attempt_count=1,lease_owner='previous',lease_token='expired',lease_until=?
	 WHERE event_key<'worker-batch-010'`, queueTimestamp(now.Add(-time.Second))); err != nil {
		t.Fatal(err)
	}
	future := queueTimestamp(now.Add(time.Hour))
	if _, err := a.db.Exec("UPDATE status_webhook_outbox SET next_attempt_at=? WHERE event_key='worker-batch-065'", future); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE status_webhook_outbox SET attempt_count=1,lease_owner='other',lease_token='active',lease_until=? WHERE event_key='worker-batch-066'", future); err != nil {
		t.Fatal(err)
	}
	var firstWakeDelivered int
	started := time.Now()
	defer func() {
		t.Logf("first wake delivered %d/%d events; real test duration %s", firstWakeDelivered, total, time.Since(started))
	}()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.statusWebhookWorker(ctx)
		}()
		defer func() { cancel(); <-done }()
		synctest.Wait()
		firstWakeDelivered = statusWebhookWorkerDeliveredCount(t, a)
		if firstWakeDelivered != total {
			t.Fatalf("delivered=%d, want %d before the next poll", firstWakeDelivered, total)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
	})
	var completed, attempts int
	if err := a.db.QueryRow(`SELECT COUNT(*),SUM(attempt_count) FROM status_webhook_outbox
	 WHERE delivered_at IS NOT NULL AND lease_owner='' AND lease_token='' AND lease_until IS NULL AND last_error=''`).Scan(&completed, &attempts); err != nil {
		t.Fatal(err)
	}
	if completed != total || attempts != total+10 || calls.Load() != total {
		t.Fatalf("completed/attempts/POSTs=%d/%d/%d, want %d/%d/%d", completed, attempts, calls.Load(), total, total+10, total)
	}
	var untouched int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM status_webhook_outbox WHERE delivered_at IS NULL AND
	 ((event_key='worker-batch-065' AND attempt_count=0 AND next_attempt_at=? AND lease_token='') OR
	  (event_key='worker-batch-066' AND attempt_count=1 AND lease_owner='other' AND lease_token='active' AND lease_until=?))`, future, future).Scan(&untouched); err != nil || untouched != 2 {
		t.Fatalf("untouched future and active events=%d, want 2, err=%v", untouched, err)
	}
}

func TestStatusWebhookWorkerBatchStopsWithoutProgress(t *testing.T) {
	a, _, requests := statusWebhookWorkerBatchFixture(t, 20, nil)
	if _, err := a.db.Exec(`CREATE TRIGGER block_webhook_batch_claim BEFORE UPDATE OF lease_token ON status_webhook_outbox
	 WHEN NEW.lease_token<>'' BEGIN SELECT RAISE(ABORT,'claim unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	calls := countDeliverySQL(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := a.processDueStatusWebhooks(ctx); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 21 {
		t.Fatalf("SQL calls=%d, want one poll and 20 claims", got)
	}
	var unchanged int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM status_webhook_outbox WHERE attempt_count=0 AND delivered_at IS NULL AND lease_token=''").Scan(&unchanged); err != nil || unchanged != 20 || requests.Load() != 0 {
		t.Fatalf("unchanged=%d POSTs=%d err=%v", unchanged, requests.Load(), err)
	}
}

func TestStatusWebhookWorkerBatchContinuesAfterBackoff(t *testing.T) {
	a, now, calls := statusWebhookWorkerBatchFixture(t, 21, func(*http.Request) int { return http.StatusInternalServerError })
	synctest.Test(t, func(t *testing.T) {
		if err := a.processDueStatusWebhooks(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	var deferred int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM status_webhook_outbox WHERE attempt_count=1 AND delivered_at IS NULL
	 AND next_attempt_at>? AND lease_owner='' AND lease_token='' AND lease_until IS NULL AND last_error<>''`, queueTimestamp(now)).Scan(&deferred); err != nil || deferred != 21 || calls.Load() != 21 {
		t.Fatalf("deferred=%d POSTs=%d, want 21 each, err=%v", deferred, calls.Load(), err)
	}
}

func TestStatusWebhookWorkerBatchBudget(t *testing.T) {
	a, _, calls := statusWebhookWorkerBatchFixture(t, 21, func(*http.Request) int {
		time.Sleep(600 * time.Millisecond)
		return http.StatusNoContent
	})
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		if err := a.processDueStatusWebhooks(t.Context()); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed != 12*time.Second {
			t.Fatalf("batch elapsed=%s, want to finish all 20 requests after budget expires", elapsed)
		}
		if delivered := statusWebhookWorkerDeliveredCount(t, a); delivered != 20 || calls.Load() != 20 {
			t.Fatalf("delivered/POSTs=%d/%d after budget, want 20/20", delivered, calls.Load())
		}
		if err := a.processDueStatusWebhooks(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	if delivered := statusWebhookWorkerDeliveredCount(t, a); delivered != 21 || calls.Load() != 21 {
		t.Fatalf("delivered/POSTs=%d/%d after next scan, want 21/21", delivered, calls.Load())
	}
}

func TestStatusWebhookWorkerBatchCanceled(t *testing.T) {
	a, _, requests := statusWebhookWorkerBatchFixture(t, 1, nil)
	calls := countDeliverySQL(t, a)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.processDueStatusWebhooks(ctx); err != context.Canceled {
		t.Fatalf("error=%v, want context.Canceled", err)
	}
	if calls.Load() != 0 || requests.Load() != 0 {
		t.Fatalf("canceled scan executed SQL=%d POSTs=%d", calls.Load(), requests.Load())
	}
}
