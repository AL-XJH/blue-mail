package app

import (
	"database/sql"
	"os"
	"path/filepath"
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

	if target := os.Getenv("BLUE_MAIL_TEST_SNAPSHOT_POSTGRES_EMPTY_TARGET_DSN"); target != "" {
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

func beginMySQLSnapshotLockTest(tb testing.TB) (*sql.Tx, nativedb.Header) {
	tb.Helper()
	ctx := tb.Context()
	conn := isolatedMySQLSchema(tb)
	header, err := nativeSchemaHeader(ctx, conn, databaseDriverMySQL)
	if err != nil {
		tb.Fatal(err)
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = tx.Rollback() })
	return tx, header
}

func mysqlSnapshotStatementCount(tb testing.TB, tx *sql.Tx) int {
	tb.Helper()
	var variable string
	var count int
	if err := tx.QueryRowContext(tb.Context(), "SHOW SESSION STATUS LIKE 'Questions'").Scan(&variable, &count); err != nil {
		tb.Fatal(err)
	}
	return count
}

func BenchmarkMySQLNativeSnapshotLocks(b *testing.B) {
	tx, header := beginMySQLSnapshotLockTest(b)
	start := mysqlSnapshotStatementCount(b, tx)
	for b.Loop() {
		if err := lockNativeBackupTables(b.Context(), tx, header); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(mysqlSnapshotStatementCount(b, tx)-start-1)/float64(b.N), "statements/op")
}

func TestMySQLNativeSnapshotLocks(t *testing.T) {
	tx, header := beginMySQLSnapshotLockTest(t)
	ctx := t.Context()
	start := mysqlSnapshotStatementCount(t, tx)
	if err := lockNativeBackupTables(ctx, tx, header); err != nil {
		t.Fatal(err)
	}
	statements := mysqlSnapshotStatementCount(t, tx) - start - 1
	var locks int
	query := `SELECT COUNT(DISTINCT object_name) FROM performance_schema.metadata_locks
	 WHERE owner_thread_id=PS_CURRENT_THREAD_ID() AND object_type='TABLE' AND object_schema=DATABASE()
	 AND lock_status='GRANTED' AND lock_type='SHARED_READ' AND lock_duration='TRANSACTION'`
	if err := tx.QueryRowContext(ctx, query).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != len(header.Tables) || statements != 1 {
		t.Fatalf("tables=%d locks=%d statements=%d", len(header.Tables), locks, statements)
	}
	// The optimizer must resolve every branch even though all result sets are empty.
	header.Tables = append(header.Tables, nativedb.Table{Name: "absent_table"})
	if err := lockNativeBackupTables(ctx, tx, header); err != errNativeDatabaseBackup {
		t.Fatalf("missing table: %v", err)
	}
}
