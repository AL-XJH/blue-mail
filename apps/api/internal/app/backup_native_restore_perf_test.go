package app

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"testing"

	"blue-mail-api/internal/backup/nativedb"
)

func seedNativeForeignKeys(tb testing.TB, a *App, n int) []nativeForeignKey {
	tb.Helper()
	keys := make([]nativeForeignKey, n)
	for i := range keys {
		table := "child_" + strconv.Itoa(i)
		if _, err := a.db.Exec("CREATE TEMP TABLE " + table + "(owner TEXT,addr TEXT); INSERT INTO " + table + " SELECT id,email FROM users"); err != nil {
			tb.Fatal(err)
		}
		keys[i] = nativeForeignKey{Table: table, Parent: "users", Columns: []string{"owner", "addr"}, ParentColumns: []string{"id", "email"}}
	}
	return keys
}

func BenchmarkNativeForeignKeys(b *testing.B) {
	a, counts := countedAdminApp(b)
	keys := seedNativeForeignKeys(b, a, 48)
	ctx := b.Context()
	*counts = adminSQLCounts{}
	for b.Loop() {
		if err := validateNativeForeignKeys(ctx, a.db, databaseDriverPostgres, keys); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestNativeForeignKeyBatches(t *testing.T) {
	a, counts := countedAdminApp(t)
	keys := seedNativeForeignKeys(t, a, 33)
	ctx := t.Context()
	for _, driver := range []string{databaseDriverMySQL, databaseDriverPostgres} {
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		check := func(want error, reads int) {
			t.Helper()
			*counts = adminSQLCounts{}
			if err := validateNativeForeignKeys(ctx, tx, driver, keys); err != want || counts.reads != reads || counts.writes != 0 {
				t.Fatalf("driver=%s got %v counts=%+v", driver, err, counts)
			}
		}
		// Composite references with any NULL component are exempt. A mismatching
		// second component in the final partial batch must still be detected.
		if _, err := tx.ExecContext(ctx, "INSERT INTO child_16 VALUES(NULL,'unknown')"); err != nil {
			t.Fatal(err)
		}
		check(nil, 3)
		if _, err := tx.ExecContext(ctx, "UPDATE child_32 SET addr='wrong'"); err != nil {
			t.Fatal(err)
		}
		check(errNativeDatabaseBackup, 3)
		if _, err := tx.ExecContext(ctx, "UPDATE child_15 SET owner='missing'"); err != nil {
			t.Fatal(err)
		}
		check(errNativeDatabaseBackup, 1)
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := validateNativeForeignKeys(canceled, a.db, databaseDriverPostgres, keys); err != context.Canceled {
		t.Fatal(err)
	}
	keys[0].ParentColumns = nil
	if err := validateNativeForeignKeys(ctx, a.db, databaseDriverPostgres, keys); err != errNativeDatabaseBackup {
		t.Fatal(err)
	}
}

func TestNativeTargetEmptyBatches(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	keys := seedNativeForeignKeys(t, a, 17)
	tables := []nativedb.Table{{Name: "schema_migrations"}}
	for _, key := range keys {
		if _, err := a.db.Exec("DELETE FROM " + key.Table); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, nativedb.Table{Name: key.Table})
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	*counts = adminSQLCounts{}
	if err := checkNativeTargetEmpty(ctx, tx, databaseDriverPostgres, tables); err != nil || counts.reads != 2 {
		t.Fatalf("empty target: %v %+v", err, counts)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO child_16 VALUES(NULL,NULL)"); err != nil {
		t.Fatal(err)
	}
	if err := checkNativeTargetEmpty(ctx, tx, databaseDriverMySQL, tables); err != errNativeTargetDatabase {
		t.Fatal(err)
	}
	if err := checkNativeTargetEmpty(ctx, tx, databaseDriverMySQL, []nativedb.Table{{Name: "missing"}}); err != errNativeTargetDatabase {
		t.Fatal(err)
	}
}

func nativeInsertFixture(tb testing.TB, driver string, duplicate bool) (nativedb.Header, []byte) {
	tb.Helper()
	columns := []nativedb.Column{{Name: "id", Type: "integer"}, {Name: "payload", Type: "text", Nullable: true}, {Name: "size", Type: "integer", Generated: true}}
	header := nativedb.Header{Version: 1, Driver: driver, Family: driver + ":8", SchemaVersion: 1, Tables: []nativedb.Table{{Name: "alpha", Columns: columns}, {Name: "beta", Columns: columns}}}
	var data bytes.Buffer
	writer, err := nativedb.NewWriter(&data, header, nativedb.DefaultLimits())
	if err != nil {
		tb.Fatal(err)
	}
	put := func(table string, id int, cell nativedb.Cell) {
		tb.Helper()
		if err := writer.Row(table, []nativedb.Cell{{Kind: "int", Data: strconv.Itoa(id)}, cell}); err != nil {
			tb.Fatal(err)
		}
	}
	for i := range 205 {
		put("alpha", i, nativedb.Cell{Kind: "null"})
	}
	put("beta", 0, nativedb.Cell{Kind: "text", Data: "'?,你好"})
	put("beta", 1, nativedb.Cell{Kind: "text", Data: strings.Repeat("x", nativeInsertBytes+1)})
	put("beta", 2, nativedb.Cell{Kind: "text", Data: "last"})
	id := 205
	if duplicate {
		id = 0
	}
	put("alpha", id, nativedb.Cell{Kind: "text", Data: "tail"})
	if err := writer.Close(); err != nil {
		tb.Fatal(err)
	}
	return header, data.Bytes()
}

func TestNativeInsertBatches(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	for _, table := range []string{"alpha", "beta"} {
		if _, err := a.db.Exec("CREATE TEMP TABLE " + table + " (id INTEGER PRIMARY KEY,payload TEXT,size INTEGER GENERATED ALWAYS AS (length(payload)))"); err != nil {
			t.Fatal(err)
		}
	}
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		for _, duplicate := range []bool{false, true} {
			header, data := nativeInsertFixture(t, driver, duplicate)
			tx, err := a.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			*counts = adminSQLCounts{}
			rows, err := insertNativeSnapshot(ctx, tx, bytes.NewReader(data), header, nativedb.DefaultLimits())
			// Three alpha batches, three beta batches separated by the oversized
			// row, then a final partial alpha batch that can fail on a duplicate.
			if counts.writes != 7 || (duplicate && err != errNativeTargetDatabase) || (!duplicate && (err != nil || rows != 209)) {
				t.Fatalf("driver=%s duplicate=%t rows=%d counts=%+v err=%v", driver, duplicate, rows, counts, err)
			}
			var n, size int
			var payload string
			if err := tx.QueryRow("SELECT (SELECT count(*) FROM alpha WHERE payload IS NULL),(SELECT size FROM beta WHERE id=1),(SELECT payload FROM beta WHERE id=0)").Scan(&n, &size, &payload); err != nil || n != 205 || size != nativeInsertBytes+1 || payload != "'?,你好" {
				t.Fatal(n, size, payload, err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := a.db.QueryRow("SELECT (SELECT count(*) FROM alpha)+(SELECT count(*) FROM beta)").Scan(&n); err != nil || n != 0 {
				t.Fatal(n, err)
			}
		}
	}
}
