package app

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func snoozeWorkerBatchFixture(t *testing.T, count int) (*App, *User, *Mailbox, string, time.Time) {
	t.Helper()
	a, user, mailbox := snoozeFixture(t)
	inbox := reconcileTestFolder(t, a, mailbox.ID, "Inbox", "")
	now := a.now()
	a.setNow(func() time.Time { return now })
	due := now.Add(time.Hour)
	for range count {
		id := insertPaginationTestMessage(t, a, mailbox, inbox, now, false)
		if _, err := a.snoozeMessage(t.Context(), user.ID, id, due); err != nil {
			t.Fatal(err)
		}
	}
	a.setNow(func() time.Time { return due })
	return a, user, mailbox, inbox, due
}

func TestSnoozeWorkerDrainsDueBatches(t *testing.T) {
	const total = 125
	a, user, mailbox, inbox, due := snoozeWorkerBatchFixture(t, total)
	future := insertPaginationTestMessage(t, a, mailbox, inbox, due, false)
	scheduled, err := a.snoozeMessage(t.Context(), user.ID, future, due.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var initialUnread int
	if err := a.db.QueryRow("SELECT count(*) FROM messages WHERE mailbox_id=? AND folder_id=? AND is_read=0", mailbox.ID, inbox).Scan(&initialUnread); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	// Keep the batching assertion independent of host speed and race overhead.
	// The separate budget test advances this clock while the query is blocked.
	synctest.Test(t, func(t *testing.T) {
		if err := a.processDueSnoozes(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	var notifications int
	if err := a.db.QueryRow("SELECT count(*) FROM user_notifications WHERE user_id=? AND type='mail.snooze_due'", user.ID).Scan(&notifications); err != nil {
		t.Fatal(err)
	}
	t.Logf("one scan restored %d/%d reminders in %s", notifications, total, time.Since(started))
	if notifications != total {
		t.Fatalf("notifications=%d, want %d before waiting for another scan", notifications, total)
	}
	checkSnoozeCount(t, a, 1)
	var restored int
	if err := a.db.QueryRow("SELECT count(*) FROM messages WHERE mailbox_id=? AND folder_id=? AND is_read=0", mailbox.ID, inbox).Scan(&restored); err != nil || restored != initialUnread+total {
		t.Fatalf("restored unread messages=%d, want %d, err=%v", restored-initialUnread, total, err)
	}
	var version, wake string
	if err := a.db.QueryRow("SELECT version,wake_at FROM message_snoozes WHERE message_id=?", future).Scan(&version, &wake); err != nil || version != scheduled.Version || wake != scheduled.Until {
		t.Fatalf("future reminder changed: version=%s wake=%s err=%v", version, wake, err)
	}
	if err := a.processDueSnoozes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow("SELECT count(*) FROM user_notifications WHERE user_id=? AND type='mail.snooze_due'", user.ID).Scan(&notifications); err != nil || notifications != total {
		t.Fatalf("repeated scan notifications=%d, want %d, err=%v", notifications, total, err)
	}
	checkSnoozeCount(t, a, 1)
}

func TestSnoozeWorkerBatchStopsWithoutProgress(t *testing.T) {
	const total = 50
	a, _, _, _, _ := snoozeWorkerBatchFixture(t, total)
	if _, err := a.db.Exec(`CREATE TRIGGER block_snooze_claim BEFORE UPDATE OF lease_until ON message_snoozes
	 BEGIN SELECT RAISE(ABORT,'restore unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	a.log = slog.New(slog.NewTextHandler(&logs, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := a.processDueSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	if attempts := strings.Count(logs.String(), "failed to restore snoozed message"); attempts != total {
		t.Fatalf("restore attempts=%d, want %d without retrying an unchanged batch", attempts, total)
	}
	checkSnoozeCount(t, a, total)
	var notifications int
	if err := a.db.QueryRow("SELECT count(*) FROM user_notifications WHERE type='mail.snooze_due'").Scan(&notifications); err != nil || notifications != 0 {
		t.Fatalf("notifications=%d err=%v", notifications, err)
	}
}

func TestSnoozeWorkerBatchBudget(t *testing.T) {
	a, _, _, _, due := snoozeWorkerBatchFixture(t, 51)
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
			return due
		})
		done := make(chan error, 1)
		go func() { done <- a.processDueSnoozes(ctx) }()
		<-started
		synctest.Wait()
		// A slow first batch must finish, then yield once its scan budget is spent.
		time.Sleep(snoozeScanInterval)
		if err := connection.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
	checkSnoozeCount(t, a, 1)
	if err := a.processDueSnoozes(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 0)
}
