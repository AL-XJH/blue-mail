package app

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func localDeliveryWorkerBatchFixture(t *testing.T, count int) (*App, []localDeliveryJob, time.Time) {
	t.Helper()
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	var jobs []localDeliveryJob
	for i := range count {
		source := fmt.Sprintf("mail_local_worker_%03d", i)
		message := storedMessage{
			From: mailbox.Address, To: []string{mailbox.Address},
			MessageID: "<" + source + "@example.test>", Subject: source, BodyText: "queued body",
			SentAt: now, ReceivedAt: now,
		}
		prepared, err := prepareLocalJobs(source, localDeliveryPlan{Targets: map[string]bool{mailbox.ID: true}}, message, nil)
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, prepared...)
	}
	if _, err := a.enqueueDelivery(t.Context(), nil, jobs); err != nil {
		t.Fatal(err)
	}
	return a, jobs, now
}

func localDeliveryWorkerDeliveredCount(t *testing.T, a *App) int {
	t.Helper()
	var delivered int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM local_delivery_jobs WHERE status='delivered'").Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	return delivered
}

func TestLocalDeliveryWorkerDrainsDueBatches(t *testing.T) {
	const total = 125
	a, jobs, now := localDeliveryWorkerBatchFixture(t, total+2)
	for _, job := range jobs[:20] {
		if _, err := a.db.Exec("UPDATE local_delivery_jobs SET status='sending',attempts=1,lease_token='expired',lease_until=? WHERE id=?", localDeliveryTimestamp(now.Add(-time.Second)), job.id); err != nil {
			t.Fatal(err)
		}
	}
	future := localDeliveryTimestamp(now.Add(time.Hour))
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET next_attempt_at=? WHERE id=?", future, jobs[total].id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET status='sending',attempts=1,lease_token='active',lease_until=? WHERE id=?", future, jobs[total+1].id); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	var firstWakeDelivered int
	defer func() {
		t.Logf("first wake delivered %d/%d jobs; real test duration %s", firstWakeDelivered, total, time.Since(started))
	}()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.localDeliveryWorker(ctx)
		}()
		defer func() { cancel(); <-done }()
		synctest.Wait()
		time.Sleep(localDeliveryScanInterval)
		synctest.Wait()
		firstWakeDelivered = localDeliveryWorkerDeliveredCount(t, a)
		if firstWakeDelivered != total {
			t.Fatalf("delivered=%d, want %d before waiting for another scan", firstWakeDelivered, total)
		}
		time.Sleep(localDeliveryScanInterval)
		synctest.Wait()
	})
	var messages, receipts, completed int
	if err := a.db.QueryRow(`SELECT
	 (SELECT COUNT(*) FROM messages WHERE message_id LIKE '<mail_local_worker_%'),
	 (SELECT COUNT(*) FROM delivery_events WHERE provider='local' AND sent_message_id LIKE 'mail_local_worker_%'),
	 (SELECT COUNT(*) FROM local_delivery_jobs WHERE status='delivered' AND payload='' AND lease_token='' AND lease_until='')`).Scan(&messages, &receipts, &completed); err != nil {
		t.Fatal(err)
	}
	if messages != total || receipts != total || completed != total {
		t.Fatalf("messages/receipts/completed=%d/%d/%d, want %d each", messages, receipts, completed, total)
	}
	var untouched int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM local_delivery_jobs WHERE payload<>'' AND
	 ((id=? AND status='queued' AND attempts=0 AND next_attempt_at=?) OR
	  (id=? AND status='sending' AND attempts=1 AND lease_token='active' AND lease_until=?))`, jobs[total].id, future, jobs[total+1].id, future).Scan(&untouched); err != nil || untouched != 2 {
		t.Fatalf("untouched future and active jobs=%d, want 2, err=%v", untouched, err)
	}
}

func TestLocalDeliveryWorkerBatchStopsWithoutProgress(t *testing.T) {
	const total = 50
	a, _, _ := localDeliveryWorkerBatchFixture(t, total)
	if _, err := a.db.Exec(`CREATE TRIGGER block_local_worker_claim BEFORE UPDATE OF lease_token ON local_delivery_jobs
	 WHEN NEW.status='sending' BEGIN SELECT RAISE(ABORT,'claim unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	calls := countDeliverySQL(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	a.processDueLocalDeliveries(ctx)
	if err := ctx.Err(); err != nil {
		t.Fatalf("unchanged batch did not yield before context ended: %v", err)
	}
	if got := calls.Load(); got != total+1 {
		t.Fatalf("SQL calls=%d, want one poll and %d claim attempts", got, total)
	}
	var unchanged int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM local_delivery_jobs WHERE status='queued' AND attempts=0 AND lease_token='' AND payload<>''").Scan(&unchanged); err != nil || unchanged != total {
		t.Fatalf("unchanged jobs=%d, want %d, err=%v", unchanged, total, err)
	}
	if delivered := localDeliveryWorkerDeliveredCount(t, a); delivered != 0 {
		t.Fatalf("delivered=%d, want 0", delivered)
	}
}

func TestLocalDeliveryWorkerBatchContinuesAfterBackoff(t *testing.T) {
	const total = 51
	a, _, now := localDeliveryWorkerBatchFixture(t, total)
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET payload='{'"); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		a.processDueLocalDeliveries(context.Background())
	})
	var deferred int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM local_delivery_jobs WHERE status='queued' AND attempts=1
	 AND next_attempt_at>? AND lease_token='' AND lease_until='' AND last_error=? AND payload='{'`, localDeliveryTimestamp(now), localDeliveryErrorFailed).Scan(&deferred); err != nil || deferred != total {
		t.Fatalf("deferred jobs=%d, want %d without revisiting the first batch, err=%v", deferred, total, err)
	}
}

func TestLocalDeliveryWorkerBatchBudget(t *testing.T) {
	a, _, now := localDeliveryWorkerBatchFixture(t, 51)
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
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.processDueLocalDeliveries(ctx)
		}()
		<-started
		synctest.Wait()
		// Spend the budget waiting for the connection, then finish the first batch.
		time.Sleep(localDeliveryScanInterval)
		if err := connection.Close(); err != nil {
			t.Fatal(err)
		}
		<-done
	})
	if delivered := localDeliveryWorkerDeliveredCount(t, a); delivered != 50 {
		t.Fatalf("delivered after budget=%d, want 50", delivered)
	}
	a.processDueLocalDeliveries(t.Context())
	if delivered := localDeliveryWorkerDeliveredCount(t, a); delivered != 51 {
		t.Fatalf("delivered after next scan=%d, want 51", delivered)
	}
}

func TestLocalDeliveryWorkerBatchCanceled(t *testing.T) {
	a, _, _ := localDeliveryWorkerBatchFixture(t, 1)
	calls := countDeliverySQL(t, a)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a.processDueLocalDeliveries(ctx)
	if got := calls.Load(); got != 0 {
		t.Fatalf("canceled scan made %d SQL calls, want 0", got)
	}
	if delivered := localDeliveryWorkerDeliveredCount(t, a); delivered != 0 {
		t.Fatalf("canceled scan delivered=%d, want 0", delivered)
	}
}
