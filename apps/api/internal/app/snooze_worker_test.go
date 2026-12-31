package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"
)

func TestSnoozeWorkerDueAndRetry(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	ctx := context.Background()
	now := a.now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	blocked, _, inbox := insertInboxMessage(t, a, ctx, mb.ID, "<blocked@example.test>", true)
	id, _, _ := insertInboxMessage(t, a, ctx, mb.ID, "<due@example.test>", false)
	until := now.Add(time.Hour)
	if _, err := a.snoozeMessage(ctx, user.ID, blocked, until); err != nil {
		t.Fatal(err)
	}
	if _, err := a.snoozeMessage(ctx, user.ID, id, until.Add(time.Nanosecond)); err != nil {
		t.Fatal(err)
	}
	block := blockRuleMoveTarget(t, a, mb.ID, "Inbox", blocked)
	events, stop := a.subscribeSyncEvents(user.ID)
	defer stop()
	unrelated, stopOther := a.subscribeSyncEvents("other")
	defer stopOther()
	run := func(want int) {
		t.Helper()
		if err := a.processDueSnoozes(ctx); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM user_notifications WHERE user_id=? AND type='mail.snooze_due' AND read_at IS NULL`, user.ID).Scan(&n); err != nil || n != want {
			t.Fatalf("notifications=%d want=%d err=%v", n, want, err)
		}
		checkSnoozeCount(t, a, 2-want)
	}
	now = until
	run(0)
	if len(events) != 0 {
		t.Fatal("notified for a failed move")
	}
	now = until.Add(time.Nanosecond)
	run(1)
	if len(events) != 1 || len(unrelated) != 0 {
		t.Fatalf("SSE owner=%d other=%d", len(events), len(unrelated))
	}
	var raw string
	var data map[string]string
	if err := a.db.QueryRow("SELECT data_json FROM user_notifications WHERE type='mail.snooze_due'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &data); err != nil || data["messageId"] != id || data["mailboxId"] != mb.ID {
		t.Fatalf("notification data=%q err=%v", raw, err)
	}
	if state, err := a.maildirMessageState(ctx, id); err != nil || state.FolderID != inbox || state.IsRead {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	// A failed manual attempt during automatic backoff must keep the retry deadline.
	if _, err := a.restoreSnooze(ctx, user.ID, blocked, time.Time{}); err == nil || errors.Is(err, errSnoozeBusy) {
		t.Fatalf("manual restore should reach the blocked move: %v", err)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	now = until.Add(time.Minute - time.Nanosecond)
	run(1)
	now = until.Add(time.Minute)
	run(2)
	run(2)
	if state, err := a.maildirMessageState(ctx, blocked); err != nil || state.FolderID != inbox || !state.IsRead {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

func TestSnoozeWorkerContinuesPastBusyMessage(t *testing.T) {
	a, owner, mailboxes := seedSyncMailboxes(t, 2)
	ctx := t.Context()
	if err := a.migrateSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	blocked, _, firstInbox := insertInboxMessage(t, a, ctx, mailboxes[0], "<busy@example.test>", true)
	ready, _, secondInbox := insertInboxMessage(t, a, ctx, mailboxes[1], "<ready@example.test>", false)
	due := a.now().Add(time.Hour)
	s, err := a.snoozeMessage(ctx, owner, blocked, due)
	if err != nil {
		t.Fatal(err)
	}
	now := due.Add(time.Second)
	if _, err := a.snoozeMessage(ctx, owner, ready, now); err != nil {
		t.Fatal(err)
	}
	a.setNow(func() time.Time { return now })
	events, stop := a.subscribeSyncEvents(owner)
	defer stop()
	unlock := sync.OnceFunc(a.lockMaildirMessage(blocked))
	defer unlock()
	done := make(chan error, 1)
	go func() { done <- a.processDueSnoozes(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		unlock()
		<-done
		t.Fatal("busy message blocked the other mailbox for 2s")
	}
	if messageFolderID(t, a, ready) != secondInbox || messageFolderID(t, a, blocked) != s.FolderID || len(events) != 1 {
		t.Fatal("only the free mailbox should restore and publish before unlock")
	}
	var wake, next, lease string
	err = a.db.QueryRow("SELECT wake_at,next_attempt_at,lease_until FROM message_snoozes WHERE message_id=? AND version=?", blocked, s.Version).Scan(&wake, &next, &lease)
	if err != nil || wake != s.Until || next <= queueTimestamp(now) || next > queueTimestamp(now.Add(5*time.Second)) || lease != "" {
		t.Fatalf("wake=%s next=%s lease=%s err=%v", wake, next, lease, err)
	}
	unlock()
	if err := a.processDueSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 1)
	now = now.Add(5 * time.Second)
	for range 2 {
		if err := a.processDueSnoozes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	checkSnoozeCount(t, a, 0)
	var n int
	if err := a.db.QueryRow("SELECT count(*) FROM user_notifications WHERE type='mail.snooze_due'").Scan(&n); err != nil || n != 2 || messageFolderID(t, a, blocked) != firstInbox {
		t.Fatalf("expected both reminders exactly once, notifications=%d err=%v", n, err)
	}
}

func TestSnoozeWorkerRechecksOwnershipAndLease(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	ctx := context.Background()
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	due := a.now().Add(time.Hour)
	s, err := a.snoozeMessage(ctx, user.ID, id, due)
	if err != nil {
		t.Fatal(err)
	}
	a.setNow(func() time.Time { return due })
	unlock := sync.OnceFunc(a.lockMaildirMessage(id))
	defer unlock()
	done := make(chan error, 1)
	go func() { done <- a.processDueSnoozes(ctx) }()
	waitForMaildirLockWaiters(t, a, id, 1)
	if _, err := a.snoozeMessage(ctx, user.ID, id, due.Add(time.Hour)); !errors.Is(err, errSnoozeBusy) {
		t.Fatalf("overrode an in-flight restore: %v", err)
	}
	if _, err := a.restoreSnooze(ctx, user.ID, id, time.Time{}); !errors.Is(err, errSnoozeBusy) {
		t.Fatalf("duplicate claim: %v", err)
	}
	if _, err := a.db.Exec("UPDATE mailboxes SET status='disabled' WHERE id=?", mb.ID); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 1)
	if state, err := a.maildirMessageState(ctx, id); err != nil || state.FolderID != s.FolderID {
		t.Fatalf("moved after disable: %+v err=%v", state, err)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM user_notifications WHERE type='mail.snooze_due'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("notifications=%d err=%v", n, err)
	}
}

func TestSnoozeWorkerRestart(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	due := a.now().Add(time.Hour)
	if _, err := a.snoozeMessage(context.Background(), user.ID, id, due); err != nil {
		t.Fatal(err)
	}
	cfg := *a.config()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := newTestAppWithConfig(t, cfg)
	reopened.setNow(func() time.Time { return due })
	events, cancel := reopened.subscribeSyncEvents(user.ID)
	defer cancel()
	reopened.Router()
	first, ok := snoozeWorkers.Load(reopened)
	reopened.Router()
	if !ok || reopened.startSnoozes() != first {
		t.Fatal("duplicate worker")
	}
	select {
	case <-events:
	case <-time.After(5 * time.Second):
		t.Fatal("startup scan did not deliver reminder")
	}
	checkSnoozeCount(t, reopened, 0)
	if state, err := reopened.maildirMessageState(context.Background(), id); err != nil || state.FolderID != inbox {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := snoozeWorkers.Load(reopened); ok {
		t.Fatal("worker outlived app")
	}
}

func TestSnoozeWorkerRechecksClaimAtMove(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"moved away and back", "UPDATE messages SET imap_uid=imap_uid+100 WHERE id=?"},
		{"schedule replaced under same lease", "UPDATE message_snoozes SET version='replacement' WHERE message_id=?"},
		{"lease replaced", "UPDATE message_snoozes SET lease_until='' WHERE message_id=?"},
		{"user disabled", "UPDATE users SET disabled=1 WHERE id=(SELECT user_id FROM message_snoozes WHERE message_id=?)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, user, mb := snoozeFixture(t)
			ctx := t.Context()
			inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
			id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
			due := a.now().Add(time.Hour)
			s, err := a.snoozeMessage(ctx, user.ID, id, due)
			if err != nil {
				t.Fatal(err)
			}
			a.setNow(func() time.Time { return due })
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			done := make(chan error, 1)
			go func() { done <- a.processDueSnoozes(ctx) }()
			waitForMaildirLockWaiters(t, a, id, 1)
			if _, err := a.db.Exec(tc.change, id); err != nil {
				t.Fatal(err)
			}
			unlock()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if state, err := a.maildirMessageState(ctx, id); err != nil || state.FolderID != s.FolderID {
				t.Fatalf("stale restore moved message to %q, err=%v", state.FolderID, err)
			}
			checkSnoozeCount(t, a, 1)
			var n int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM user_notifications WHERE type='mail.snooze_due'").Scan(&n); err != nil || n != 0 {
				t.Fatalf("notifications=%d err=%v", n, err)
			}
		})
	}
}

func TestSnoozeWorkerNotificationFailureRetriesWholeMove(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	ctx := t.Context()
	id, _, inbox := insertInboxMessage(t, a, ctx, mb.ID, "<retry@example.test>", true)
	due := a.now().Add(time.Hour)
	if _, err := a.snoozeMessage(ctx, user.ID, id, due); err != nil {
		t.Fatal(err)
	}
	before, err := a.maildirMessageState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	events, stop := a.subscribeSyncEvents(user.ID)
	defer stop()
	a.setNow(func() time.Time { return due })
	if _, err := a.db.Exec(`CREATE TRIGGER block_reminder BEFORE INSERT ON user_notifications
		WHEN NEW.type='mail.snooze_due' BEGIN SELECT RAISE(ABORT,'notification unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 1)
	if state, err := a.maildirMessageState(ctx, id); err != nil || state != before || len(events) != 0 {
		t.Fatalf("failed delivery changed message or published an event: %+v, %v, events=%d", state, err, len(events))
	}
	if _, err := os.Stat(before.RawPath); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_reminder"); err != nil {
		t.Fatal(err)
	}
	a.setNow(func() time.Time { return due.Add(time.Minute) })
	for range 2 {
		if err := a.processDueSnoozes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	checkSnoozeCount(t, a, 0)
	if state, err := a.maildirMessageState(ctx, id); err != nil || state.FolderID != inbox || !state.IsRead || len(events) != 1 {
		t.Fatalf("retry state=%+v err=%v events=%d", state, err, len(events))
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM user_notifications WHERE type='mail.snooze_due' AND user_id=?", user.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("notifications=%d err=%v", n, err)
	}
}

func TestSnoozePendingMoveCannotAdoptManualMove(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	a.updateConfig(func(c *Config) { c.MaildirRoot = "" })
	ctx := t.Context()
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	before, err := a.maildirMessageState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// A manual move owns the lock. The snooze can reserve its destination
	// but cannot yet move the message or assign the reservation a UID.
	unlock := sync.OnceFunc(a.lockMaildirMessage(id))
	defer unlock()
	due := a.now().Add(time.Hour)
	done := make(chan error, 1)
	go func() {
		_, err := a.snoozeMessage(ctx, user.ID, id, due)
		done <- err
	}()
	waitForMaildirLockWaiters(t, a, id, 1)
	var target string
	if err := a.db.QueryRow("SELECT folder_id FROM message_snoozes WHERE message_id=?", id).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if err := a.commitMaildirPath(ctx, id, before, target, "", true); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := a.db.QueryRow("SELECT count(*)"+activeSnoozes+" AND s.message_id=?", id).Scan(&n); err != nil || n != 0 {
		t.Errorf("uncommitted reminder appeared in list: count=%d err=%v", n, err)
	}
	// Simulate an interrupted cleanup, leaving the reservation for the worker.
	if _, err := a.db.Exec("CREATE TRIGGER block_cleanup BEFORE DELETE ON message_snoozes BEGIN SELECT RAISE(ABORT,'unavailable'); END"); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-done; !errors.Is(err, errMessageSourceChanged) {
		t.Fatalf("stale snooze result: %v", err)
	}
	checkSnoozeCount(t, a, 1)
	if _, err := a.db.Exec("DROP TRIGGER block_cleanup"); err != nil {
		t.Fatal(err)
	}
	a.setNow(func() time.Time { return due })
	if err := a.processDueSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 0)
	if got := messageFolderID(t, a, id); got != target {
		t.Errorf("worker reversed manual move: got %q want %q", got, target)
	}
	if err := a.db.QueryRow("SELECT count(*) FROM user_notifications WHERE type='mail.snooze_due'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("notifications=%d err=%v", n, err)
	}
}

func TestSnoozeReschedulePinsLegacyUID(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	ctx := t.Context()
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	due := a.now().Add(time.Hour)
	s, err := a.snoozeMessage(ctx, user.ID, id, due)
	if err != nil {
		t.Fatal(err)
	}
	// Older servers could stop after the move but before saving its UID.
	if _, err := a.db.Exec("UPDATE message_snoozes SET folder_uid=0 WHERE message_id=?", id); err != nil {
		t.Fatal(err)
	}
	due = due.Add(time.Hour)
	if _, err := a.snoozeMessage(ctx, user.ID, id, due); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{inbox, s.FolderID} {
		if err := a.moveMessageMaildir(ctx, id, folder); err != nil {
			t.Fatal(err)
		}
	}
	a.setNow(func() time.Time { return due })
	if err := a.processDueSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 0)
	if got := messageFolderID(t, a, id); got != s.FolderID {
		t.Fatalf("rescheduled reminder survived folder round trip: %q", got)
	}
}

