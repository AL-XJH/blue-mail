package app

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestMigrateIMAPFolderCountersCompleteUIDs(t *testing.T) {
	for _, tc := range []struct {
		name       string
		next, high int64
		wantNext   int64
		wantHigh   int64
	}{
		{"equal UID", 40, 50, 41, 90},
		{"lagging UID", 3, 200, 41, 200},
		{"lagging MODSEQ", 100, 50, 100, 90},
		{"higher counters", 100, 200, 100, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ctx, mailbox := benchSeed(t, 2)
			stopTestWorkers(a)
			folder, err := a.ensureFolder(ctx, mailbox, "Legacy")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`UPDATE messages SET folder_id=?,imap_uid=39+CAST(substr(id,11) AS INTEGER),
 imap_modseq=88+2*CAST(substr(id,11) AS INTEGER) WHERE id LIKE 'bench-msg-%'`, folder); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE folders SET uid_next=?,highest_modseq=? WHERE id=?", tc.next, tc.high, folder); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("DELETE FROM system_settings WHERE key='imapFolderCounters'"); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := a.migrateIMAPMetadata(ctx); err != nil {
					t.Fatal(err)
				}
			}
			for i := range 2 {
				id, err := a.insertMessage(ctx, storedMessage{
					MailboxID: mailbox, FolderID: folder, MessageUID: newID("counter-test"),
					Subject: "After upgrade", BodyText: "New message", SentAt: a.now(), ReceivedAt: a.now(),
				}, nil)
				if err != nil {
					t.Fatalf("delivery %d after migration: %v", i+1, err)
				}
				var got imapMetadata
				if err := a.db.QueryRow("SELECT imap_uid,imap_modseq FROM messages WHERE id=?", id).Scan(&got.UID, &got.ModSeq); err != nil {
					t.Fatal(err)
				}
				want := imapMetadata{tc.wantNext + int64(i), tc.wantHigh + int64(i) + 1}
				if got != want {
					t.Errorf("delivery %d metadata=%+v want=%+v", i+1, got, want)
				}
			}
			for i := range 2 {
				var got imapMetadata
				if err := a.db.QueryRow("SELECT imap_uid,imap_modseq FROM messages WHERE id=?", fmt.Sprintf("bench-msg-%d", i)).Scan(&got.UID, &got.ModSeq); err != nil {
					t.Fatal(err)
				}
				if want := (imapMetadata{39 + int64(i), 88 + 2*int64(i)}); got != want {
					t.Errorf("existing message %d metadata=%+v want=%+v", i, got, want)
				}
			}
		})
	}
}

func TestMigrateIMAPFolderCountersAtomicRetry(t *testing.T) {
	for _, tc := range []struct {
		name, trigger string
	}{
		{"counter failure", `BEFORE UPDATE OF uid_next ON folders WHEN OLD.uid_next=40
 BEGIN SELECT RAISE(ABORT,'counter write failed'); END`},
		{"counter skipped", `BEFORE UPDATE OF uid_next ON folders WHEN OLD.uid_next=40
 BEGIN SELECT RAISE(IGNORE); END`},
		{"marker failure", `BEFORE INSERT ON system_settings WHEN NEW.key='imapFolderCounters'
 BEGIN SELECT RAISE(ABORT,'marker write failed'); END`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ctx, mailbox := benchSeed(t, 1)
			stopTestWorkers(a)
			var folder string
			if err := a.db.QueryRow("SELECT folder_id FROM messages WHERE id='bench-msg-0'").Scan(&folder); err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{
				"UPDATE messages SET imap_uid=40,imap_modseq=90 WHERE id='bench-msg-0'",
				"UPDATE folders SET uid_next=40,highest_modseq=50 WHERE id=(SELECT folder_id FROM messages WHERE id='bench-msg-0')",
				"DELETE FROM system_settings WHERE key='imapFolderCounters'",
				"CREATE TRIGGER reject_counter_migration " + tc.trigger,
			} {
				if _, err := a.db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.migrateIMAPMetadata(ctx); err == nil {
				t.Error("migration succeeded despite failed write")
			}
			var next, high int64
			if err := a.db.QueryRow("SELECT uid_next,highest_modseq FROM folders WHERE id=?", folder).Scan(&next, &high); err != nil {
				t.Fatal(err)
			}
			if next != 40 || high != 50 {
				t.Errorf("failed migration left counters=%d/%d, want 40/50", next, high)
			}
			var markers int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM system_settings WHERE key='imapFolderCounters'").Scan(&markers); err != nil || markers != 0 {
				t.Fatalf("failed migration markers=%d err=%v", markers, err)
			}
			if _, err := a.db.Exec("DROP TRIGGER reject_counter_migration"); err != nil {
				t.Fatal(err)
			}
			if err := a.migrateIMAPMetadata(ctx); err != nil {
				t.Fatal(err)
			}
			if meta, err := a.nextIMAPMetadata(ctx, a.db, mailbox, folder); err != nil || meta != (imapMetadata{41, 91}) {
				t.Fatalf("allocation after retry=%+v err=%v", meta, err)
			}
		})
	}
}

