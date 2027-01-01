package app

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func sendQueueWorkerBatchFixture(t *testing.T, count int) (*App, *queueFakeSMTP, []string, time.Time) {
	t.Helper()
	smtp := startQueueFakeSMTP(t)
	a, first := queueFixture(t, smtp)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	var input sendQueueInput
	if err := a.db.QueryRow("SELECT user_id,mailbox_id,mail_from,header_from FROM send_queue WHERE id=?", first).
		Scan(&input.UserID, &input.MailboxID, &input.MailFrom, &input.HeaderFrom); err != nil {
		t.Fatal(err)
	}
	input.Source = sendSourceWebmail
	input.Recipients = []string{"ok@example.test"}
	input.Now = now
	ids := []string{first}
	for i := 1; i < count; i++ {
		input.MessageID = fmt.Sprintf("<send-worker-%03d@example.test>", i)
		input.MIMEBytes = fmt.Appendf(nil, "Subject: worker %03d\r\n\r\nqueued body\r\n", i)
		id, err := a.enqueueSend(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return a, smtp, ids, now
}

func sendQueueWorkerDeliveredCount(t *testing.T, a *App) int {
	t.Helper()
	var delivered int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue WHERE status='delivered'").Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	return delivered
}

func TestSendQueueWorkerDrainsDueBatches(t *testing.T) {
	const total = 65
	a, smtp, ids, now := sendQueueWorkerBatchFixture(t, total+2)
	future := queueTimestamp(now.Add(time.Hour))
	if _, err := a.db.Exec("UPDATE send_queue SET next_attempt_at=? WHERE id=?", future, ids[total]); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE send_queue SET status='sending',attempt_count=1,lease_token='active',lease_until=? WHERE id=?", future, ids[total+1]); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	var firstWakeDelivered int
	defer func() {
		t.Logf("first wake delivered %d/%d messages; real test duration %s", firstWakeDelivered, total, time.Since(started))
	}()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.sendQueueWorker(ctx)
		}()
		defer func() { cancel(); <-done }()
		synctest.Wait()
		firstWakeDelivered = sendQueueWorkerDeliveredCount(t, a)
		if firstWakeDelivered != total {
			t.Fatalf("delivered=%d, want %d before the next poll", firstWakeDelivered, total)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
	})
	var completed, audits int
	if err := a.db.QueryRow(`SELECT
	 (SELECT COUNT(*) FROM send_queue WHERE status='delivered' AND attempt_count=1
	  AND delivered_at IS NOT NULL AND mime_base64='' AND lease_token='' AND lease_until IS NULL),
	 (SELECT COUNT(*) FROM send_audit_events WHERE event='delivered')`).Scan(&completed, &audits); err != nil {
		t.Fatal(err)
	}
	if attempts, accepted := smtp.snapshot(); completed != total || audits != total || accepted != total || len(attempts) != total {
		t.Fatalf("completed/audits/accepted/attempts=%d/%d/%d/%d, want %d each", completed, audits, accepted, len(attempts), total)
	}
	var untouched int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_queue WHERE mime_base64<>'' AND
	 ((id=? AND status='queued' AND attempt_count=0 AND next_attempt_at=?) OR
	  (id=? AND status='sending' AND attempt_count=1 AND lease_token='active' AND lease_until=?))`,
		ids[total], future, ids[total+1], future).Scan(&untouched); err != nil || untouched != 2 {
		t.Fatalf("untouched future and active messages=%d, want 2, err=%v", untouched, err)
	}
}

func TestSendQueueWorkerBatchStopsWithoutProgress(t *testing.T) {
	const total = 20
	a, smtp, _, _ := sendQueueWorkerBatchFixture(t, total)
	if _, err := a.db.Exec(`CREATE TRIGGER block_send_worker_claim BEFORE UPDATE OF lease_token ON send_queue
	 WHEN NEW.status='sending' BEGIN SELECT RAISE(ABORT,'claim unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	calls := countDeliverySQL(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("unchanged batch did not yield before context ended: %v", err)
	}
	if got := calls.Load(); got != total+2 {
		t.Fatalf("SQL calls=%d, want one recovery query, one poll and %d claims", got, total)
	}
	var unchanged int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue WHERE status='queued' AND attempt_count=0 AND lease_token='' AND mime_base64<>''").Scan(&unchanged); err != nil || unchanged != total {
		t.Fatalf("unchanged messages=%d, want %d, err=%v", unchanged, total, err)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != 0 || accepted != 0 {
		t.Fatalf("SMTP attempts/accepted=%d/%d, want 0/0", len(attempts), accepted)
	}
}

