package app

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestRegistrationInviteListUsesCompositePageIndex(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	query := `SELECT i.id,i.code,i.max_uses,i.used_count,i.permission_group_ids_json,COALESCE(u.email,''),i.created_at
		FROM registration_invites i LEFT JOIN users u ON u.id=i.created_by
		ORDER BY i.created_at DESC,i.id DESC LIMIT ? OFFSET ?`
	var id, parent, unused int
	var plan string
	if err := a.db.QueryRow("EXPLAIN QUERY PLAN "+query, registrationInviteDefaultPageSize+1, 0).Scan(&id, &parent, &unused, &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "idx_registration_invites_created_id") || strings.Contains(plan, "USE TEMP B-TREE") {
		t.Fatalf("invite list should use its composite ordering index without a temporary sort, plan: %s", plan)
	}
}

func TestExternalSchemaV13AddsRegistrationInviteListIndex(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), `CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,name TEXT NOT NULL,applied_at TEXT NOT NULL);
		CREATE TABLE registration_invites(id TEXT PRIMARY KEY,created_at TEXT NOT NULL);
		CREATE INDEX idx_registration_invites_created ON registration_invites(created_at);
		CREATE INDEX idx_registration_invites_created_id ON registration_invites(created_at DESC,id DESC);`); err != nil {
		t.Fatal(err)
	}
	for version := 1; version <= 12; version++ {
		if _, err := conn.ExecContext(context.Background(), `INSERT INTO schema_migrations(version,name,applied_at) VALUES(?,?,CURRENT_TIMESTAMP)`, version, "prior"); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateExternalSchemaV13(context.Background(), conn, databaseDriverSQLite); err != nil {
		t.Fatal(err)
	}
	var indexCount, legacyIndexCount, version int
	if err := conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM sqlite_schema WHERE type='index' AND name='idx_registration_invites_created_id'`).Scan(&indexCount); err != nil || indexCount != 1 {
		t.Fatalf("new invite ordering index count = %d, error = %v", indexCount, err)
	}
	if err := conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM sqlite_schema WHERE type='index' AND name='idx_registration_invites_created'`).Scan(&legacyIndexCount); err != nil || legacyIndexCount != 0 {
		t.Fatalf("old invite ordering index count = %d, error = %v", legacyIndexCount, err)
	}
	if err := conn.QueryRowContext(context.Background(), `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 13 {
		t.Fatalf("schema version = %d, error = %v", version, err)
	}
}

func seedCreatorInvitePage(tb testing.TB, a *App) {
	tb.Helper()
	seedAdminTarget(tb, a, 0)
	_, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<30000)
 INSERT INTO registration_invites(id,code,max_uses,used_count,created_by,created_at,updated_at)
 SELECT printf('inv_%06d',n),printf('CODE-%06d',n),2,0,CASE WHEN n<=30 THEN 'target' ELSE ? END,
 '2026-03-01T12:00:00.000000000Z','2026-03-01T12:00:00.000000000Z' FROM seq`, benchUser(tb, a).ID)
	if err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkRegistrationInviteCreatorPage(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedCreatorInvitePage(b, a)
	req := benchHandlerReq(b, benchUser(b, a), "/api/admin/registration-invites?createdBy=target%40example.test&limit=20")
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleListRegistrationInvites(w, req)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "CODE-000030") {
			b.Fatal(w.Code)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestRegistrationInviteCreatorIndexUpgrade(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	seedCreatorInvitePage(t, a)
	ctx := t.Context()
	const drop = "DROP INDEX idx_registration_invites_creator_page"
	if _, err := a.db.Exec(drop); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := a.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Exercise the PostgreSQL IF NOT EXISTS path on the same populated tables.
	if _, err := conn.ExecContext(ctx, drop); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ensureAdminPageIndexes(ctx, conn, databaseDriverPostgres); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := conn.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT i.id,i.code,i.max_uses,i.used_count,i.permission_group_ids_json,COALESCE(u.email,''),i.created_at
 FROM registration_invites i LEFT JOIN users u ON u.id=i.created_by WHERE u.email=? AND i.used_count<i.max_uses
 ORDER BY i.created_at DESC,i.id DESC LIMIT ? OFFSET ?`, "target@example.test", 21, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, " ")
	if !strings.Contains(joined, "SEARCH i USING INDEX idx_registration_invites_creator_page") || strings.Contains(joined, "TEMP B-TREE") {
		t.Fatal(joined)
	}
	t.Log(joined)
}
