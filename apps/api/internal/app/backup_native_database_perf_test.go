package app

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blue-mail-api/internal/backup/nativedb"
)

// Exercise the export without relying on webmail or background workers. The
// source is a pre-initialized, isolated native database opened read-only.
func TestPostgresNativeSnapshotLocks(t *testing.T) {
	cfg := Config{DBDriver: databaseDriverPostgres, DBDSN: os.Getenv("BLUE_MAIL_TEST_SNAPSHOT_POSTGRES_DSN")}
	if cfg.DBDSN == "" {
		t.Skip("isolated pre-initialized PostgreSQL DSN not configured")
	}
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "snapshot.jsonl")
	cut, err := prepareNativeDatabaseCut(ctx, cfg, file, 1<<30)
	if err != nil {
		t.Fatal(err)
	}

	// Inspect a separate transaction before any row export can acquire
	// implicit locks and conceal a missing table in the explicit lock set.
	header, exported := cut.Header, cut.Rows
	if err := cut.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := openNativeBackupDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := lockNativeBackupTables(ctx, tx, header); err != nil {
		t.Fatal(err)
	}
	var locks int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT l.relation) FROM pg_locks l
 JOIN pg_class c ON c.oid=l.relation JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE l.pid=pg_backend_pid() AND l.granted AND l.mode='AccessShareLock'
 AND n.nspname=current_schema() AND c.relkind='r'`).Scan(&locks)
	if err != nil || locks != len(header.Tables) {
		t.Fatal(locks, err)
	}
	t.Logf("%d tables locked, %d rows exported", locks, exported)

	checkNativeSnapshotRestore(t, cfg, file, header, exported)
}

func TestMySQLNativeSnapshotExport(t *testing.T) {
	cfg := Config{DBDriver: databaseDriverMySQL, DBDSN: os.Getenv("BLUE_MAIL_TEST_SNAPSHOT_MYSQL_DSN")}
	if cfg.DBDSN == "" {
		t.Skip("isolated pre-initialized MySQL DSN not configured")
	}
	file := filepath.Join(t.TempDir(), "snapshot.jsonl")
	cut, err := prepareNativeDatabaseCut(t.Context(), cfg, file, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if err := cut.Close(); err != nil {
		t.Fatal(err)
	}
	checkNativeSnapshotRestore(t, cfg, file, cut.Header, cut.Rows)
}

func checkNativeSnapshotRestore(t *testing.T, cfg Config, file string, header nativedb.Header, exported int64) {
	t.Helper()
	ctx := t.Context()
	input, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	readHeader, n, err := nativedb.Read(ctx, input, nativedb.DefaultLimits(), nil, nil)
	if input.Close() != nil || err != nil || n != exported || jsonEncode(readHeader) != jsonEncode(header) {
		t.Fatalf("snapshot round trip: rows=%d want=%d err=%v", n, exported, err)
	}
	if target := os.Getenv("BLUE_MAIL_TEST_SNAPSHOT_" + strings.ToUpper(cfg.DBDriver) + "_EMPTY_TARGET_DSN"); target != "" {
		if target == cfg.DBDSN {
			t.Fatal("expected an isolated empty target")
		}
		cfg.DBDSN = target
		restored, rows, err := restoreNativeDatabaseRows(ctx, cfg, file, 1<<30)
		if err != nil || rows != exported || jsonEncode(header) != jsonEncode(restored) {
			t.Fatal(rows, err)
		}
		t.Logf("restored %d rows into an empty target", rows)
	}
}

func mysqlSnapshotLockFixture(tb testing.TB) (*sql.Tx, nativedb.Header) {
	tb.Helper()
	conn := isolatedMySQLSchema(tb)
	header, err := nativeSchemaHeader(tb.Context(), conn, databaseDriverMySQL)
	if err != nil {
		tb.Fatal(err)
	}
	// Start a new cut after reading the catalog so only explicit table reads
	// can account for transaction-duration locks in this schema.
	tx, err := conn.BeginTx(tb.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { tx.Rollback() })
	return tx, header
}

func mysqlSnapshotQuestions(tb testing.TB, tx *sql.Tx) int {
	tb.Helper()
	var key string
	var n int
	if err := tx.QueryRowContext(tb.Context(), "SHOW SESSION STATUS LIKE 'Questions'").Scan(&key, &n); err != nil {
		tb.Fatal(err)
	}
	return n
}

func BenchmarkMySQLNativeSnapshotLocks(b *testing.B) {
	tx, header := mysqlSnapshotLockFixture(b)
	start := mysqlSnapshotQuestions(b, tx)
	for b.Loop() {
		if err := lockNativeBackupTables(b.Context(), tx, header); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(mysqlSnapshotQuestions(b, tx)-start-1)/float64(b.N), "statements/op")
}

func TestMySQLNativeSnapshotLocks(t *testing.T) {
	tx, header := mysqlSnapshotLockFixture(t)
	ctx := t.Context()
	start := mysqlSnapshotQuestions(t, tx)
	if err := lockNativeBackupTables(ctx, tx, header); err != nil {
		t.Fatal(err)
	}
	statements := mysqlSnapshotQuestions(t, tx) - start - 1
	var locks int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT object_name) FROM performance_schema.metadata_locks
 WHERE owner_thread_id=PS_CURRENT_THREAD_ID() AND object_type='TABLE' AND object_schema=DATABASE()
 AND lock_status='GRANTED' AND lock_type='SHARED_READ' AND lock_duration='TRANSACTION'`).Scan(&locks)
	if err != nil || locks != len(header.Tables) || statements != 1 {
		t.Fatalf("tables=%d locks=%d statements=%d err=%v", len(header.Tables), locks, statements, err)
	}
	header.Tables[len(header.Tables)-1].Name = "absent_table"
	if err := lockNativeBackupTables(ctx, tx, header); err != errNativeDatabaseBackup {
		t.Fatalf("missing table: %v", err)
	}
}

// Use an isolated, populated source. Include the read-only transaction,
// catalog checks, encoding, file sync and close in each measurement.
func BenchmarkNativeSnapshotExport(b *testing.B) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		b.Run(driver, func(b *testing.B) {
			cfg := Config{DBDriver: driver, DBDSN: os.Getenv("BLUE_MAIL_TEST_SNAPSHOT_" + strings.ToUpper(driver) + "_DSN")}
			if cfg.DBDSN == "" {
				b.Skip("isolated snapshot source not configured")
			}
			file := filepath.Join(b.TempDir(), "snapshot.jsonl")
			var rows int64
			for b.Loop() {
				cut, err := prepareNativeDatabaseCut(b.Context(), cfg, file, 1<<30)
				if err != nil {
					b.Fatal(err)
				}
				rows = cut.Rows
				if err := cut.Close(); err != nil {
					b.Fatal(err)
				}
				if err := os.Remove(file); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(rows), "rows/op")
		})
	}
}