func TestSnoozeExpiredLeaseCannotCommitAfterLockWait(t *testing.T) {
	for _, action := range []string{"cancel pending", "worker restore"} {
		t.Run(action, func(t *testing.T) {
			a, user, mb := snoozeFixture(t)
			a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
			ctx := t.Context()
			id, _, inbox := insertInboxMessage(t, a, ctx, mb.ID, "<expired@example.test>", true)
			now := a.now().UTC().Truncate(time.Second)
			due := now.Add(time.Hour)
			if action == "worker restore" {
				if _, err := a.snoozeMessage(ctx, user.ID, id, due); err != nil {
					t.Fatal(err)
				}
				now = due
			}
			a.setNow(func() time.Time { return now })
			before, err := a.maildirMessageState(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			done := make(chan error, 1)
			go func() {
				if action == "worker restore" {
					_, err := a.restoreSnooze(ctx, user.ID, id, due)
					done <- err
				} else {
					_, err := a.snoozeMessage(ctx, user.ID, id, due)
					done <- err
				}
			}()
			waitForMaildirLockWaiters(t, a, id, 1)
			// Wall-clock leases can expire before the monotonic context timer.
			expired := now.Add(snoozeLease)
			a.setNow(func() time.Time { return expired })
			if action == "cancel pending" {
				if mailbox, err := a.restoreSnooze(ctx, user.ID, id, time.Time{}); mailbox != "" || err != nil {
					t.Fatalf("cancel: mailbox=%q err=%v", mailbox, err)
				}
				checkSnoozeCount(t, a, 0)
				a.setNow(func() time.Time { return now })
			}
			unlock()
			if err := <-done; !errors.Is(err, errSnoozeBusy) {
				t.Errorf("expired claim result: %v", err)
			}
			if after, err := a.maildirMessageState(ctx, id); err != nil || after != before {
				t.Fatalf("expired move changed message: %+v err=%v", after, err)
			}
			if _, err := os.Stat(before.RawPath); err != nil {
				t.Fatal(err)
			}
			var n int
			if err := a.db.QueryRow("SELECT count(*) FROM user_notifications WHERE type='mail.snooze_due'").Scan(&n); err != nil || n != 0 {
				t.Fatalf("notifications=%d err=%v", n, err)
			}
			if action == "worker restore" {
				checkSnoozeCount(t, a, 1)
				a.setNow(func() time.Time { return expired.Add(time.Minute) })
				if err := a.processDueSnoozes(ctx); err != nil {
					t.Fatal(err)
				}
			}
			checkSnoozeCount(t, a, 0)
			if got := messageFolderID(t, a, id); got != inbox {
				t.Fatalf("final folder=%q want inbox", got)
			}
		})
	}
}

func TestSnoozeRescheduleRejectsSkippedUpdate(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	due := a.now().Add(time.Hour)
	if _, err := a.snoozeMessage(t.Context(), user.ID, id, due); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER skip_schedule BEFORE UPDATE OF wake_at ON message_snoozes BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.snoozeMessage(t.Context(), user.ID, id, due.Add(time.Hour)); !errors.Is(err, errSnoozeBusy) {
		t.Fatalf("skipped reschedule: %v", err)
	}
	var wake, next string
	if err := a.db.QueryRow("SELECT wake_at,next_attempt_at FROM message_snoozes WHERE message_id=?", id).Scan(&wake, &next); err != nil || wake != queueTimestamp(due) || next != wake {
		t.Fatalf("wake=%q next=%q err=%v", wake, next, err)
	}
}

func TestSnoozeWorkerPublishesCommittedMovesOnCancellation(t *testing.T) {
	for _, extra := range []bool{false, true} {
		name := "cancel on last candidate"
		if extra {
			name = "cancel before remaining candidate"
		}
		t.Run(name, func(t *testing.T) {
			a, user, mb := snoozeFixture(t)
			inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			first := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
			blocked := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
			due := a.now().Add(time.Hour)
			if _, err := a.snoozeMessage(ctx, user.ID, first, due); err != nil {
				t.Fatal(err)
			}
			s, err := a.snoozeMessage(ctx, user.ID, blocked, due.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			wantRemaining := 1
			if extra {
				last := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
				if _, err := a.snoozeMessage(ctx, user.ID, last, due.Add(2*time.Second)); err != nil {
					t.Fatal(err)
				}
				wantRemaining++
			}
			a.setNow(func() time.Time { return due.Add(2 * time.Second) })
			events, stop := a.subscribeSyncEvents(user.ID)
			defer stop()
			other, stopOther := a.subscribeSyncEvents("other")
			defer stopOther()
			unlock := sync.OnceFunc(a.lockMaildirMessage(blocked))
			defer unlock()
			done := make(chan error, 1)
			go func() { done <- a.processDueSnoozes(ctx) }()
			waitForMaildirLockWaiters(t, a, blocked, 1)
			cancel()
			unlock()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("scan error = %v, want context canceled", err)
			}
			if len(events) != 1 || len(other) != 0 {
				t.Errorf("SSE owner=%d other=%d, want 1 and 0", len(events), len(other))
			}
			checkSnoozeCount(t, a, wantRemaining)
			if got := messageFolderID(t, a, first); got != inbox {
				t.Errorf("first message folder = %q, want inbox", got)
			}
			if got := messageFolderID(t, a, blocked); got != s.FolderID {
				t.Errorf("blocked message folder = %q, want snoozed folder", got)
			}
			var count int
			if err := a.db.QueryRow("SELECT count(*) FROM user_notifications WHERE type='mail.snooze_due'").Scan(&count); err != nil || count != 1 {
				t.Fatalf("notifications=%d err=%v, want 1", count, err)
			}
		})
	}
}

func TestSnoozeWorkerMissingDestinationDoesNotStarveBatch(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	ctx := t.Context()
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	archive := reconcileTestFolder(t, a, mb.ID, "Archive", "")
	first := a.now().Add(time.Hour)
	var blocked string
	for range 50 {
		blocked = insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
		if _, err := a.snoozeMessage(ctx, user.ID, blocked, first); err != nil {
			t.Fatal(err)
		}
	}
	ready := insertPaginationTestMessage(t, a, mb, archive, a.now(), false)
	due := first.Add(time.Second)
	if _, err := a.snoozeMessage(ctx, user.ID, ready, due); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("DELETE FROM folders WHERE id=?", inbox); err != nil {
		t.Fatal(err)
	}
	a.setNow(func() time.Time { return due })
	for range 2 {
		if err := a.processDueSnoozes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if messageFolderID(t, a, ready) != archive {
		t.Fatal("missing fallback kept the next batch from running")
	}
	checkSnoozeCount(t, a, 50)
	var wake, next, lease string
	if err := a.db.QueryRow("SELECT wake_at,next_attempt_at,lease_until FROM message_snoozes WHERE message_id=?", blocked).Scan(&wake, &next, &lease); err != nil || wake != queueTimestamp(first) || next <= queueTimestamp(due) || lease != "" {
		t.Fatalf("wake=%s next=%s lease=%s err=%v", wake, next, lease, err)
	}
	if _, err := a.restoreSnooze(ctx, user.ID, blocked, time.Time{}); !errors.Is(err, errSnoozeFolder) {
		t.Fatalf("missing fallback: %v", err)
	}
	restored := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	a.setNow(func() time.Time { return due.Add(time.Minute) })
	if err := a.processDueSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 0)
	if messageFolderID(t, a, blocked) != restored {
		t.Fatal("did not retry after inbox recovery")
	}
}

func TestSnoozeWorkerRejectsInvalidInbox(t *testing.T) {
	for _, reason := range []string{"current folder", "external mirror", "trash role"} {
		t.Run(reason, func(t *testing.T) {
			a, user, mb := snoozeFixture(t)
			ctx := t.Context()
			inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
			id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
			due := a.now().Add(time.Hour)
			s, err := a.snoozeMessage(ctx, user.ID, id, due)
			if err != nil {
				t.Fatal(err)
			}
			switch reason {
			case "current folder":
				if _, err := a.db.Exec("DELETE FROM folders WHERE id=?", inbox); err != nil {
					t.Fatal(err)
				}
				_, err = a.db.Exec("UPDATE folders SET name='Inbox' WHERE id=?", s.FolderID)
			case "external mirror":
				insertUIDValidityRescanAccount(t, a, "external", user.ID, mb.ID)
				reconcileTestState(t, a, "external", "INBOX", inbox, 1)
			case "trash role":
				_, err = a.db.Exec("UPDATE folders SET role='trash' WHERE id=?", inbox)
			}
			if err != nil {
				t.Fatal(err)
			}

			events, stop := a.subscribeSyncEvents(user.ID)
			defer stop()
			checkNotifications := func(want int) {
				t.Helper()
				var n int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM user_notifications WHERE user_id=? AND type='mail.snooze_due'", user.ID).Scan(&n); err != nil || n != want {
					t.Fatalf("notifications=%d want=%d err=%v", n, want, err)
				}
			}
			a.setNow(func() time.Time { return due })
			if err := a.processDueSnoozes(ctx); err != nil {
				t.Fatal(err)
			}
			checkNotifications(0)
			if len(events) != 0 || messageFolderID(t, a, id) != s.FolderID {
				t.Errorf("invalid destination triggered a move or sync event (events=%d)", len(events))
			}
			if _, err := a.restoreSnoozeIfVersion(ctx, user.ID, id, time.Time{}, s.Version); !errors.Is(err, errSnoozeFolder) {
				t.Errorf("manual restore with invalid Inbox: %v", err)
			}
			retry := due.Add(time.Minute)
			var wake, next, lease string
			if err := a.db.QueryRow("SELECT wake_at,next_attempt_at,lease_until FROM message_snoozes WHERE message_id=? AND version=?", id, s.Version).Scan(&wake, &next, &lease); err != nil || wake != s.Until || next != queueTimestamp(retry) || lease != "" {
				t.Fatalf("wake=%s next=%s lease=%s err=%v", wake, next, lease, err)
			}

			// Make a different local Inbox available before the retry deadline.
			if _, err := a.db.Exec("UPDATE folders SET name='Renamed' WHERE mailbox_id=? AND name='Inbox'", mb.ID); err != nil {
				t.Fatal(err)
			}
			replacement := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
			if err := a.processDueSnoozes(ctx); err != nil {
				t.Fatal(err)
			}
			checkSnoozeCount(t, a, 1)
			a.setNow(func() time.Time { return retry })
			if err := a.processDueSnoozes(ctx); err != nil {
				t.Fatal(err)
			}
			checkSnoozeCount(t, a, 0)
			checkNotifications(1)
			if messageFolderID(t, a, id) != replacement || len(events) != 1 {
				t.Fatal("retry did not restore to the replacement Inbox exactly once")
			}
		})
	}
}
