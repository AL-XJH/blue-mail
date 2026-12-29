package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func snoozeFixture(t *testing.T) (*App, *User, *Mailbox) {
	t.Helper()
	a := newTestApp(t)
	stopTestWorkers(a)
	if err := a.migrateSnoozes(context.Background()); err != nil {
		t.Fatal(err)
	}
	user, mb := defaultAdminUserAndMailbox(t, a)
	return a, user, mb
}

func checkSnoozeCount(t *testing.T, a *App, want int) {
	t.Helper()
	var n int
	if err := a.db.QueryRow("SELECT count(*) FROM message_snoozes").Scan(&n); err != nil || n != want {
		t.Fatalf("snoozes=%d, want %d, err=%v", n, want, err)
	}
}

func TestSnoozeMaildirRoundTrip(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	ctx := context.Background()
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	id, _, inbox := insertInboxMessage(t, a, ctx, mb.ID, "<later@example.test>", true)
	before, err := a.maildirMessageState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	until := a.now().Add(time.Hour)
	s, err := a.snoozeMessage(ctx, user.ID, id, until)
	if err != nil || s.OriginalFolderID != inbox || s.Folder != "Snoozed" || s.Until != queueTimestamp(until) {
		t.Fatalf("snooze=%+v err=%v", s, err)
	}
	if err := a.migrateSnoozes(ctx); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 1)
	after, err := a.maildirMessageState(ctx, id)
	if err != nil || after.FolderID != s.FolderID || !after.IsRead || !strings.Contains(filepath.ToSlash(after.RawPath), "/.Snoozed/cur/") {
		t.Fatalf("moved=%+v err=%v", after, err)
	}
	if _, err := os.Stat(before.RawPath); !os.IsNotExist(err) {
		t.Fatalf("old file still present: %v", err)
	}
	if _, err := os.Stat(after.RawPath); err != nil {
		t.Fatal(err)
	}
	later, err := a.snoozeMessage(ctx, user.ID, id, until.Add(time.Hour))
	if err != nil || later.SnoozedAt != s.SnoozedAt || later.OriginalFolderID != inbox || later.Until == s.Until {
		t.Fatalf("rescheduled=%+v err=%v", later, err)
	}
	if _, err := a.restoreSnooze(ctx, user.ID, id, until); !errors.Is(err, errSnoozeBusy) {
		t.Fatalf("stale wakeup: %v", err)
	}
	if state, err := a.maildirMessageState(ctx, id); err != nil || state != after {
		t.Fatalf("rescheduling moved message: %+v %v", state, err)
	}
	if got, err := a.restoreSnooze(ctx, user.ID, id, time.Time{}); err != nil || got != mb.ID {
		t.Fatalf("restore=%s err=%v", got, err)
	}
	back, err := a.maildirMessageState(ctx, id)
	if err != nil || back.FolderID != inbox || back.IMAPUID <= before.IMAPUID || back.IMAPModSeq <= before.IMAPModSeq || !back.IsRead {
		t.Fatalf("restored=%+v err=%v", back, err)
	}
	if _, err := os.Stat(back.RawPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(after.RawPath); !os.IsNotExist(err) {
		t.Fatalf("snoozed file still present: %v", err)
	}
	if got, err := a.restoreSnooze(ctx, user.ID, id, time.Time{}); err != nil || got != "" {
		t.Fatalf("duplicate restore=%s err=%v", got, err)
	}
	checkSnoozeCount(t, a, 0)
}

