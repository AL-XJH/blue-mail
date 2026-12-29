package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestMailboxShareUserSearchMatchesLiteralCharacters(t *testing.T) {
	check := func(t *testing.T, a *App) {
		t.Helper()
		for _, stmt := range []string{
			"CREATE TEMPORARY TABLE users (id VARCHAR(64) PRIMARY KEY, email VARCHAR(320), display_name VARCHAR(255), role VARCHAR(16), disabled INTEGER)",
			"CREATE TEMPORARY TABLE permission_groups (id VARCHAR(64), permissions_json TEXT)",
			"CREATE TEMPORARY TABLE user_permission_groups (user_id VARCHAR(64), group_id VARCHAR(64))",
		} {
			if _, err := a.db.Exec(stmt); err != nil {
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
