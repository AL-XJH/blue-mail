package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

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
