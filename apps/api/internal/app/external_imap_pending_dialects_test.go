package app

import (
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"
)

func TestExternalIMAPPendingFetchExternalDatabases(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			cfg := *a.config()
			cfg.DataDir, cfg.MaildirRoot = t.TempDir(), t.TempDir()
			a.setConfig(cfg)
			a.log, a.policy = slog.Default(), NewHTMLPolicy()
			ctx := t.Context()
			base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
			a.setNow(func() time.Time { return base })
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := a.db.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			count := func(db *App, query string, want int) {
				t.Helper()
				var n int
				if err := db.db.QueryRowContext(ctx, query).Scan(&n); err != nil || n != want {
					t.Fatalf("count=%d, want %d: %v (%s)", n, want, err, query)
				}
			}
			restore := func() *App {
				path := filepath.Join(t.TempDir(), "native.jsonl")
				const limit = 1 << 24
				cut, err := prepareNativeDatabaseCut(ctx, cfg, path, limit)
				if err != nil {
					t.Fatal("export:", err)
				}
				cut.Close()
				dst := labelTestDatabase(t, driver)
				if _, _, err := restoreNativeDatabaseRows(ctx, *dst.config(), path, limit); err != nil {
					t.Fatal("restore:", err)
				}
				return dst
			}
			for _, table := range []string{externalIMAPPendingFetchesTable, externalIMAPFolderSnapshotsTable} {
				count(a, "SELECT COUNT(*) FROM "+table, 0)
				exec("DROP TABLE " + table)
			}
			exec("DROP TABLE allowed_senders")
			dst := restore()
			for _, table := range []string{externalIMAPPendingFetchesTable, externalIMAPFolderSnapshotsTable, externalAllowedSendersTable} {
				count(dst, "SELECT COUNT(*) FROM "+table, 0)
			}
			for range 2 {
				if err := initializeExternalSchema(ctx, a.db, driver); err != nil {
					t.Fatal("restart:", err)
				}
			}
			account := insertExternalIMAPPendingTestAccount(t, a, "pending", "u", "a")
			other := insertExternalIMAPPendingTestAccount(t, a, "other", "u", "b")
			const validity = 4294967295
			folder := externalIMAPRemoteFolder{Name: "Archive", UIDValidity: validity}
			a.saveExternalIMAPFolderSnapshot(ctx, account.ID, []externalIMAPRemoteFolder{{Name: "Old"}})
			a.saveExternalIMAPFolderSnapshot(ctx, account.ID, []externalIMAPRemoteFolder{folder})
			if got, stamp, ok := a.loadExternalIMAPFolderSnapshot(ctx, account.ID); !ok || len(got) != 1 || got[0].UIDValidity != validity || !stamp.Equal(base) {
				t.Fatalf("folder snapshot=%v time=%v exists=%v", got, stamp, ok)
			}
			const uid = 4294967294
			client := &externalIMAPPendingTestClient{
				items:       []externalIMAPRemoteMessage{{UID: uid, UIDValidity: validity, Folder: folder.Name}},
				raw:         map[uint32][]byte{uid: []byte("From: sender@example.test\r\nTo: receiver@example.test\r\nSubject: retry\r\nMessage-ID: <retry@example.test>\r\n\r\nbody")},
				rawFailures: 1,
				uidValidity: validity,
			}
			sync := func(wantImported, wantFailed int) {
				t.Helper()
				imported, skipped, failed, err := a.syncExternalIMAPFolder(ctx, account, client, folder)
				if imported != wantImported || skipped != 0 || failed != wantFailed || err != nil {
					var pendingError string
					_ = a.db.QueryRowContext(ctx, "SELECT last_error FROM external_imap_pending_fetches WHERE account_id=?", account.ID).Scan(&pendingError)
					t.Fatalf("sync imported=%d skipped=%d failed=%d err=%v pending=%q, want %d/0/%d", imported, skipped, failed, err, pendingError, wantImported, wantFailed)
				}
			}
			sync(0, 1)
			count(a, "SELECT COUNT(*) FROM external_imap_pending_fetches WHERE attempts=1 AND uid=4294967294", 1)
			count(a, "SELECT COUNT(*) FROM external_imap_folder_states WHERE last_uid=4294967294", 1)
			sync(0, 0) // Exact same cursor and timestamp.
			state, err := a.loadExternalIMAPFolderState(ctx, account.ID, folder.Name)
			if err != nil {
				t.Fatal(err)
			}
			stamp := base.Format(time.RFC3339Nano)
			if err := a.saveExternalIMAPFolderState(ctx, account.ID, folder.Name, state.LocalFolderID, validity, uid-1, stamp); !errors.Is(err, errExternalIMAPUIDChanged) {
				t.Fatalf("stale cursor write: %v", err)
			}
			// Old variable-width UTC timestamps must still respect the retry boundary.
			exec("UPDATE external_imap_pending_fetches SET next_attempt_at=? WHERE account_id=?", base.Add(5*time.Minute).Format(time.RFC3339Nano), account.ID)
			exec("INSERT INTO allowed_senders(id,user_id,mailbox_id,email,created_at,updated_at) VALUES ('scoped','u','a','scoped@example.test','',''),('global','u','','global@example.test','','')")
			dst = restore()
			count(dst, "SELECT COUNT(*) FROM external_imap_pending_fetches", 1)
			count(dst, "SELECT COUNT(*) FROM external_imap_folder_snapshots", 1)
			count(dst, "SELECT COUNT(*) FROM allowed_senders", 2)
			a.setNow(func() time.Time { return base.Add(5*time.Minute - time.Nanosecond) })
			sync(0, 0)
			a.setNow(func() time.Time { return base.Add(5 * time.Minute) })
			sync(1, 0)
			sync(0, 0)
			count(a, "SELECT COUNT(*) FROM external_imap_pending_fetches", 0)
			count(a, "SELECT COUNT(*) FROM external_imap_messages WHERE uid=4294967294 AND local_message_id<>''", 1)
			seedExternalIMAPPendingRow(t, a, account.ID, validity, 1, base)
			seedExternalIMAPPendingRow(t, a, other.ID, validity, 2, base)
			cleanup, err := a.deleteMailboxRecord(ctx, "a", "u")
			if err != nil {
				t.Fatal("delete mailbox:", err)
			}
			cleanup()
			count(a, "SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id='pending'", 0)
			count(a, "SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id='other'", 1)
			count(a, "SELECT COUNT(*) FROM allowed_senders WHERE id='scoped'", 0)
			count(a, "SELECT COUNT(*) FROM allowed_senders WHERE id='global'", 1)
			cleanup, err = a.purgeUserMailDataRecord(ctx, "u")
			if err != nil {
				t.Fatal("delete user:", err)
			}
			cleanup()
			count(a, "SELECT COUNT(*) FROM external_imap_pending_fetches", 0)
			count(a, "SELECT COUNT(*) FROM external_imap_folder_snapshots", 0)
			count(a, "SELECT COUNT(*) FROM allowed_senders", 0)
		})
	}
}
