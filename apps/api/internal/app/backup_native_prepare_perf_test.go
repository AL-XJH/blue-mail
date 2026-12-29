package app

import (
	"database/sql"
	"strconv"
	"testing"

	"blue-mail-api/internal/backup"
)

func BenchmarkNativePreparedWork(b *testing.B) {
	a, counts := countedAdminApp(b)
	ctx := b.Context()
	*counts = adminSQLCounts{}
	for b.Loop() {
		if err := checkNativePreparedWork(ctx, a.db); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestNativePreparedWorkRejectsEachLiveSource(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	*counts = adminSQLCounts{}
	if err := checkNativePreparedWork(ctx, a.db); err != nil || counts.reads != 1 || counts.writes != 0 {
		t.Fatalf("clean check: %v, %+v", err, counts)
	}
	// Shadow one table at a time on the transaction connection to include
	// legacy token rows and test every independent reason to block activation.
	for _, tc := range []struct{ table, fields string }{
		{"system_settings", "'backup.queue.v1' AS key"},
		{"system_settings", "'backup.schedules.v1' AS key"},
		{"system_settings", "'backup.job.v1.a' AS key"},
		{"system_settings", "'backup.transfer.v1.b' AS key"},
		{"system_settings", "'backup.discovery.v1.c' AS key"},
		{"system_settings", "'backup.drive.oauth.v1.d' AS key"},
		{"sessions", "'session' AS id"}, {"login_challenges", "'challenge' AS id"},
		{"api_tokens", "0 AS disabled"}, {"api_tokens", "NULL AS disabled"},
		{"external_imap_accounts", "1 AS enabled"}, {"send_queue", "'queued' AS status"},
		{"scheduled_sends", "'sending' AS status"}, {"local_delivery_jobs", "'queued' AS status"},
		{"status_webhook_outbox", "NULL AS delivered_at,'' AS next_attempt_at"},
		{"telegram_notification_outbox", "NULL AS delivered_at,'' AS next_attempt_at"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			tx, err := a.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, "CREATE TEMP TABLE "+tc.table+" AS SELECT "+tc.fields); err != nil {
				t.Fatal(err)
			}
			if err := checkNativePreparedWork(ctx, tx); err != errNativeDatabaseBackup {
				t.Fatalf("accepted active work: %v", err)
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+tc.table); err != nil {
				t.Fatal(err)
			}
			if err := checkNativePreparedWork(ctx, tx); err != nil {
				t.Fatal(err)
			}
		})
	}
	if _, err := a.db.Exec("DROP TABLE telegram_notification_outbox"); err != nil {
		t.Fatal(err)
	}
	if err := checkNativePreparedWork(ctx, a.db); err != errNativeDatabaseBackup {
		t.Fatalf("missing table: %v", err)
	}
}

func seedNativeReferences(tb testing.TB, a *App, n int) OnlineBackupReport {
	tb.Helper()
	if _, err := a.db.Exec(`CREATE TEMP TABLE messages(id TEXT PRIMARY KEY,raw_path TEXT,folder_id TEXT);
 CREATE TEMP TABLE attachments(id TEXT PRIMARY KEY,message_id TEXT,storage_path TEXT,size_bytes INTEGER);
 CREATE TEMP TABLE external_imap_messages(local_message_id TEXT PRIMARY KEY);
 CREATE TEMP TABLE external_imap_folder_states(local_folder_id TEXT);
 WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<500)
 INSERT INTO external_imap_folder_states SELECT 'remote'||n FROM seq;
 INSERT INTO external_imap_messages VALUES('external');`); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<?)
 INSERT INTO messages SELECT 'm'||n,'/old/mail/cur/m'||n,'local' FROM seq`, n); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO attachments SELECT 'a'||id,id,'/old/data/attachments/'||id,7 FROM messages;
 INSERT INTO messages VALUES('external','','local'),('remote','','remote1')`); err != nil {
		tb.Fatal(err)
	}
	var report OnlineBackupReport
	report.Sources.Data, report.Sources.Mail = "/old/data", "/old/mail"
	for i := 1; i <= n; i++ {
		id := "m" + strconv.Itoa(i)
		msg := OnlineBackupFile{MessageID: id, Kind: "message"}
		msg.Destination = "mail/cur/" + id
		att := OnlineBackupFile{MessageID: id, Kind: "attachment", AttachmentID: "a" + id}
		att.Destination, att.Bytes = "data/attachments/"+id, 7
		report.Files = append(report.Files, msg, att)
	}
	return report
}

