package app

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const testMigrationName = "external_schema_v1_postgres"

func seedExternalSchemaHistory(tb testing.TB, a *App) {
	tb.Helper()
	_, err := a.db.Exec(`CREATE TEMP TABLE schema_migrations(version INTEGER PRIMARY KEY,name TEXT NOT NULL,applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP);
 INSERT INTO schema_migrations(version,name) VALUES
 (1,'external_schema_v1_postgres'),
 (2,'external_schema_v2_linuxdo_sso'),
 (3,'external_schema_v3_registration_invites'),
 (4,'external_schema_v4_telegram_notifications'),
 (5,'external_schema_v5_login_rate_limits'),
 (6,'external_schema_v6_queue_leases'),
 (7,'external_schema_v7_message_threads'),
 (8,'external_schema_v8_mailbox_quota'),
 (9,'external_schema_v9_invite_groups_mailbox_rate'),
 (10,'external_schema_v10_session_indexes_totp_replay'),
 (11,'external_schema_v11_smtp_rate_recipients'),
 (12,'external_schema_v12_domain_collection'),
 (13,'external_schema_v13_invite_list_index'),
 (14,'external_schema_v14_sync_run_retention_index')`)
	if err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkExternalSchemaHistory(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedExternalSchemaHistory(b, a)
	*counts = adminSQLCounts{}
	for b.Loop() {
		if err := validateExternalSchema(b.Context(), a.db, externalSchemaTables, testMigrationName); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestExternalSchemaHistory(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	seedExternalSchemaHistory(t, a)
	check := func(want bool) {
		t.Helper()
		*counts = adminSQLCounts{}
		err := validateExternalSchema(ctx, a.db, externalSchemaTables, testMigrationName)
		if (err == nil) != want || counts.reads != 1 || counts.writes != 0 {
			t.Fatalf("wantValid=%t err=%v counts=%+v", want, err, counts)
		}
	}
	check(true)
	for v := 1; v <= externalSchemaVersion; v++ {
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec("UPDATE schema_migrations SET name='wrong' WHERE version=?", v); err != nil {
			t.Fatal(err)
		}
		if err := validateExternalSchema(ctx, tx, externalSchemaTables, testMigrationName); err == nil {
			t.Fatalf("accepted wrong v%d marker", v)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	for _, change := range []string{"INSERT INTO schema_migrations(version,name) VALUES(15,'newer')", "DELETE FROM schema_migrations WHERE version>=14", "INSERT INTO schema_migrations(version,name) VALUES(0,'older')", "DELETE FROM schema_migrations"} {
		if _, err := a.db.Exec(change); err != nil {
			t.Fatal(err)
		}
		check(false)
	}
	for _, first := range []string{testMigrationName, "external_schema_v1_mysql"} {
		if _, err := a.db.Exec("DELETE FROM schema_migrations"); err != nil {
			t.Fatal(err)
		}
		*counts = adminSQLCounts{}
		if err := recordExternalSchemaHistory(ctx, a.db, first); err != nil || counts.writes != 1 {
			t.Fatal(err, counts)
		}
		if err := validateExternalSchema(ctx, a.db, externalSchemaTables, first); err != nil {
			t.Fatal(err)
		}
		check(first == testMigrationName)
	}
	if err := validateExternalSchema(ctx, a.db, externalSchemaTables[1:], "external_schema_v1_mysql"); err == nil {
		t.Fatal("accepted incomplete set of tables")
	}
}

// Count actual pgx operations without recording SQL or bound values.
type schemaQueryCounter int

func (c *schemaQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	(*c)++
	return ctx
}
func (*schemaQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func isolatedPostgresSchema(tb testing.TB) (*sql.Conn, *schemaQueryCounter) {
	tb.Helper()
	dsn := os.Getenv("BLUE_MAIL_TEST_SCHEMA_POSTGRES_DSN")
	if dsn == "" {
		tb.Skip("isolated PostgreSQL DSN not configured")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		tb.Fatal("invalid PostgreSQL test configuration")
	}
	var count schemaQueryCounter
	cfg.Tracer = &count
	db := sql.OpenDB(rebindingConnector{inner: stdlib.GetConnector(*cfg)})
	tb.Cleanup(func() { db.Close() })
	ctx := tb.Context()
	conn, err := db.Conn(ctx)
	if err != nil {
		tb.Fatal("cannot connect to PostgreSQL test database")
	}
	tb.Cleanup(func() { conn.Close() })
	name := pgx.Identifier{newID("test_schema")}.Sanitize()
	if _, err := conn.ExecContext(ctx, "CREATE SCHEMA "+name); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if _, err := conn.ExecContext(context.Background(), "DROP SCHEMA "+name+" CASCADE"); err != nil {
			tb.Error(err)
		}
	})
	if _, err := conn.ExecContext(ctx, "SET search_path TO "+name); err != nil {
		tb.Fatal(err)
	}
	if err := initializeExternalSchemaOnConn(ctx, conn, databaseDriverPostgres, true); err != nil {
		tb.Fatal(err)
	}
	count = 0
	return conn, &count
}

func BenchmarkExternalSchemaPostgresRestart(b *testing.B) {
	conn, count := isolatedPostgresSchema(b)
	for b.Loop() {
		if err := initializeExternalSchemaOnConn(b.Context(), conn, databaseDriverPostgres, false); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(*count)/float64(b.N), "statements/op")
}

func TestExternalSchemaCurrentMigrationDispatch(t *testing.T) {
	a, counts := countedAdminApp(t)
	seedExternalSchemaHistory(t, a)
	ctx := t.Context()
	conn, err := a.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, driver := range []string{databaseDriverMySQL, databaseDriverPostgres} {
		*counts = adminSQLCounts{}
		if err := applyExternalSchemaMigrations(ctx, conn, driver, externalSchemaTables, testMigrationName); err != nil || counts.reads != 1 || counts.writes != 0 {
			t.Fatal(driver, counts, err)
		}
	}
}

func TestExternalSchemaPostgresRestart(t *testing.T) {
	conn, count := isolatedPostgresSchema(t)
	ctx := t.Context()
	restart := func() error { return initializeExternalSchemaOnConn(ctx, conn, databaseDriverPostgres, false) }
	if err := restart(); err != nil || *count > 8 {
		t.Fatal(err, *count)
	}
	exec := func(stmt string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	// A real upgrade still applies the missing migration and repairs the
	// unversioned indexes, even when most versions are already present.
	exec("DELETE FROM schema_migrations WHERE version=14")
	exec("DROP INDEX idx_external_imap_sync_runs_started")
	exec("DROP INDEX idx_login_challenges_user")
	exec("DROP INDEX idx_domain_collections_target")
	if err := restart(); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND indexname IN ('idx_external_imap_sync_runs_started','idx_login_challenges_user','idx_domain_collections_target')").Scan(&n); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	exec("UPDATE schema_migrations SET name='wrong' WHERE version=8")
	if err := restart(); err == nil {
		t.Fatal("invalid migration accepted")
	}
	exec("UPDATE schema_migrations SET name='external_schema_v8_mailbox_quota' WHERE version=8")
	exec("CREATE TABLE unexpected(id int)")
	if err := restart(); err == nil {
		t.Fatal("extra table accepted")
	}
	exec("DROP TABLE unexpected")
	if err := restart(); err != nil {
		t.Fatal(err)
	}
}

func TestIncompleteMySQLFreshSchemaRequiresEmptyTables(t *testing.T) {
	// Run the cleanup preflight with real tables and a pinned connection. The
	// catalog list comes from the caller, just as it does under the schema lock.
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(query string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool, tables ...string) {
		t.Helper()
		got, err := incompleteMySQLFreshSchema(ctx, conn, tables)
		if err != nil || got != want {
			t.Fatalf("tables=%v cleanup=%t want=%t err=%v", tables, got, want, err)
		}
	}
	exec("CREATE TABLE users(id INTEGER PRIMARY KEY)")
	check(false, "users")
	exec("CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY)")
	check(true, "schema_migrations")
	check(true, "schema_migrations", "users")
	check(false, "schema_migrations", "unrelated", "users")
	exec("INSERT INTO users VALUES(1)")
	check(false, "schema_migrations", "users")
	exec("DELETE FROM users; INSERT INTO schema_migrations VALUES(1)")
	check(false, "schema_migrations", "users")
	exec("DELETE FROM schema_migrations; DROP TABLE users")
	if ok, err := incompleteMySQLFreshSchema(ctx, conn, []string{"schema_migrations", "users"}); ok || err == nil {
		t.Fatal("catalog change must stop cleanup", err)
	}
}

// Run only against an explicitly configured test server, and never use the
// caller's default database as a migration target.
func isolatedMySQLSchema(tb testing.TB) *sql.Conn {
	tb.Helper()
	dsn := os.Getenv("BLUE_MAIL_TEST_SCHEMA_MYSQL_DSN")
	if dsn == "" {
		tb.Skip("isolated MySQL DSN not configured")
	}
	ctx := tb.Context()
	db, err := openDatabase(ctx, Config{DBDriver: databaseDriverMySQL, DBDSN: dsn})
	if err != nil {
		tb.Fatal("cannot connect to MySQL test database")
	}
	tb.Cleanup(func() { db.Close() })
	conn, err := db.Conn(ctx)
	if err != nil {
		tb.Fatal("cannot get MySQL test connection")
	}
	tb.Cleanup(func() { conn.Close() })
	name := "`" + newID("test_schema") + "`"
	if _, err := conn.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if _, err := conn.ExecContext(context.Background(), "DROP DATABASE "+name); err != nil {
			tb.Error(err)
		}
	})
	if _, err := conn.ExecContext(ctx, "USE "+name); err != nil {
		tb.Fatal(err)
	}
	if err := initializeExternalSchemaOnConn(ctx, conn, databaseDriverMySQL, true); err != nil {
		tb.Fatal(err)
	}
	return conn
}

func BenchmarkExternalSchemaMySQLRestart(b *testing.B) {
	conn := isolatedMySQLSchema(b)
	// SESSION counters include the SHOW itself. Count the failed duplicate
	// ALTERs and CREATEs too, which take metadata locks even on a current DB.
	counter := func(name string) int {
		var key string
		var n int
		if err := conn.QueryRowContext(b.Context(), "SHOW SESSION STATUS LIKE '"+name+"'").Scan(&key, &n); err != nil {
			b.Fatal(err)
		}
		return n
	}
	alters, creates, queries := counter("Com_alter_table"), counter("Com_create_index"), counter("Questions")
	for b.Loop() {
		if err := initializeExternalSchemaOnConn(b.Context(), conn, databaseDriverMySQL, false); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counter("Questions")-queries-1)/float64(b.N), "statements/op")
	b.ReportMetric(float64(counter("Com_alter_table")-alters+counter("Com_create_index")-creates)/float64(b.N), "index-or-alter/op")
}

func TestExternalSchemaMySQLRestart(t *testing.T) {
	conn := isolatedMySQLSchema(t)
	ctx := t.Context()
	restart := func() {
		t.Helper()
		if err := initializeExternalSchemaOnConn(ctx, conn, databaseDriverMySQL, false); err != nil {
			t.Fatal(err)
		}
	}
	check := func() {
		t.Helper()
		var n int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='mailbox_push_requests' AND ((index_name='idx_mailbox_push_one_pending' AND non_unique=0 AND column_name='pending_mailbox_id') OR index_name='idx_mailbox_push_recipient')`).Scan(&n); err != nil || n != 4 {
			t.Fatal(n, err)
		}
	}
	check()
	for _, stmt := range []string{
		"ALTER TABLE mailbox_push_requests DROP INDEX idx_mailbox_push_one_pending, DROP COLUMN pending_mailbox_id",
		"ALTER TABLE mailbox_push_requests ADD INDEX test_recipient_fk(to_user_id), DROP INDEX idx_mailbox_push_recipient",
		"DROP TABLE mailbox_push_requests",
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
		restart()
		check()
	}
	restart()
	check()
}

func TestExternalSchemaSnapshotFolderIndex(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			var conn *sql.Conn
			var catalog, drop string
			if driver == databaseDriverPostgres {
				conn, _ = isolatedPostgresSchema(t)
				catalog = `SELECT COUNT(*) FROM pg_indexes WHERE schemaname=current_schema() AND tablename='external_imap_folder_states' AND indexname='idx_external_imap_folder_local'`
				drop = "DROP INDEX idx_external_imap_folder_local"
			} else {
				conn = isolatedMySQLSchema(t)
				catalog = `SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='external_imap_folder_states' AND index_name='idx_external_imap_folder_local' AND column_name='local_folder_id' AND seq_in_index=1`
				drop = "DROP INDEX idx_external_imap_folder_local ON external_imap_folder_states"
			}
			ctx := t.Context()
			check := func() {
				t.Helper()
				var count int
				if err := conn.QueryRowContext(ctx, catalog).Scan(&count); err != nil || count != 1 {
					t.Fatalf("folder index count = %d, err = %v", count, err)
				}
			}
			check()
			if _, err := conn.ExecContext(ctx, drop); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := initializeExternalSchemaOnConn(ctx, conn, driver, false); err != nil {
					t.Fatal(err)
				}
				check()
			}
		})
	}
}

// Reproduce the correlated ownership check used by collectBackupMessages.
// The test uses the real schema and many unmatched local folder IDs.
func BenchmarkNativeSnapshotFolderLookup(b *testing.B) {
	conn := isolatedMySQLSchema(b)
	ctx := b.Context()
	for _, q := range []string{
		"INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES ('u','u@example.test','test','user','','','')",
		"INSERT INTO domains(id,name,status,dkim_selector,dkim_public_key,dkim_private_key,created_at,updated_at) VALUES('d','example.test','active','','','','','')",
		"INSERT INTO mailboxes(id,domain_id,user_id,local_part,address,display_name,password_hash,created_at,updated_at) VALUES('mb','d','u','u','u@example.test','','','','')",
		"INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,created_at,updated_at) VALUES('a','u','mb','test','example.test',993,'tls','u','','','')",
		"INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,created_at,updated_at) WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<1000) SELECT 'a',n,CONCAT('remote',n),'','' FROM seq",
		"INSERT INTO folders(id,mailbox_id,name,role,created_at) WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<1000) SELECT CONCAT('local',n),'mb',n,'custom','' FROM seq",
		"UPDATE external_imap_folder_states SET local_folder_id='local1' WHERE remote_folder='1'",
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			b.Fatal(err)
		}
	}
	for _, name := range []string{"indexed", "without_index"} {
		b.Run(name, func(b *testing.B) {
			if name == "without_index" {
				if _, err := conn.ExecContext(ctx, "DROP INDEX idx_external_imap_folder_local ON external_imap_folder_states"); err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() {
					if _, err := conn.ExecContext(ctx, "CREATE INDEX "+externalIMAPLocalFolderIndex); err != nil {
						b.Error(err)
					}
				})
			}
			for b.Loop() {
				var matched int
				if err := conn.QueryRowContext(b.Context(), "SELECT SUM(CASE WHEN EXISTS (SELECT 1 FROM external_imap_folder_states efs WHERE efs.local_folder_id=f.id) THEN 1 ELSE 0 END) FROM folders f").Scan(&matched); err != nil || matched != 1 {
					b.Fatal(matched, err)
				}
			}
		})
	}
}
