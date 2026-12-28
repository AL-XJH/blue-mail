package app

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"
)

func TestMySQLFolderUIDValidity(t *testing.T) {
	cfg := Config{DBDriver: databaseDriverMySQL, DBDSN: os.Getenv("BLUE_MAIL_TEST_SCHEMA_MYSQL_DSN")}
	if cfg.DBDSN == "" {
		t.Skip("isolated MySQL DSN not configured")
	}
	ctx := t.Context()
	db, err := openDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Keep the temporary tables visible to both allocation entry points.
	db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		"CREATE TEMPORARY TABLE folders(uid_validity BIGINT NOT NULL) ENGINE=InnoDB",
		"CREATE TEMPORARY TABLE system_settings(`key` VARCHAR(255) PRIMARY KEY,value LONGTEXT NOT NULL,updated_at VARCHAR(35) NOT NULL) ENGINE=InnoDB",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	a := newAppWithConfigOnly(cfg)
	a.setNow(func() time.Time { return time.Unix(10, 0) })
	allocate := func(want int64, commit bool) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if got, err := a.folderUIDValidity(ctx, tx); err != nil || got != want {
			t.Fatalf("allocated %d, want %d: %v", got, want, err)
		}
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	assertSetting := func(want sql.NullInt64) {
		t.Helper()
		var got sql.NullInt64
		err := db.QueryRowContext(ctx, "SELECT MAX(CAST(value AS SIGNED)) FROM system_settings WHERE `key`='imap.uid_validity'").Scan(&got)
		if err != nil || got != want {
			t.Fatalf("stored %+v, want %+v: %v", got, want, err)
		}
	}
	allocate(10, false)
	assertSetting(sql.NullInt64{})
	allocate(10, true)
	if _, err := db.ExecContext(ctx, "INSERT INTO folders VALUES(3000000000)"); err != nil {
		t.Fatal(err)
	}
	allocate(3000000001, true)
	allocate(3000000002, false)
	assertSetting(sql.NullInt64{Int64: 3000000001, Valid: true})
	if _, err := db.ExecContext(ctx, "DELETE FROM folders"); err != nil {
		t.Fatal(err)
	}
	if got, err := a.folderUIDValidity(ctx, db); err != nil || got != 3000000002 {
		t.Fatalf("pooled allocation returned %d: %v", got, err)
	}
	assertSetting(sql.NullInt64{Int64: 3000000002, Valid: true})
}

func TestMySQLFolderUIDValidityDoesNotLockFolderInserts(t *testing.T) {
	dsn := os.Getenv("BLUE_MAIL_TEST_SCHEMA_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated MySQL DSN not configured")
	}
	ctx := t.Context()
	cfg := Config{DBDriver: databaseDriverMySQL, DBDSN: dsn}
	db, err := openDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Use a private schema visible to two connections, without touching the
	// configured default schema.
	schema := "`" + newID("test_uid_validity") + "`"
	mustExec := func(db dbExecutor, query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(db, "CREATE DATABASE "+schema)
	defer func() {
		if _, err := db.ExecContext(context.Background(), "DROP DATABASE "+schema); err != nil {
			t.Error(err)
		}
	}()
	mustExec(db, "CREATE TABLE "+schema+".folders(uid_validity BIGINT NOT NULL) ENGINE=InnoDB")
	mustExec(db, "CREATE TABLE "+schema+".system_settings(`key` VARCHAR(255) PRIMARY KEY,value LONGTEXT NOT NULL,updated_at VARCHAR(35) NOT NULL) ENGINE=InnoDB")
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	mustExec(conn, "USE "+schema)
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	a := newAppWithConfigOnly(cfg)
	a.setNow(func() time.Time { return time.Unix(10, 0) })
	if got, err := a.folderUIDValidity(ctx, tx); err != nil || got != 10 {
		t.Fatalf("initial allocation = %d, err = %v", got, err)
	}
	writer, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	mustExec(writer, "SET SESSION innodb_lock_wait_timeout=1")
	// The allocator still holds the counter row. Its high-water read must
	// leave the folders table available to concurrent inserts.
	started := time.Now()
	_, err = writer.ExecContext(ctx, "INSERT INTO "+schema+".folders VALUES(20)")
	t.Logf("concurrent insert elapsed %s", time.Since(started))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Allocate from a transaction whose read view predates an update to
	// the shared counter. The upsert must advance the current value.
	mustExec(writer, "USE "+schema)
	stale, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback()
	var seen int64
	if err := stale.QueryRowContext(ctx, "SELECT value FROM system_settings WHERE `key`='imap.uid_validity'").Scan(&seen); err != nil || seen != 10 {
		t.Fatalf("initial counter = %d, err = %v", seen, err)
	}
	fresh, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Rollback()
	if got, err := a.folderUIDValidity(ctx, fresh); err != nil || got != 21 {
		t.Fatalf("fresh allocation = %d, err = %v", got, err)
	}
	if err := fresh.Commit(); err != nil {
		t.Fatal(err)
	}
	if got, err := a.folderUIDValidity(ctx, stale); err != nil || got != 22 {
		t.Fatalf("allocation from stale snapshot = %d, err = %v", got, err)
	}
}
