package app

import (
	"database/sql"
	"strings"
	"testing"
)

func TestDialectSQLUsesDriverSpecificUpsertAndReservedColumns(t *testing.T) {
	insert := "INSERT INTO permission_groups(\"system\") VALUES(?)"
	if got := upsertSQL(databaseDriverSQLite, insert, "(\"system\")", "\"system\"=excluded.\"system\"", "\"system\"=VALUES(\"system\")"); !strings.Contains(got, "ON CONFLICT") {
		t.Fatalf("sqlite upsert lost ON CONFLICT: %s", got)
	}
	if got := upsertSQL(databaseDriverPostgres, insert, "(\"system\")", "\"system\"=excluded.\"system\"", "\"system\"=VALUES(\"system\")"); !strings.Contains(got, "ON CONFLICT") {
		t.Fatalf("postgres upsert lost ON CONFLICT: %s", got)
	}
	if got := upsertSQL(databaseDriverMySQL, "INSERT INTO permission_groups(`system`) VALUES(?)", "(`system`)", "`system`=excluded.`system`", "`system`=VALUES(`system`)"); !strings.Contains(got, "ON DUPLICATE KEY UPDATE") || strings.Contains(got, "ON CONFLICT") {
		t.Fatalf("mysql upsert has wrong syntax: %s", got)
	}
	if got := permissionGroupRenameSQL(databaseDriverMySQL); !strings.Contains(got, "CONCAT") {
		t.Fatalf("mysql rename does not concatenate safely: %s", got)
	}
}

func TestAPITokenLastUsedStaleRefresh(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	const id = "refresh-cas"
	if _, err := a.db.Exec(`INSERT INTO api_tokens(id,user_id,name,token_hash,expires_at,created_at,updated_at)
        SELECT ?,id,'test','refresh-cas','2030-01-01T00:00:00Z',created_at,updated_at FROM users WHERE email='admin@blue-mail.local'`, id); err != nil {
		t.Fatal(err)
	}
	const first = "2026-12-26T07:00:00-05:00"
	const second = "2026-12-26T13:00:00Z"
	for _, step := range []struct {
		previous    sql.NullString
		stamp, want string
	}{
		{sql.NullString{}, first, first},
		{sql.NullString{}, "2026-12-26T11:00:00Z", first},
		{sql.NullString{String: first, Valid: true}, second, second},
		{sql.NullString{String: first, Valid: true}, "2026-12-26T12:59:00Z", second},
	} {
		if err := a.refreshAPITokenLastUsed(t.Context(), id, "refresh-cas", step.stamp, step.previous); err != nil {
			t.Fatal(err)
		}
		if got := apiTokenLastUsedAt(t, a, id); got != step.want {
			t.Fatalf("refresh to %q: got %q want %q", step.stamp, got, step.want)
		}
	}
}
