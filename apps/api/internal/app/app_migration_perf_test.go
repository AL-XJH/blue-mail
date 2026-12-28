package app

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func sqliteDedupApp(tb testing.TB) *App {
	tb.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE send_queue(id TEXT PRIMARY KEY, mailbox_id TEXT NOT NULL, source TEXT NOT NULL, message_id TEXT NOT NULL, status TEXT NOT NULL, created_at TEXT NOT NULL);
 CREATE TABLE spam_interceptions(id TEXT PRIMARY KEY, message_id TEXT NOT NULL, reason TEXT NOT NULL)`); err != nil {
		tb.Fatal(err)
	}
	return &App{db: db}
}

func BenchmarkSQLiteDedupRestart(b *testing.B) {
	a := sqliteDedupApp(b)
	const seq = `WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<30000) `
	for _, stmt := range []string{
		seq + `INSERT INTO send_queue SELECT i,'mb','submission','msg-'||i,'delivered','' FROM seq`,
		seq + `INSERT INTO spam_interceptions SELECT i,'msg-'||i,'spam' FROM seq`,
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			b.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		migrate func() error
	}{
		{"queue", func() error { return a.migrateSendQueueMessageID(b.Context()) }},
		{"spam", func() error { return a.migrateSpamInterceptionUniqueness(b.Context()) }},
	} {
		if err := tc.migrate(); err != nil {
			b.Fatal(err)
		}
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				if err := tc.migrate(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestSQLiteSpamDedupMigration(t *testing.T) {
	a := sqliteDedupApp(t)
	if _, err := a.db.Exec(`INSERT INTO spam_interceptions VALUES ('first','m','s'),('later','m','s'),('other','m','t');
 CREATE TRIGGER restore_duplicate AFTER DELETE ON spam_interceptions BEGIN INSERT INTO spam_interceptions VALUES('replacement','m','s'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateSpamInterceptionUniqueness(t.Context()); !isUniqueViolation(err) {
		t.Fatalf("expected index failure, got %v", err)
	}
	var id string
	if err := a.db.QueryRow("SELECT id FROM spam_interceptions WHERE id='later'").Scan(&id); err != nil {
		t.Fatal("failed index creation did not roll back cleanup", err)
	}
	if _, err := a.db.Exec("DROP TRIGGER restore_duplicate"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrateSpamInterceptionUniqueness(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.db.QueryRow("SELECT group_concat(id, ',') FROM (SELECT id FROM spam_interceptions ORDER BY rowid)").Scan(&id); err != nil || id != "first,other" {
		t.Fatal(id, err)
	}
	if _, err := a.db.Exec("INSERT INTO spam_interceptions VALUES('new','m','s')"); !isUniqueViolation(err) {
		t.Fatalf("unique index missing: %v", err)
	}
}

// Use file-backed WAL and the production connection options. Count driver
// calls separately from WAL bytes so batching cannot hide write amplification.
func BenchmarkSQLiteSchemaMigration(b *testing.B) {
	for _, mode := range []string{"fresh", "restart"} {
		b.Run(mode, func(b *testing.B) {
			var walBytes int64
			var counts adminSQLCounts
			for b.Loop() {
				b.StopTimer()
				dir := b.TempDir()
				path := filepath.Join(dir, "schema.db")
				a := newAppWithConfigOnly(Config{DBDriver: databaseDriverSQLite, DBPath: path, DataDir: dir})
				base, err := sql.Open("sqlite", sqliteDSN(path))
				if err != nil {
					b.Fatal(err)
				}
				var calls adminSQLCounts
				a.db = sql.OpenDB(adminCountingConnector{base.Driver(), sqliteDSN(path), &calls})
				base.Close()
				a.db.SetMaxOpenConns(1)
				if err := a.configureSQLite(b.Context()); err != nil {
					b.Fatal(err)
				}
				if mode == "restart" {
					if err := a.migrate(b.Context()); err != nil {
						b.Fatal(err)
					}
					if _, err := a.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
						b.Fatal(err)
					}
				}
				calls = adminSQLCounts{}
				b.StartTimer()
				if err := a.migrate(b.Context()); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				info, err := os.Stat(path + "-wal")
				if err != nil {
					b.Fatal(err)
				}
				walBytes += info.Size()
				counts.reads += calls.reads
				counts.writes += calls.writes
				if err := a.db.Close(); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
			b.ReportMetric(float64(counts.reads)/float64(b.N), "queries/op")
			b.ReportMetric(float64(counts.writes)/float64(b.N), "execs/op")
			b.ReportMetric(float64(walBytes)/float64(b.N), "WAL-bytes/op")
		})
	}
}

func TestSQLiteSchemaBatchRollback(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	a := newAppWithConfigOnly(Config{DBDriver: databaseDriverSQLite})
	a.db = db
	// A legacy table missing a column causes a late CREATE INDEX to fail.
	if _, err := db.Exec("CREATE TABLE contacts(id TEXT PRIMARY KEY); INSERT INTO contacts VALUES('original')"); err != nil {
		t.Fatal(err)
	}
	if err := a.migrate(t.Context()); err == nil {
		t.Fatal("expected invalid contacts schema to abort migration")
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='users'").Scan(&n); err != nil || n != 0 {
		t.Fatal("partial schema survived", n, err)
	}
	if _, err := db.Exec("ALTER TABLE contacts ADD COLUMN user_id TEXT; ALTER TABLE contacts ADD COLUMN email TEXT"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.QueryRow("SELECT count(*) FROM contacts WHERE id='original'").Scan(&n); err != nil || n != 1 {
		t.Fatal("legacy row lost", n, err)
	}
}
