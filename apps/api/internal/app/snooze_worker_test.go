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
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	run(1)
	now = until.Add(time.Minute)
	run(2)
	run(2)
	if state, err := a.maildirMessageState(ctx, blocked); err != nil || state.FolderID != inbox || !state.IsRead {
		t.Fatalf("state=%+v err=%v", state, err)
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