func BenchmarkNativeRestoreReferences(b *testing.B) {
	a, counts := countedAdminApp(b)
	report := seedNativeReferences(b, a, 1000)
	for _, name := range []string{"rewrite", "verify"} {
		b.Run(name, func(b *testing.B) {
			*counts = adminSQLCounts{}
			for b.Loop() {
				tx, err := a.db.BeginTx(b.Context(), nil)
				if err != nil {
					b.Fatal(err)
				}
				if err := mapNativeReferences(b.Context(), tx, report, "/new/data", "/new/mail", backup.DefaultLimits(), name == "verify", &NativeInstallationPlan{}); err != nil {
					tx.Rollback()
					b.Fatal(err)
				}
				if err := tx.Rollback(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
			b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
		})
		if name == "rewrite" {
			tx, err := a.db.BeginTx(b.Context(), nil)
			if err != nil {
				b.Fatal(err)
			}
			if err := mapNativeReferences(b.Context(), tx, report, "/new/data", "/new/mail", backup.DefaultLimits(), false, &NativeInstallationPlan{}); err != nil {
				tx.Rollback()
				b.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func TestNativeRestoreReferences(t *testing.T) {
	a, counts := countedAdminApp(t)
	report := seedNativeReferences(t, a, 135)
	ctx := t.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	check := func(prepared bool, limit int, want error, writes int) {
		t.Helper()
		limits := backup.DefaultLimits()
		limits.MaxEntries = limit
		*counts = adminSQLCounts{}
		err := mapNativeReferences(ctx, tx, report, "/new/data", "/new/mail", limits, prepared, &NativeInstallationPlan{})
		reads := 2 // attachment and message scans
		if prepared {
			reads++ // verify the saved Maildir override
		}
		if err != want || counts.writes != writes || (want == nil && counts.reads != reads) {
			t.Fatalf("prepared=%t error=%v SQL=%+v", prepared, err, counts)
		}
	}
	check(false, 135, nil, 7)
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM messages m JOIN attachments a ON a.message_id=m.id WHERE m.raw_path='/new/mail/cur/'||m.id AND a.storage_path='/new/data/attachments/'||m.id").Scan(&n); err != nil || n != 135 {
		t.Fatal(n, err)
	}
	check(true, 135, nil, 0)
	check(true, 134, errNativeDatabaseBackup, 0)
	if _, err := tx.Exec("UPDATE messages SET raw_path='/other' WHERE id='m135'"); err != nil {
		t.Fatal(err)
	}
	check(true, 135, errNativeDatabaseBackup, 0)
	if _, err := tx.Exec("UPDATE messages SET raw_path='/new/mail/cur/m135' WHERE id='m135'; DELETE FROM external_imap_folder_states WHERE local_folder_id='remote1'"); err != nil {
		t.Fatal(err)
	}
	check(true, 135, errNativeDatabaseBackup, 0)
}

func seedNativeQueue(tb testing.TB, a *App, n int) {
	tb.Helper()
	if _, err := a.db.Exec("CREATE TEMP TABLE send_queue(status TEXT)"); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?) INSERT INTO send_queue SELECT CASE i%6 WHEN 0 THEN 'queued' WHEN 1 THEN 'sending' WHEN 2 THEN 'pending' WHEN 3 THEN 'failed' WHEN 4 THEN 'delivered' ELSE 'canceled' END FROM seq", n); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkPauseNativeQueue(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedNativeQueue(b, a, 30000)
	*counts = adminSQLCounts{}
	for b.Loop() {
		tx, err := a.db.BeginTx(b.Context(), nil)
		if err != nil {
			b.Fatal(err)
		}
		statuses, err := pauseNativeWork(b.Context(), tx, "send_queue", []string{"queued", "sending", "pending", "failed"}, []string{"delivered", "canceled"}, "canceled", 20000)
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			b.Fatal(rollbackErr)
		}
		if err != nil || len(statuses) != 4 || statuses["queued"] != 5000 {
			b.Fatal(err, statuses)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
}

func TestPauseNativeQueueSingleUpdate(t *testing.T) {
	a, counts := countedAdminApp(t)
	seedNativeQueue(t, a, 60)
	ctx := t.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	active := []string{"queued", "sending", "failed", "pending"}
	pause := func(limit int, want error, writes int) map[string]int {
		t.Helper()
		*counts = adminSQLCounts{}
		statuses, err := pauseNativeWork(ctx, tx, "send_queue", active, []string{"canceled", "delivered"}, "canceled", limit)
		if err != want || counts.reads != 1 || counts.writes != writes {
			t.Fatal(err, *counts)
		}
		return statuses
	}
	pause(39, errNativeDatabaseBackup, 0)
	statuses := pause(40, nil, 1)
	for _, state := range active {
		if statuses[state] != 10 {
			t.Fatal(statuses)
		}
	}
	var canceled, delivered int
	if err := tx.QueryRow("SELECT COUNT(CASE WHEN status='canceled' THEN 1 END),COUNT(CASE WHEN status='delivered' THEN 1 END) FROM send_queue").Scan(&canceled, &delivered); err != nil || canceled != 50 || delivered != 10 {
		t.Fatal(canceled, delivered, err)
	}
	if len(pause(0, nil, 0)) != 0 {
		t.Fatal("repeated cancellation included terminal rows")
	}
	if _, err := tx.Exec("INSERT INTO send_queue VALUES('unknown'),('queued')"); err != nil {
		t.Fatal(err)
	}
	pause(100, errNativeDatabaseBackup, 0)
}

func TestNativePreparedWorkAllowsCanceledLocalDelivery(t *testing.T) {
	a := newTestApp(t)
	ctx := t.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE TEMP TABLE local_delivery_jobs AS SELECT 'canceled' AS status"); err != nil {
		t.Fatal(err)
	}
	if err := checkNativePreparedWork(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE local_delivery_jobs SET status='unknown'"); err != nil {
		t.Fatal(err)
	}
	if err := checkNativePreparedWork(ctx, tx); err != errNativeDatabaseBackup {
		t.Fatalf("accepted unknown status: %v", err)
	}
}

func BenchmarkDisableNativeRuntime(b *testing.B) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		b.Run(driver, func(b *testing.B) {
			var conn *sql.Conn
			if driver == databaseDriverPostgres {
				conn, _ = isolatedPostgresSchema(b)
			} else {
				conn = isolatedMySQLSchema(b)
			}
			ctx := b.Context()
			tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
			if err != nil {
				b.Fatal(err)
			}
			defer tx.Rollback()
			for b.Loop() {
				var plan NativeInstallationPlan
				if err := disableNativeRuntime(ctx, tx, driver, 100, &plan); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestDisableNativeRuntime(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, q := range []string{
		"CREATE TEMP TABLE sessions AS SELECT 1 AS id",
		"CREATE TEMP TABLE login_challenges AS SELECT 2 AS id",
		"CREATE TEMP TABLE api_tokens(disabled INTEGER)", "INSERT INTO api_tokens VALUES(0),(NULL),(1)",
		"CREATE TEMP TABLE external_imap_accounts AS SELECT 1 AS enabled",
		"CREATE TEMP TABLE status_webhook_outbox(delivered_at TEXT,next_attempt_at TEXT)",
		"INSERT INTO status_webhook_outbox VALUES(NULL,'now'),('sent','sent'),(NULL,'9999-12-31T23:59:59Z')",
		"CREATE TEMP TABLE telegram_notification_outbox AS SELECT NULL AS delivered_at,'now' AS next_attempt_at",
		"CREATE TEMP TABLE system_settings(key TEXT PRIMARY KEY)",
		"INSERT INTO system_settings VALUES('backup.queue.v1'),('backup.schedules.v1'),('backup.job.v1.a'),('backup.transfer.v1.b'),('backup.discovery.v1.c'),('backup.drive.oauth.v1.d'),('backup.native.restore.pending.v1'),('maildirRoot')",
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	var plan NativeInstallationPlan
	*counts = adminSQLCounts{}
	if err := disableNativeRuntime(ctx, tx, databaseDriverMySQL, 5, &plan); err != errNativeDatabaseBackup || counts.writes != 0 {
		t.Errorf("limit: error=%v counts=%+v", err, counts)
	}
	*counts = adminSQLCounts{}
	if err := disableNativeRuntime(ctx, tx, databaseDriverPostgres, 6, &plan); err != nil || counts.reads != 1 || counts.writes != 7 {
		t.Fatalf("disable: error=%v counts=%+v", err, counts)
	}
	if plan.SessionsRevoked != 1 || plan.LoginChallengesRevoked != 1 || plan.APITokensDisabled != 2 || plan.ExternalAccountsDisabled != 1 || plan.WebhookNotificationsHeld != 2 || plan.TelegramNotificationsHeld != 1 || plan.BackupRuntimeRemoved != 6 {
		t.Fatal("incorrect installation counts")
	}
	if err := checkNativePreparedWork(ctx, tx); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM system_settings WHERE key IN ('backup.native.restore.pending.v1','maildirRoot')").Scan(&kept); err != nil || kept != 2 {
		t.Fatal(kept, err)
	}
}

func TestDisableNativeRuntimeEmpty(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	*counts = adminSQLCounts{}
	if err := disableNativeRuntime(ctx, tx, databaseDriverPostgres, 0, &NativeInstallationPlan{}); err != nil || counts.reads != 1 || counts.writes != 0 {
		t.Fatalf("empty: error=%v counts=%+v", err, counts)
	}
}