func TestSendQueueWorkerBatchContinuesAfterBackoff(t *testing.T) {
	const total = 21
	a, smtp, _, now := sendQueueWorkerBatchFixture(t, total)
	smtp.setFinal(451)
	synctest.Test(t, func(t *testing.T) {
		if err := a.processDueSendQueue(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	var deferred int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_queue WHERE status='failed' AND attempt_count=1
	 AND next_attempt_at>? AND delivered_at IS NULL AND lease_token='' AND lease_until IS NULL
	 AND mime_base64<>'' AND last_error<>''`, queueTimestamp(now)).Scan(&deferred); err != nil || deferred != total {
		t.Fatalf("deferred messages=%d, want %d, err=%v", deferred, total, err)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != total || accepted != 0 {
		t.Fatalf("SMTP attempts/accepted=%d/%d, want %d/0", len(attempts), accepted, total)
	}
}

func TestSendQueueWorkerBatchDoesNotRevisitReleasedClaims(t *testing.T) {
	const total = 20
	a, smtp, _, _ := sendQueueWorkerBatchFixture(t, total)
	if _, err := a.db.Exec(`CREATE TRIGGER block_send_worker_data_phase BEFORE UPDATE OF lease_token ON send_queue
	 WHEN INSTR(NEW.lease_token,'smtp_data_')=1 BEGIN SELECT RAISE(ABORT,'phase unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("released batch did not yield before context ended: %v", err)
	}
	// Wait for the server to observe connections closed before DATA.
	if err := smtp.listener.Close(); err != nil {
		t.Fatal(err)
	}
	smtp.wg.Wait()
	var unchanged int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_queue WHERE status='queued' AND attempt_count=0
	 AND lease_token='' AND lease_until IS NULL AND mime_base64<>''`).Scan(&unchanged); err != nil || unchanged != total {
		t.Fatalf("released messages=%d, want %d, err=%v", unchanged, total, err)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != total || accepted != 0 {
		t.Fatalf("SMTP attempts/accepted=%d/%d, want %d/0", len(attempts), accepted, total)
	}
}

func TestSendQueueWorkerBatchBudget(t *testing.T) {
	a, smtp, _, now := sendQueueWorkerBatchFixture(t, 21)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		connection, err := a.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer connection.Close()
		started := make(chan struct{})
		signalStarted := sync.OnceFunc(func() { close(started) })
		a.setNow(func() time.Time {
			signalStarted()
			return now
		})
		done := make(chan error, 1)
		go func() { done <- a.processDueSendQueue(ctx) }()
		<-started
		synctest.Wait()
		// The budget includes waiting for the database, without cutting a batch short.
		time.Sleep(10 * time.Second)
		if err := connection.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
	a.setNow(func() time.Time { return now })
	if delivered := sendQueueWorkerDeliveredCount(t, a); delivered != 20 {
		t.Fatalf("delivered after budget=%d, want 20", delivered)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != 21 || accepted != 21 {
		t.Fatalf("SMTP attempts/accepted=%d/%d after next scan, want 21/21", len(attempts), accepted)
	}
}

func TestSendQueueWorkerBatchCanceled(t *testing.T) {
	t.Run("before_scan", func(t *testing.T) {
		a, smtp, _, _ := sendQueueWorkerBatchFixture(t, 1)
		calls := countDeliverySQL(t, a)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := a.processDueSendQueue(ctx); err != context.Canceled {
			t.Fatalf("error=%v, want context.Canceled", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("canceled scan executed %d SQL calls", calls.Load())
		}
		if attempts, accepted := smtp.snapshot(); len(attempts) != 0 || accepted != 0 {
			t.Fatalf("SMTP attempts/accepted=%d/%d, want 0/0", len(attempts), accepted)
		}
	})
	t.Run("during_batch", func(t *testing.T) {
		a, smtp, _, _ := sendQueueWorkerBatchFixture(t, 25)
		started := make(chan struct{}, 25)
		reply := make(chan struct{})
		release := sync.OnceFunc(func() { close(reply) })
		defer release()
		smtp.mu.Lock()
		smtp.beforeReply = func() { started <- struct{}{}; <-reply }
		smtp.mu.Unlock()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- a.processDueSendQueue(ctx) }()
		for range sendQueueConcurrency {
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("concurrent SMTP attempts did not reach DATA")
			}
		}
		select {
		case <-started:
			t.Fatal("SMTP concurrency exceeded four attempts")
		default:
		}
		cancel()
		select {
		case err := <-done:
			t.Fatalf("scan exited before final SMTP replies: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		release()
		select {
		case err := <-done:
			if err != context.Canceled {
				t.Fatalf("error=%v, want context.Canceled", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("scan did not finish after final SMTP replies")
		}
		if attempts, accepted := smtp.snapshot(); len(attempts) != 4 || accepted != 4 {
			t.Fatalf("SMTP attempts/accepted=%d/%d, want 4/4", len(attempts), accepted)
		}
		if delivered := sendQueueWorkerDeliveredCount(t, a); delivered != 4 {
			t.Fatalf("delivered at shutdown=%d, want 4", delivered)
		}
	})
}