func TestSnoozeFolderChanges(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	ctx := context.Background()
	reconcileTestFolder(t, a, mb.ID, "Snoozed", "")
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	for _, action := range []string{"rename", "move", "delete message", "delete folder"} {
		t.Run(action, func(t *testing.T) {
			original := reconcileTestFolder(t, a, mb.ID, "Snoozed", "")
			id := insertPaginationTestMessage(t, a, mb, original, a.now(), true)
			s, err := a.snoozeMessage(ctx, user.ID, id, a.now().Add(time.Hour))
			if err != nil || s.FolderID == original || s.Folder != "Snoozed (LapisMail)" {
				t.Fatalf("snooze=%+v err=%v", s, err)
			}
			want := original
			switch action {
			case "rename":
				_, err = a.db.Exec("UPDATE folders SET name='Renamed' WHERE id=?", original)
			case "move":
				want = inbox
				if err := a.moveMessageMaildir(ctx, id, inbox); err != nil {
					t.Fatal(err)
				}
				if err := a.moveMessageMaildir(ctx, id, s.FolderID); err != nil {
					t.Fatal(err)
				}
				want = s.FolderID
				after := a.now().Add(2 * time.Hour)
				a.setNow(func() time.Time { return after })
				err = a.processDueSnoozes(ctx)
				checkSnoozeCount(t, a, 0)
			case "delete message":
				_, err = a.db.Exec("DELETE FROM messages WHERE id=?", id)
				if err != nil {
					t.Fatal(err)
				}
				checkSnoozeCount(t, a, 0)
				return
			case "delete folder":
				want = inbox
				_, err = a.db.Exec("DELETE FROM folders WHERE id=?", original)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.restoreSnooze(ctx, user.ID, id, time.Time{}); err != nil {
				t.Fatal(err)
			}
			if state, err := a.maildirMessageState(ctx, id); err != nil || state.FolderID != want || !state.IsStarred {
				t.Fatalf("state=%+v err=%v", state, err)
			}
			checkSnoozeCount(t, a, 0)
		})
	}
}

func TestSnoozeReusesLegacyFolder(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	ctx := t.Context()
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	const legacyName = "Snoozed (Blue Mail)"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO folders(id,mailbox_id,name,role,created_at)
		VALUES('snz_legacy',?,?,'snoozed',CURRENT_TIMESTAMP)`, mb.ID, legacyName); err != nil {
		t.Fatal(err)
	}
	id, _, inbox := insertInboxMessage(t, a, ctx, mb.ID, "<legacy-snooze@example.test>", false)
	s, err := a.snoozeMessage(ctx, user.ID, id, a.now().Add(time.Hour))
	if err != nil || s.FolderID != "snz_legacy" || s.Folder != legacyName {
		t.Fatalf("snooze=%+v err=%v", s, err)
	}
	if _, err := a.restoreSnooze(ctx, user.ID, id, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if state, err := a.maildirMessageState(ctx, id); err != nil || state.FolderID != inbox {
		t.Fatalf("restored state=%+v err=%v", state, err)
	}
}

func TestSnoozeMoveFailures(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	ctx := context.Background()
	id, _, inbox := insertInboxMessage(t, a, ctx, mb.ID, "<retry@example.test>", true)
	block := blockRuleMoveTarget(t, a, mb.ID, "Snoozed", id)
	until := a.now().Add(time.Hour)
	if _, err := a.snoozeMessage(ctx, user.ID, id, until); err == nil {
		t.Fatal("blocked move succeeded")
	}
	checkSnoozeCount(t, a, 0)
	if state, err := a.maildirMessageState(ctx, id); err != nil || state.FolderID != inbox {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	s, err := a.snoozeMessage(ctx, user.ID, id, until)
	if err != nil {
		t.Fatal(err)
	}
	block = blockRuleMoveTarget(t, a, mb.ID, "Inbox", id)
	if _, err := a.restoreSnooze(ctx, user.ID, id, time.Time{}); err == nil {
		t.Fatal("blocked restore succeeded")
	}
	checkSnoozeCount(t, a, 1)
	if state, err := a.maildirMessageState(ctx, id); err != nil || state.FolderID != s.FolderID {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	if _, err := a.restoreSnooze(ctx, user.ID, id, time.Time{}); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 0)
}

func TestSnoozeScope(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	ctx := context.Background()
	until := a.now().Add(time.Hour)
	for _, name := range []string{"Drafts", "Trash", "Spam", "外部 · Mail · 收件箱"} {
		folder := reconcileTestFolder(t, a, mb.ID, name, "")
		id := insertPaginationTestMessage(t, a, mb, folder, a.now(), false)
		if _, err := a.snoozeMessage(ctx, user.ID, id, until); !errors.Is(err, errSnoozeFolder) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	id := insertPaginationTestMessage(t, a, mb, reconcileTestFolder(t, a, mb.ID, "Inbox", ""), a.now(), false)
	if _, err := a.snoozeMessage(ctx, "other", id, until); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if _, err := a.restoreSnooze(ctx, "other", id, time.Time{}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	insertUIDValidityRescanAccount(t, a, "external", user.ID, mb.ID)
	reconcileTestMapping(t, a, "external", "INBOX", 1, 1, strings.TrimPrefix(id, "mail_"))
	if _, err := a.snoozeMessage(ctx, user.ID, id, until); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("external: %v", err)
	}
	checkSnoozeCount(t, a, 0)
}

func TestSnoozeUIDFailureRollsBackMove(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	ctx := t.Context()
	id, _, inbox := insertInboxMessage(t, a, ctx, mb.ID, "<rollback@example.test>", false)
	before, err := a.maildirMessageState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER fail_uid BEFORE UPDATE OF folder_uid ON message_snoozes BEGIN SELECT RAISE(ABORT,'uid unavailable'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.snoozeMessage(ctx, user.ID, id, a.now().Add(time.Hour)); err == nil || !strings.Contains(err.Error(), "uid unavailable") {
		t.Fatalf("got %v", err)
	}
	after, err := a.maildirMessageState(ctx, id)
	if err != nil || after != before || after.FolderID != inbox {
		t.Fatalf("move escaped rollback: before=%+v after=%+v err=%v", before, after, err)
	}
	if _, err := os.Stat(before.RawPath); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 0)
}

func TestSnoozeLegacyVersionMigration(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	ctx := t.Context()
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	due := a.now().Add(time.Hour)
	if _, err := a.snoozeMessage(ctx, user.ID, id, due); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("ALTER TABLE message_snoozes DROP COLUMN version"); err != nil {
		t.Fatal(err)
	}
	var prior string
	for i := 0; i < 2; i++ {
		if err := a.migrateSnoozes(ctx); err != nil {
			t.Fatal(err)
		}
		var version, wake string
		if err := a.db.QueryRow("SELECT s.version,s.wake_at"+activeSnoozes+" AND s.message_id=?", id).Scan(&version, &wake); err != nil || version == "" || wake != queueTimestamp(due) || (i > 0 && version != prior) {
			t.Fatalf("migration %d changed schedule or lost version: %v", i, err)
		}
		prior = version
	}
	if _, err := a.restoreSnoozeIfVersion(ctx, user.ID, id, time.Time{}, prior); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 0)
}

func TestSnoozeMigrateExistingReminder(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	ctx := t.Context()
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	s, err := a.snoozeMessage(ctx, user.ID, id, a.now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`ALTER TABLE message_snoozes DROP COLUMN folder_uid;
	 CREATE TRIGGER snoozes_move AFTER UPDATE OF folder_id ON messages BEGIN SELECT 1; END;
	 CREATE TRIGGER snoozes_transfer AFTER UPDATE OF user_id ON mailboxes BEGIN SELECT 1; END;`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrateSnoozes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var uid int64
	var wake string
	if err := a.db.QueryRow("SELECT s.folder_uid,s.wake_at"+activeSnoozes+" AND s.message_id=?", id).Scan(&uid, &wake); err != nil || uid <= 0 || wake != s.Until {
		t.Fatalf("migrated UID=%d wake=%s err=%v", uid, wake, err)
	}
	var remaining int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE type='trigger' AND name IN ('snoozes_move','snoozes_transfer')`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("obsolete triggers=%d err=%v", remaining, err)
	}
}

func TestSnoozeConcurrentCancellationAndDisconnect(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	unlock := sync.OnceFunc(a.lockMaildirMessage(id))
	defer unlock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := a.snoozeMessage(ctx, user.ID, id, a.now().Add(time.Hour))
		done <- err
	}()
	waitForMaildirLockWaiters(t, a, id, 1)
	if _, err := a.restoreSnooze(t.Context(), user.ID, id, time.Time{}); !errors.Is(err, errSnoozeBusy) {
		t.Fatalf("cancellation during first move: %v", err)
	}
	cancel()
	unlock()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("disconnected request: %v", err)
	}
	checkSnoozeCount(t, a, 0)
	if messageFolderID(t, a, id) != inbox {
		t.Fatal("disconnected request moved the message")
	}
}
