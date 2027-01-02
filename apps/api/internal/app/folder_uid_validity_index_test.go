package app

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

func seedFolderValidityHistory(tb testing.TB, a *App, count int) int64 {
	tb.Helper()
	var mailboxID string
	if err := a.db.QueryRow(`SELECT id FROM mailboxes ORDER BY created_at LIMIT 1`).Scan(&mailboxID); err != nil {
		tb.Fatal(err)
	}
	tx, err := a.db.Begin()
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO folders(id,mailbox_id,name,role,uid_validity,created_at) VALUES(?,?,?,'custom',?,'')`)
	if err != nil {
		tb.Fatal(err)
	}
	defer stmt.Close()
	for i := range count {
		id := fmt.Sprintf("validity-%d", i)
		if _, err := stmt.Exec(id, mailboxID, id, int64(3000000000+i)); err != nil {
			tb.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	return int64(3000000000 + count - 1)
}

func TestFolderUIDValidityIndexRepairsAndKeepsHighWater(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	highest := seedFolderValidityHistory(t, a, 2000)
	plan := func() string {
		t.Helper()
		rows, err := a.db.Query(`EXPLAIN QUERY PLAN SELECT COALESCE(MAX(uid_validity),0)+1 FROM folders`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(details, "; ")
	}
	if got := plan(); !strings.Contains(got, "USING COVERING INDEX idx_folders_uid_validity") {
		t.Fatalf("new database does not index the maximum: %s", got)
	}
	if _, err := a.db.Exec(`DROP INDEX idx_folders_uid_validity`); err != nil {
		t.Fatal(err)
	}
	t.Logf("without index: %s", plan())
	for range 2 {
		if err := a.migrateIMAPMetadata(t.Context()); err != nil {
			t.Fatal(err)
		}
		var saved int64
		if err := a.db.QueryRow(`SELECT CAST(value AS INTEGER) FROM system_settings WHERE key='imap.uid_validity'`).Scan(&saved); err != nil || saved != highest+1 {
			t.Fatalf("migration high water=%d want=%d err=%v", saved, highest+1, err)
		}
		if got := plan(); !strings.Contains(got, "USING COVERING INDEX idx_folders_uid_validity") {
			t.Fatalf("repaired database does not index the maximum: %s", got)
		} else {
			t.Logf("after migration: %s", got)
		}
	}
	for _, want := range []int64{highest + 2, highest + 3} {
		if got, err := a.folderUIDValidity(t.Context(), a.db); err != nil || got != want {
			t.Fatalf("validity=%d want=%d err=%v", got, want, err)
		}
	}
}

func TestExternalFolderUIDValidityIndexRepair(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			var conn *sql.Conn
			var catalog, drop string
			if driver == databaseDriverPostgres {
				conn, _ = isolatedPostgresSchema(t)
				catalog = `SELECT COUNT(*) FROM pg_indexes WHERE schemaname=current_schema() AND tablename='folders' AND indexname='idx_folders_uid_validity'`
				drop = "DROP INDEX idx_folders_uid_validity"
			} else {
				conn = isolatedMySQLSchema(t)
				catalog = `SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='folders' AND index_name='idx_folders_uid_validity' AND column_name='uid_validity' AND seq_in_index=1`
				drop = "DROP INDEX idx_folders_uid_validity ON folders"
			}
			check := func() {
				t.Helper()
				var count int
				if err := conn.QueryRowContext(t.Context(), catalog).Scan(&count); err != nil || count != 1 {
					t.Fatalf("UIDVALIDITY index count=%d err=%v", count, err)
				}
			}
			check()
			if _, err := conn.ExecContext(t.Context(), drop); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := initializeExternalSchemaOnConn(t.Context(), conn, driver, false); err != nil {
					t.Fatal(err)
				}
				check()
			}
		})
	}
}

func BenchmarkFolderUIDValidityAllocation(b *testing.B) {
	a := benchNewApp(b)
	stopTestWorkers(a)
	seedFolderValidityHistory(b, a, 20000)
	for _, indexed := range []bool{false, true} {
		b.Run(fmt.Sprintf("indexed=%t", indexed), func(b *testing.B) {
			if _, err := a.db.Exec(`DROP INDEX IF EXISTS idx_folders_uid_validity`); err != nil {
				b.Fatal(err)
			}
			if indexed {
				if _, err := a.db.Exec("CREATE INDEX " + folderUIDValidityIndex); err != nil {
					b.Fatal(err)
				}
			}
			// Mailbox creation allocates inside its caller's transaction. Keep
			// per-call filesystem synchronization out of this query benchmark.
			tx, err := a.db.BeginTx(b.Context(), nil)
			if err != nil {
				b.Fatal(err)
			}
			defer tx.Rollback()
			b.ReportAllocs()
			for b.Loop() {
				if _, err := a.folderUIDValidity(b.Context(), tx); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
