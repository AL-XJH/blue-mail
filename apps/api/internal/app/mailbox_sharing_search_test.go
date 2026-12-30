package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestMailboxShareUserSearchMatchesLiteralCharacters(t *testing.T) {
	check := func(t *testing.T, a *App) {
		t.Helper()
		create := "CREATE TEMPORARY TABLE "
		if a.config().DBDriver == databaseDriverMySQL {
			// MySQL cannot reference one temporary table twice in a statement.
			// Use regular tables in a private schema so the two
			// permission_groups references work as in production.
			cfg := *a.config()
			dsn, err := mysql.ParseDSN(cfg.DBDSN)
			if err != nil {
				t.Fatal("invalid MySQL test DSN")
			}
			dsn.DBName = newID("test_share_search")
			schema := "`" + dsn.DBName + "`"
			adminDB := a.db
			if _, err := adminDB.ExecContext(t.Context(), "CREATE DATABASE "+schema); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := adminDB.ExecContext(context.Background(), "DROP DATABASE "+schema); err != nil {
					t.Error(err)
				}
			})
			// Every connection must use the private schema, including after reconnects.
			cfg.DBDSN = dsn.FormatDSN()
			db, err := openDatabase(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			fixture := newTestAppWithConfigValue(cfg)
			fixture.db, fixture.log = db, a.log
			a = fixture
			create = "CREATE TABLE "
		}
		for _, stmt := range []string{
			"users (id VARCHAR(64) PRIMARY KEY, email VARCHAR(320), display_name VARCHAR(255), role VARCHAR(16), disabled INTEGER)",
			"permission_groups (id VARCHAR(64), permissions_json TEXT)",
			"user_permission_groups (user_id VARCHAR(64), group_id VARCHAR(64))",
		} {
			if _, err := a.db.Exec(create + stmt); err != nil {
				t.Fatal(err)
			}
		}
		for _, row := range []struct {
			id, name, role string
			disabled       int
		}{
			{"owner", "Team_100%!\\Blue", "admin", 0},
			{"match", "Team_100%!\\Blue", "user", 0},
			{"percent", "Team_100x!\\Blue", "admin", 0},
			{"underscore", "Teamx100%!\\Blue", "admin", 0},
			{"slash", "Team_100%!Blue", "admin", 0},
			{"bang", "Team_100%\\Blue", "admin", 0},
			{"disabled", "Team_100%!\\Blue", "admin", 1},
		} {
			if _, err := a.db.Exec("INSERT INTO users VALUES (?,?,?,?,?)", row.id, row.id+"@example.test", row.name, row.role, row.disabled); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := a.db.Exec("INSERT INTO permission_groups VALUES (?,?)", PermissionGroupRegular, jsonEncode([]string{PermissionMailAccess, PermissionMailRead})); err != nil {
			t.Fatal(err)
		}
		r := benchHandlerReq(t, &User{ID: "owner"}, "/api/me/share-users?q="+url.QueryEscape("TEAM_100%!\\Blue"))
		w := httptest.NewRecorder()
		a.handleSearchShareUsers(w, r)
		var result struct{ Items []struct{ ID string } }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK || len(result.Items) != 1 || result.Items[0].ID != "match" {
			t.Fatalf("search returned %d, %s", w.Code, w.Body.String())
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		a, _ := countedAdminApp(t)
		check(t, a)
	})
	forEachExternalShareDatabase(t, check)
}

func TestShareUserSearchChecksGrantsBeforeLimit(t *testing.T) {
	a, counts := countedAdminApp(t)
	actor := benchUser(t, a)
	groups := seedAdminTarget(t, a, 3)
	for i, perms := range [][]string{{}, {PermissionMailAccess}, {PermissionMailRead}} {
		if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", jsonEncode(perms), groups[i]); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 25 {
		id := fmt.Sprintf("candidate%02d", i)
		name := id
		if i == 13 {
			name = "candidate13_!%"
		}
		if i == 24 {
			name = "zzzz"
		}
		if i >= 14 && i < 24 {
			name = "candidate24@example.test"
		}
		if _, err := a.db.Exec("INSERT INTO users(id,email,display_name,role,disabled,password_hash,created_at,updated_at) VALUES(?,?,?,'user',?,'test','','')", id, id+"@example.test", name, boolInt(i == 11)); err != nil {
			t.Fatal(err)
		}
		var assigned []string
		switch {
		case i < 10:
			assigned = groups[:1]
		case i == 10:
			assigned = groups[1:2]
		case i == 12:
			assigned = groups
		}
		for _, group := range assigned {
			if _, err := a.db.Exec("INSERT INTO user_permission_groups(user_id,group_id,created_at) VALUES(?,?,'')", id, group); err != nil {
				t.Fatal(err)
			}
		}
	}
	search := func(q string, want int) []User {
		t.Helper()
		req := benchHandlerReq(t, actor, "/api/me/share-users?"+q)
		w := httptest.NewRecorder()
		*counts = adminSQLCounts{}
		a.handleSearchShareUsers(w, req)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(q, w.Code)
		}
		if want != 200 {
			return nil
		}
		var out struct{ Items []User }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Items == nil || strings.Contains(w.Body.String(), "permissions") || strings.Contains(w.Body.String(), "role") || counts.reads > 1 || counts.writes != 0 {
			t.Fatal(err, *counts)
		}
		return out.Items
	}
	results := search("q=Candidate", 200)
	if len(results) != 10 {
		t.Fatalf("found %d eligible users", len(results))
	}
	for i, item := range results {
		if want := fmt.Sprintf("candidate%02d", i+12); item.ID != want {
			t.Fatalf("index %d got %s want %s", i, item.ID, want)
		}
	}
	if items := search("q=candidate24%40example.test", 200); len(items) != 10 || items[0].ID != "candidate24" {
		t.Fatal("exact address hidden")
	}
	if items := search("q="+url.QueryEscape("_!%"), 200); len(items) != 1 || items[0].ID != "candidate13" {
		t.Fatal("wildcards not literal")
	}
	for _, q := range []string{"q=c", "q=candidate00", "q=" + url.QueryEscape(actor.Email)} {
		if got := search(q, 200); len(got) != 0 {
			t.Fatal(q, got)
		}
	}
	for _, q := range []string{"q=first&q=second", "q=can%00", "q=" + strings.Repeat("x", 321)} {
		search(q, 400)
	}
}
