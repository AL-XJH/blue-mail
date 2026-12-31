package app

import (
	"os"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestProfileCleanupKeepsRestoredMail(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	trash, err := a.ensureFolder(t.Context(), box.ID, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := a.ensureFolder(t.Context(), box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"cleanup-1", "cleanup-2"} {
		insertBulkTestMessage(t, a, box.ID, trash, id, i+11, false, true)
	}
	// Once the first deletion commits, the other selected message is back in Inbox.
	if _, err := a.db.Exec(`CREATE TRIGGER restore_other AFTER DELETE ON messages BEGIN
 UPDATE messages SET folder_id=(SELECT id FROM folders WHERE mailbox_id=OLD.mailbox_id AND name='Inbox')
 WHERE id IN ('cleanup-1','cleanup-2'); END`); err != nil {
		t.Fatal(err)
	}
	var out struct{ Affected int }
	code := client.do("POST", "/api/me/cleanup", map[string]string{"mailboxId": box.ID, "target": "empty-trash"}, &out)
	var remaining int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE folder_id=? AND id IN ('cleanup-1','cleanup-2')", inbox).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if code != 200 || out.Affected != 1 || remaining != 1 {
		t.Fatalf("status=%d deleted=%d restored=%d", code, out.Affected, remaining)
	}
}

func TestProfileCleanupLocalSpam(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	spam, err := a.ensureFolder(t.Context(), box.ID, "Spam")
	if err != nil {
		t.Fatal(err)
	}
	account, _, _ := seedMirrorAccount(t, a, box.UserID, box.ID)
	mapped := insertExternalMappedMessage(t, a, box.ID, spam, account, "Junk", "mixed-spam")
	insertBulkTestMessage(t, a, box.ID, spam, "cleanup-spam", 11, false, false)
	var out struct{ Affected int }
	payload := map[string]string{"mailboxId": box.ID, "target": "empty-spam"}
	if code := client.do("POST", "/api/me/cleanup", payload, &out); code != 200 || out.Affected != 1 {
		t.Fatalf("status=%d deleted=%d", code, out.Affected)
	}
	if messageFolderID(t, a, mapped) != spam {
		t.Fatal("mapped message moved")
	}
	if code := client.do("POST", "/api/me/cleanup", payload, &out); code != 200 || out.Affected != 0 {
		t.Fatalf("repeat status=%d deleted=%d", code, out.Affected)
	}
}

func TestProfileCleanupDeleteFailure(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	trash, err := a.ensureFolder(t.Context(), box.ID, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	insertBulkTestMessage(t, a, box.ID, trash, "cleanup-fail", 11, false, false)
	if _, err := a.db.Exec("CREATE TRIGGER block_delete BEFORE DELETE ON messages BEGIN SELECT RAISE(ABORT,'busy'); END"); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/me/cleanup", map[string]string{"mailboxId": box.ID, "target": "empty-trash"}, nil); code != 500 {
		t.Fatalf("status=%d", code)
	}
	if messageFolderID(t, a, "cleanup-fail") != trash {
		t.Fatal("failed deletion changed folder")
	}
}

func TestProfileCleanupArchiveSkipsChangedAndExternalMail(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	inbox, err := a.ensureFolder(t.Context(), box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := a.ensureFolder(t.Context(), box.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	account, _, _ := seedMirrorAccount(t, a, box.UserID, box.ID)
	mapped := insertExternalMappedMessage(t, a, box.ID, inbox, account, "INBOX", "mixed-inbox")
	if _, err := a.db.Exec("UPDATE messages SET is_read=1 WHERE id=?", mapped); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"archive-a", "archive-b", "archive-c"} {
		insertBulkTestMessage(t, a, box.ID, inbox, id, 11+i, false, true)
	}
	// The first move simulates the user moving a second row and marking a third unread.
	if _, err := a.db.Exec(`CREATE TRIGGER change_other AFTER UPDATE OF folder_id ON messages WHEN NEW.id='archive-a' BEGIN
 UPDATE messages SET folder_id=(SELECT id FROM folders WHERE mailbox_id=OLD.mailbox_id AND name='Trash') WHERE id='archive-b';
 UPDATE messages SET is_read=0,imap_modseq=imap_modseq+1 WHERE id='archive-c'; END`); err != nil {
		t.Fatal(err)
	}
	var out struct{ Affected int }
	if code := client.do("POST", "/api/me/cleanup", map[string]string{"mailboxId": box.ID, "target": "archive-read-inbox"}, &out); code != 200 || out.Affected != 1 {
		t.Fatalf("status=%d archived=%d", code, out.Affected)
	}
	trash, err := a.ensureFolder(t.Context(), box.ID, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"archive-a": archive, "archive-b": trash, "archive-c": inbox, mapped: inbox} {
		if got := messageFolderID(t, a, id); got != want {
			t.Errorf("message %s folder=%s want=%s", id, got, want)
		}
	}
}

func TestProfileCleanupArchiveKeepsMailMarkedUnreadWhileWaiting(t *testing.T) {
	for _, storage := range []string{"database", "maildir"} {
		t.Run(storage, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			_, box := defaultAdminUserAndMailbox(t, a)
			if storage == "maildir" {
				a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
			}
			ctx := t.Context()
			id, _, inbox := insertInboxMessage(t, a, ctx, box.ID, "<archive-wait@example.test>", true)
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			finished := make(chan struct{})
			var moved int64
			var archiveErr error
			go func() {
				defer close(finished)
				moved, archiveErr = a.archiveReadInbox(ctx, box.ID)
			}()
			t.Cleanup(func() { <-finished })

			// Wait until archive has selected the message and is blocked on its lock.
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
			for {
				a.maildirMessageLocksMu.Lock()
				waiting := a.maildirMessageLocks[id].refs == 2
				a.maildirMessageLocksMu.Unlock()
				if waiting {
					break
				}
				select {
				case <-ticker.C:
				case <-finished:
					t.Fatalf("archive finished before waiting for the lock: moved=%d err=%v", moved, archiveErr)
				case <-deadline.C:
					t.Fatal("archive did not wait for the message lock")
				}
			}
			before, err := a.maildirMessageState(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			// Finish the flag write while holding the lock that archive is waiting for.
			if err := a.persistMaildirFlagsLocked(ctx, id, before, false, before.IsStarred); err != nil {
				t.Fatal(err)
			}
			unread, err := a.maildirMessageState(ctx, id)
			if err != nil || unread.IsRead || unread.FolderID != inbox {
				t.Fatalf("state after marking unread: %+v err=%v", unread, err)
			}
			unlock()
			<-finished
			if archiveErr != nil || moved != 0 {
				t.Errorf("archive moved=%d err=%v, want 0 and no error", moved, archiveErr)
			}
			if after, err := a.maildirMessageState(ctx, id); err != nil || after != unread {
				t.Errorf("archive changed unread mail: before=%+v after=%+v err=%v", unread, after, err)
			}
			if storage == "maildir" {
				if unread.RawPath == "" || unread.RawPath == before.RawPath {
					t.Fatalf("marking unread did not update the file path: %q", unread.RawPath)
				}
				if _, err := os.Stat(unread.RawPath); err != nil {
					t.Errorf("unread file missing from inbox: %v", err)
				}
			}
		})
	}
}

func TestProfileCleanupArchiveKeepsMailMovedBackToInbox(t *testing.T) {
	for _, storage := range []string{"database", "maildir"} {
		t.Run(storage, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			_, box := defaultAdminUserAndMailbox(t, a)
			if storage == "maildir" {
				a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
			}
			ctx := t.Context()
			first, _, inbox := insertInboxMessage(t, a, ctx, box.ID, "<first@example.test>", true)
			second, _, _ := insertInboxMessage(t, a, ctx, box.ID, "<second@example.test>", true)
			third, _, _ := insertInboxMessage(t, a, ctx, box.ID, "<third@example.test>", true)
			// The batch visits IDs in order. Hold the first lock so the later
			// messages can change after selection and before the batch moves them.
			ids := []string{first, second, third}
			slices.Sort(ids)
			blocked, restored, starred := ids[0], ids[1], ids[2]
			archive, err := a.ensureFolder(ctx, box.ID, "Archive")
			if err != nil {
				t.Fatal(err)
			}
			unlock := sync.OnceFunc(a.lockMaildirMessage(blocked))
			defer unlock()
			finished := make(chan struct{})
			var moved int64
			var archiveErr error
			go func() {
				defer close(finished)
				moved, archiveErr = a.archiveReadInbox(ctx, box.ID)
			}()
			t.Cleanup(func() { <-finished })
			waitForMaildirLockWaiters(t, a, blocked, 1)

			before, err := a.maildirMessageState(ctx, restored)
			if err != nil {
				t.Fatal(err)
			}
			for _, target := range []string{archive, inbox} {
				if err := a.moveMessageMaildir(ctx, restored, target); err != nil {
					t.Fatal(err)
				}
			}
			back, err := a.maildirMessageState(ctx, restored)
			if err != nil || back.FolderID != inbox || !back.IsRead || back.IMAPUID == before.IMAPUID {
				t.Fatalf("restored state: %+v, original UID=%d, err=%v", back, before.IMAPUID, err)
			}
			star := true
			if err := a.updateMessageMaildirFlags(ctx, starred, nil, &star); err != nil {
				t.Fatal(err)
			}
			unlock()
			<-finished
			if archiveErr != nil || moved != 2 {
				t.Errorf("archive moved=%d err=%v, want 2 and no error", moved, archiveErr)
			}
			if got, err := a.maildirMessageState(ctx, restored); err != nil || got != back {
				t.Errorf("archive changed restored mail: before=%+v after=%+v err=%v", back, got, err)
			}
			if storage == "maildir" {
				if _, err := os.Stat(back.RawPath); err != nil {
					t.Errorf("restored file missing from inbox: %v", err)
				}
			}
			if got := messageFolderID(t, a, blocked); got != archive {
				t.Errorf("unchanged message folder=%s, want archive", got)
			}
			if got, err := a.maildirMessageState(ctx, starred); err != nil || got.FolderID != archive || !got.IsStarred {
				t.Errorf("starred message after archive: %+v err=%v", got, err)
			}
		})
	}
}

func BenchmarkProfileCleanupTrash(b *testing.B) {
	a, mb, trash := seedClearBatch(b, 100)
	reads := countMailQueries(b, a)
	if _, err := a.db.Exec("CREATE TEMP TABLE originals AS SELECT * FROM messages WHERE folder_id=?", trash.ID); err != nil {
		b.Fatal(err)
	}
	var total int64
	for b.Loop() {
		reads.Store(0)
		n, err := a.deleteMessagesInFolder(b.Context(), mb.ID, "Trash")
		if err != nil || n != 100 {
			b.Fatal(n, err)
		}
		b.StopTimer()
		total += reads.Load()
		if _, err := a.db.Exec("INSERT INTO messages SELECT * FROM originals"); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(total)/float64(b.N), "queries/op")
}

func TestProfileCleanupBatches(t *testing.T) {
	const n = clearFolderBatchSize + 2
	a, mb, trash := seedClearBatch(t, n)
	seq := func() int64 {
		var v int64
		if err := a.db.QueryRow("SELECT highest_modseq FROM folders WHERE id=?", trash.ID).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := seq()
	reads := countMailQueries(t, a)
	cleared, err := a.deleteMessagesInFolder(t.Context(), mb.ID, "Trash")
	// Resolve folder, select versions, then UPDATE ... RETURNING once per batch.
	if err != nil || cleared != n || reads.Load() != 4 {
		t.Fatal(cleared, err, reads.Load())
	}
	if delta := seq() - before; delta != n {
		t.Fatal(delta)
	}
}

func TestProfileCleanupBatchFailure(t *testing.T) {
	a, mb, trash := seedClearBatch(t, 4)
	if _, err := a.db.Exec(`CREATE TRIGGER protect_one BEFORE DELETE ON messages WHEN OLD.id='bench-msg-2' BEGIN SELECT RAISE(ABORT,'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	cleared, err := a.deleteMessagesInFolder(t.Context(), mb.ID, "Trash")
	if err != nil || cleared != 3 || messageFolderID(t, a, "bench-msg-2") != trash.ID {
		t.Fatal(cleared, err)
	}
}