func TestMigrateIMAPFolderCountersMixedUIDsAndFastPath(t *testing.T) {
	a, ctx, mailbox := benchSeed(t, 2)
	stopTestWorkers(a)
	var folder string
	if err := a.db.QueryRow("SELECT folder_id FROM messages WHERE id='bench-msg-0'").Scan(&folder); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET folder_id=?,imap_uid=40,imap_modseq=90 WHERE id='bench-msg-1'", folder); err != nil {
		t.Fatal(err)
	}
	empty, err := a.ensureFolder(ctx, mailbox, "Empty")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE folders SET uid_next=500,highest_modseq=600 WHERE id=?", empty); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO system_settings(key,value,updated_at) VALUES('imapFolderCounters','v0','')
 ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateIMAPMetadata(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]imapMetadata{
		"bench-msg-0": {41, 91},
		"bench-msg-1": {40, 90},
	} {
		var got imapMetadata
		if err := a.db.QueryRow("SELECT imap_uid,imap_modseq FROM messages WHERE id=?", id).Scan(&got.UID, &got.ModSeq); err != nil || got != want {
			t.Errorf("message %s metadata=%+v want=%+v err=%v", id, got, want, err)
		}
	}
	for id, want := range map[string]imapMetadata{folder: {42, 91}, empty: {500, 600}} {
		var got imapMetadata
		if err := a.db.QueryRow("SELECT uid_next,highest_modseq FROM folders WHERE id=?", id).Scan(&got.UID, &got.ModSeq); err != nil || got != want {
			t.Errorf("folder %s counters=%+v want=%+v err=%v", id, got, want, err)
		}
	}
	var version string
	if err := a.db.QueryRow("SELECT value FROM system_settings WHERE key='imapFolderCounters'").Scan(&version); err != nil || version != "v1" {
		t.Fatalf("migration version=%q err=%v", version, err)
	}
	queries := countMailQueries(t, a)
	for range 2 {
		queries.Store(0)
		if err := a.migrateIMAPFolderCounters(ctx); err != nil {
			t.Fatal(err)
		}
		if n := queries.Load(); n != 1 {
			t.Fatalf("completed migration queries=%d want=1", n)
		}
	}
}

func TestMigrateIMAPFolderCountersUIDOverflow(t *testing.T) {
	a, ctx, _ := benchSeed(t, 1)
	stopTestWorkers(a)
	if _, err := a.db.Exec("UPDATE messages SET imap_uid=? WHERE id='bench-msg-0'", int64(math.MaxInt64)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE folders SET uid_next=1 WHERE id=(SELECT folder_id FROM messages WHERE id='bench-msg-0')"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key='imapFolderCounters'"); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateIMAPMetadata(ctx); err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("overflow error=%v", err)
	}
	var next int64
	if err := a.db.QueryRow("SELECT uid_next FROM folders WHERE id=(SELECT folder_id FROM messages WHERE id='bench-msg-0')").Scan(&next); err != nil || next != 1 {
		t.Fatalf("overflow changed next UID to %d err=%v", next, err)
	}
	var markers int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM system_settings WHERE key='imapFolderCounters'").Scan(&markers); err != nil || markers != 0 {
		t.Fatalf("overflow markers=%d err=%v", markers, err)
	}
}
