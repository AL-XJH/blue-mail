package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
)

func TestRegistrationInviteGroupSnapshot(t *testing.T) {
	for _, summary := range []string{"false", "true"} {
		t.Run(summary, func(t *testing.T) {
			a, admin, _ := newAdminPaginationTest(t)
			const path = "/api/admin/registration-invites"
			group := createAssignableGroup(t, admin, "Original", []string{PermissionMailStats})
			var invite RegistrationInvite
			if code := admin.do("POST", path, map[string]any{"maxUses": 2, "permissionGroupIds": []string{group.ID}}, &invite); code != 201 {
				t.Fatal(code)
			}
			groupQuery := int64(2)
			if summary == "true" {
				groupQuery++
			}
			reader := cloneTestApp(a)
			reader.db = sql.OpenDB(&mailQueryConnector{inner: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
				if n != groupQuery {
					return
				}
				tx, err := a.db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if _, err := tx.Exec("UPDATE registration_invites SET used_count=1 WHERE id=?", invite.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec("DELETE FROM permission_groups WHERE id=?", group.ID); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
			}})
			reader.db.SetMaxOpenConns(1)
			defer reader.db.Close()
			for i := range 2 {
				req := httptest.NewRequest("GET", path+"?includeSummary="+summary, nil)
				w := httptest.NewRecorder()
				reader.handleListRegistrationInvites(w, req)
				var page struct {
					Items         []RegistrationInvite
					RemainingUses int
				}
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 1 {
					t.Fatal(w.Code)
				}
				item := page.Items[0]
				if item.UsedCount != i || len(item.UnavailableGroupIDs) != i || len(item.PermissionGroups) != 1 || i == 0 && item.PermissionGroups[0].Name != group.Name || summary == "true" && page.RemainingUses != 2-i {
					t.Errorf("read %d: used=%d unavailable=%d remaining=%d", i, item.UsedCount, len(item.UnavailableGroupIDs), page.RemainingUses)
				}
			}
		})
	}
}

func TestRegistrationInviteLargeGroupPage(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	group := createAssignableGroup(t, admin, "Active", []string{PermissionMailStats})
	const stamp = "2026-01-01T00:00:00Z"
	tx, err := a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// The union across a page exceeds SQLite's 32766 bind parameters.
	for i := range 330 {
		ids := make([]string, 100)
		for j := range ids {
			ids[j] = fmt.Sprintf("old-%d-%d", i, j)
		}
		// The last group on the last row must still resolve in the final chunk.
		if i == 0 {
			ids[99] = group.ID
		}
		id := fmt.Sprintf("batch-%03d", i)
		if _, err := tx.Exec("INSERT INTO registration_invites(id,code,max_uses,used_count,permission_group_ids_json,created_by,created_at,updated_at) VALUES(?,?,1,0,?,?,?,?)", id, id, jsonEncode(ids), user.ID, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.handleListRegistrationInvites(w, httptest.NewRequest("GET", "/api/admin/registration-invites?limit=500", nil))
	var page struct{ Items []RegistrationInvite }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 330 {
		t.Fatal(w.Code, len(page.Items))
	}
	last := page.Items[329]
	if len(last.UnavailableGroupIDs) != 99 || len(last.PermissionGroups) != 100 || last.PermissionGroups[99].Name != group.Name {
		t.Fatal("last group missing from page")
	}
}
