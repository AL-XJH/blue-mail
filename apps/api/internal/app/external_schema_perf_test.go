package app

import (
	"testing"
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
