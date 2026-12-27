package app

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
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
