package install

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

func restoreSettingsFixture(tb testing.TB) *sql.DB {
	tb.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		tb.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	tb.Cleanup(func() { db.Close() })
	_, err = db.Exec(`CREATE TABLE system_settings(key TEXT PRIMARY KEY,value TEXT NOT NULL);
 WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<50000)
 INSERT INTO system_settings SELECT 'preference.'||n,'keep' FROM seq;
 INSERT INTO system_settings VALUES
 ('backup.queue.v1','remove'), ('backup.schedules.v1','remove'), ('backup.job.v1.','remove'),
 ('backup.drive.oauth.v1.actor','remove'), ('backup.transfer.v1.session','remove'), ('backup.discovery.v1.job.0','remove'),
 ('backup.discovery.v10.keep','keep'), ('backup.transfer.v1','keep'), ('Backup.job.v1.x','keep'),
 ('backup.drive.oauth.v1/','keep'), ('backup.queue.v1.keep','keep'), ('backup.destinations.v1','keep');`)
	if err != nil {
		tb.Fatal(err)
	}
	return db
}

func BenchmarkRestoreRuntimeCleanup(b *testing.B) {
	db := restoreSettingsFixture(b)
	for b.Loop() {
		tx, err := db.BeginTx(b.Context(), nil)
		if err != nil {
			b.Fatal(err)
		}
		var n int
		if err := tx.QueryRowContext(b.Context(), "SELECT COUNT(*) FROM system_settings"+restoreRuntimePredicate).Scan(&n); err != nil || n != 6 {
			b.Fatal(n, err)
		}
		if _, err := tx.ExecContext(b.Context(), "DELETE FROM system_settings"+restoreRuntimePredicate); err != nil {
			b.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRestoreRuntimeCleanupUsesKeyRanges(t *testing.T) {
	db := restoreSettingsFixture(t)
	for _, stmt := range []string{"SELECT COUNT(*) FROM system_settings", "DELETE FROM system_settings"} {
		rows, err := db.Query("EXPLAIN QUERY PLAN " + stmt + restoreRuntimePredicate)
		if err != nil {
			t.Fatal(err)
		}
		searches := 0
		for rows.Next() {
			var id, parent, unused int
			var plan string
			if err := rows.Scan(&id, &parent, &unused, &plan); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(plan, "SCAN system_settings") {
				t.Fatal(stmt, plan)
			}
			if strings.Contains(plan, "SEARCH system_settings") {
				searches++
			}
		}
		if err := rows.Err(); err != nil || searches == 0 {
			t.Fatal(stmt, searches, err)
		}
	}
	if _, err := db.Exec("DELETE FROM system_settings" + restoreRuntimePredicate); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM system_settings WHERE value='keep'").Scan(&n); err != nil || n != 50006 {
		t.Fatal(n, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM system_settings WHERE value='remove'").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func restoreTableFixture(tb testing.TB) *sql.DB {
	tb.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		tb.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	tb.Cleanup(func() { db.Close() })
	for _, name := range []string{"messages", "attachments", "send_queue", "scheduled_sends", "sessions", "login_challenges", "api_tokens", "local_delivery_jobs", "status_webhook_outbox", "telegram_notification_outbox", "system_settings"} {
		if _, err := db.Exec("CREATE TABLE " + name + "(id INTEGER)"); err != nil {
			tb.Fatal(err)
		}
	}
	for i := range 150 {
		if _, err := db.Exec(fmt.Sprintf("CREATE INDEX extra%d ON messages(id)", i)); err != nil {
			tb.Fatal(err)
		}
	}
	return db
}

func BenchmarkRestoreTableInspection(b *testing.B) {
	db := restoreTableFixture(b)
	for b.Loop() {
		found, err := restoreTables(b.Context(), db)
		if err != nil || !found["sessions"] {
			b.Fatal(err)
		}
	}
}

func TestRestoreTableInspection(t *testing.T) {
	db := restoreTableFixture(t)
	for _, tc := range []struct {
		stmt  string
		valid bool
	}{
		{"DROP TABLE sessions", true},
		{"CREATE TABLE Sessions(id INTEGER)", false},
		{"DROP TABLE Sessions; CREATE VIEW sessions AS SELECT id FROM messages", false},
		{"DROP VIEW sessions; DROP TABLE messages", false},
		{"CREATE TABLE Messages(id INTEGER)", false},
		{"DROP TABLE Messages; CREATE VIEW messages AS SELECT id FROM attachments", false},
	} {
		if _, err := db.Exec(tc.stmt); err != nil {
			t.Fatal(err)
		}
		found, err := restoreTables(t.Context(), db)
		if (err == nil) != tc.valid || tc.valid && (found["sessions"] || !found["system_settings"]) {
			t.Fatal(tc.stmt, err)
		}
	}
}
