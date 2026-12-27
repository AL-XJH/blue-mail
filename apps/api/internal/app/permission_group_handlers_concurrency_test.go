package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// Commit a separate edit while the handler is reading the request body,
// after it loaded the group for authorization and before it writes the update.
type permissionGroupEditBody struct {
	io.ReadCloser
	edit func()
}

func (b *permissionGroupEditBody) Read(p []byte) (int, error) {
	if b.edit != nil {
		b.edit()
		b.edit = nil
	}
	return b.ReadCloser.Read(p)
}

func TestPermissionGroupUpdatePreservesConcurrentEdits(t *testing.T) {
	for _, field := range []string{"name", "description", "system"} {
		t.Run(field, func(t *testing.T) {
			a := newTestApp(t)
			admin, _ := defaultAdminUserAndMailbox(t, a)
			id := seedAdminTarget(t, a, 1)[0]
			router := chi.NewRouter()
			router.Post("/groups/{id}", a.handleUpdatePermissionGroup)
			r := adminMutationRequest(admin, "/groups/"+id, `{"name":"stale","description":"stale","permissions":[]}`)
			cookie, err := a.insertSession(r, a.db, admin.ID)
			if err != nil {
				t.Fatal(err)
			}
			r.AddCookie(cookie)
			r.Body = &permissionGroupEditBody{r.Body, func() {
				var value any = "latest"
				if field == "system" {
					value = 1
				}
				if _, err := a.db.Exec("UPDATE permission_groups SET "+field+"=? WHERE id=?", value, id); err != nil {
					t.Fatal(err)
				}
			}}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != http.StatusConflict {
				t.Fatalf("concurrent edit returned %d, want 409", w.Code)
			}
			group, err := a.permissionGroupByID(t.Context(), id)
			if err != nil || group.Name == "stale" || group.Description == "stale" || len(group.Permissions) != 3 {
				t.Fatal("stale edit changed the group", group, err)
			}
		})
	}
}

func TestPermissionGroupWriteRechecksActor(t *testing.T) {
	for _, scenario := range []string{"update-membership", "update-grant", "create-grant", "delete-logout", "delete-elevated"} {
		t.Run(scenario, func(t *testing.T) {
			a, admin, _ := newAdminPaginationTest(t)
			team := createPermissionGroupAsAdmin(t, admin, "team", []string{PermissionMailAccess})
			grants := []string{PermissionGroupsUpdate, PermissionGroupsCreate, PermissionGroupsDelete, PermissionMailAccess, PermissionMailRead}
			desk := createPermissionGroupAsAdmin(t, admin, "desk", grants)
			groups := []string{desk, team}
			deleting := strings.HasPrefix(scenario, "delete-")
			if deleting {
				groups = []string{desk}
			}
			actor := createUserWithGroups(t, admin, "desk@example.test", groups)
			client := loginAs(t, admin.server, "desk@example.test", "Password123!")
			method, path := "POST", "/api/admin/permission-groups/"+team
			if scenario == "create-grant" {
				path = "/api/admin/permission-groups"
			}
			if deleting {
				method = "DELETE"
			}
			req := httptest.NewRequest(method, path, strings.NewReader(jsonEncode(map[string]any{"name": "unexpected", "permissions": []string{PermissionMailAccess, PermissionMailRead}})))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(client.cookie)
			changed := false
			change := func() {
				changed = true
				var err error
				switch scenario {
				case "update-membership":
					_, err = a.db.Exec("DELETE FROM user_permission_groups WHERE user_id=? AND group_id=?", actor, team)
				case "create-grant", "update-grant":
					_, err = a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", encodePermissions(grants[:len(grants)-1]), desk)
				case "delete-logout":
					_, err = a.db.Exec("DELETE FROM sessions WHERE user_id=?", actor)
				case "delete-elevated":
					_, err = a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", encodePermissions([]string{PermissionUsersDelete}), team)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			instance := a
			if deleting {
				instance = interleaveBeforeTransaction(t, a, change)
			} else {
				req.Body = &permissionGroupEditBody{req.Body, change}
			}
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, req)
			want := http.StatusForbidden
			if scenario == "delete-logout" {
				want = http.StatusUnauthorized
			}
			var count int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM permission_groups WHERE name='unexpected' OR id=?", team).Scan(&count); err != nil {
				t.Fatal(err)
			}
			group, err := a.permissionGroupByID(t.Context(), team)
			if !changed || w.Code != want || count != 1 || err != nil || group.Name != "team" {
				t.Fatalf("interleaved=%v status=%d want=%d count=%d err=%v", changed, w.Code, want, count, err)
			}
		})
	}
}
