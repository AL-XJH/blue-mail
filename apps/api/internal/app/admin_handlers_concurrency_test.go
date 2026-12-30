package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
)

// Run one independently committed change after the handler's preflight reads
// and before SQLite starts the write transaction, without relying on sleeps.
type adminInterleavingConnector struct {
	base        driver.Driver
	dsn         string
	beforeBegin func()
}

func (c adminInterleavingConnector) Driver() driver.Driver { return c.base }
func (c adminInterleavingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.base.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return adminInterleavingConn{conn, c.beforeBegin}, nil
}

type adminInterleavingConn struct {
	driver.Conn
	beforeBegin func()
}

func (c adminInterleavingConn) Begin() (driver.Tx, error) {
	c.beforeBegin()
	return c.Conn.Begin()
}

func interleaveBeforeTransaction(t *testing.T, a *App, change func()) *App {
	t.Helper()
	return interleaveBeforeEachTransaction(t, a, sync.OnceFunc(change))
}

func interleaveBeforeEachTransaction(t *testing.T, a *App, beforeBegin func()) *App {
	t.Helper()
	stopTestWorkers(a)
	instance := cloneTestApp(a)
	instance.db = sql.OpenDB(adminInterleavingConnector{a.db.Driver(), sqliteDSN(a.config().DBPath), beforeBegin})
	instance.db.SetMaxOpenConns(1)
	t.Cleanup(func() { instance.db.Close() })
	return instance
}

func adminMutationRequest(user *User, path, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	return r.WithContext(context.WithValue(r.Context(), userContextKey, user))
}

func TestAdminUserUpdateRespectsConcurrentChanges(t *testing.T) {
	for _, scenario := range []string{"rename", "role"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			user, _ := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 1)
			instance := interleaveBeforeTransaction(t, a, func() {
				query := "UPDATE users SET display_name='Latest' WHERE id='target'"
				if scenario == "role" {
					query = "UPDATE users SET role='admin' WHERE id='target'"
				}
				if _, err := a.db.Exec(query); err != nil {
					t.Fatal(err)
				}
			})
			router := chi.NewRouter()
			router.Post("/users/{id}", instance.handleUpdateUser)
			w := httptest.NewRecorder()
			req := adminMutationRequest(user, "/users/target", `{"role":"user","disabled":true}`)
			cookie, err := a.insertSession(req, a.db, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			router.ServeHTTP(w, req)
			after, err := a.userByID(t.Context(), "target")
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "rename" {
				if w.Code != http.StatusOK || !after.Disabled || after.DisplayName != "Latest" {
					t.Fatalf("name=%q disabled=%v status=%d", after.DisplayName, after.Disabled, w.Code)
				}
			} else if w.Code != http.StatusConflict || after.Disabled || after.Role != "admin" {
				t.Fatalf("role=%q disabled=%v status=%d", after.Role, after.Disabled, w.Code)
			}
		})
	}
}

func TestAdminMailboxUpdateRespectsConcurrentChanges(t *testing.T) {
	for _, scenario := range []string{"metadata", "owner", "target-disabled", "logout"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			user, mb := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 0)
			instance := interleaveBeforeTransaction(t, a, func() {
				var err error
				switch scenario {
				case "logout":
					_, err = a.db.Exec("DELETE FROM sessions WHERE user_id=?", user.ID)
				case "metadata":
					_, err = a.db.Exec("UPDATE mailboxes SET quota_mb=517,status='disabled' WHERE id=?", mb.ID)
				case "owner":
					_, err = a.db.Exec("UPDATE mailboxes SET user_id='target',password_hash=(SELECT password_hash FROM users WHERE id='target') WHERE id=?", mb.ID)
				case "target-disabled":
					_, err = a.db.Exec("UPDATE users SET disabled=1 WHERE id='target'")
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			router := chi.NewRouter()
			router.Post("/mailboxes/{id}", instance.handleUpdateMailbox)
			w := httptest.NewRecorder()
			body := `{"displayName":"Renamed"}`
			if scenario == "target-disabled" {
				body = `{"userId":"target"}`
			}
			req := adminMutationRequest(user, "/mailboxes/"+mb.ID, body)
			cookie, err := a.insertSession(req, a.db, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			router.ServeHTTP(w, req)
			after, err := a.mailboxByID(t.Context(), mb.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "logout":
				if w.Code != http.StatusUnauthorized || after.DisplayName != mb.DisplayName {
					t.Fatalf("changed after logout: %+v status=%d", after, w.Code)
				}
			case "metadata":
				if w.Code != http.StatusOK || after.QuotaMB != 517 || after.Status != "disabled" || after.DisplayName != "Renamed" {
					t.Fatalf("metadata changed: %+v status=%d", after, w.Code)
				}
			case "owner":
				if w.Code != http.StatusConflict || after.UserID != "target" || after.DisplayName != mb.DisplayName {
					t.Fatalf("owner changed: %+v status=%d", after, w.Code)
				}
			case "target-disabled":
				if w.Code != http.StatusBadRequest || after.UserID != mb.UserID {
					t.Fatalf("disabled target: %+v status=%d", after, w.Code)
				}
			}
		})
	}
}

func TestAdminResetRechecksAuthorityInTransaction(t *testing.T) {
	for _, scenario := range []string{"promotion", "target-grants", "actor-grants", "actor-disabled", "logout", "unchanged"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			actor, _ := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 1)
			if _, err := a.db.Exec("DELETE FROM user_permission_groups WHERE user_id='target'; UPDATE users SET role='user'; UPDATE users SET two_factor_enabled=1,two_factor_secret='original' WHERE id='target'"); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id='group000'", encodePermissions([]string{PermissionUsersResetPassword})); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("INSERT INTO user_permission_groups(user_id,group_id,created_at) VALUES(?,'group000','')", actor.ID); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/target", strings.NewReader(`{"currentPassword":"ChangeMe123!"}`))
			cookie, err := a.insertSession(req, a.db, actor.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			targetSession, err := a.insertSession(req, a.db, "target")
			if err != nil {
				t.Fatal(err)
			}
			instance := interleaveBeforeTransaction(t, a, func() {
				var err error
				switch scenario {
				case "promotion":
					_, err = a.db.Exec("UPDATE users SET role='admin' WHERE id='target'")
				case "target-grants":
					_, err = a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", encodePermissions([]string{PermissionUsersUpdate}), PermissionGroupRegular)
				case "actor-grants":
					_, err = a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id='group000'")
				case "actor-disabled":
					_, err = a.db.Exec("UPDATE users SET disabled=1 WHERE id=?", actor.ID)
				case "logout":
					_, err = a.db.Exec("DELETE FROM sessions WHERE user_id=?", actor.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			router := chi.NewRouter()
			handler := instance.handleAdminResetTwoFactor
			if scenario == "promotion" || scenario == "actor-disabled" {
				handler = instance.handleResetUserPassword
				req = httptest.NewRequest(http.MethodPost, "/target", strings.NewReader(`{"currentPassword":"ChangeMe123!","password":"StrongNew123!"}`))
				req.AddCookie(cookie)
			}
			router.With(instance.requireAuth, instance.requirePermission(PermissionUsersResetPassword)).Post("/{id}", handler)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			want := http.StatusForbidden
			if scenario == "logout" || scenario == "actor-disabled" {
				want = http.StatusUnauthorized
			}
			if scenario == "unchanged" {
				want = http.StatusOK
			}
			var hash, secret string
			var sessions int
			if err := a.db.QueryRow("SELECT password_hash,two_factor_secret,(SELECT COUNT(*) FROM sessions WHERE token_hash=?) FROM users WHERE id='target'", hashToken(targetSession.Value)).Scan(&hash, &secret, &sessions); err != nil {
				t.Fatal(err)
			}
			if w.Code != want || hash != "unused" || (want == 200 && (secret != "" || sessions != 0)) || (want != 200 && (secret != "original" || sessions != 1)) {
				t.Fatalf("status=%d want=%d hash changed=%v secret changed=%v sessions=%d", w.Code, want, hash != "unused", secret != "original", sessions)
			}
		})
	}
}

func TestAdminSensitiveResetRejectsStaleReauthentication(t *testing.T) {
	for _, action := range []string{"password", "two-factor"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			actor, _ := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 1)
			if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret='original' WHERE id='target'"); err != nil {
				t.Fatal(err)
			}
			instance := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec("UPDATE users SET password_hash='changed' WHERE id=?", actor.ID); err != nil {
					t.Fatal(err)
				}
			})
			path := "/target/two-factor/reset"
			body := `{"currentPassword":"ChangeMe123!"}`
			handler := instance.handleAdminResetTwoFactor
			if action == "password" {
				path = "/target/password"
				body = `{"currentPassword":"ChangeMe123!","password":"StrongNew123!"}`
				handler = instance.handleResetUserPassword
			}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			cookie, err := a.insertSession(req, a.db, actor.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			router := chi.NewRouter()
			if action == "password" {
				router.With(instance.requireAuth, instance.requirePermission(PermissionUsersResetPassword)).Post("/{id}/password", handler)
			} else {
				router.With(instance.requireAuth, instance.requirePermission(PermissionUsersResetPassword)).Post("/{id}/two-factor/reset", handler)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			var passwordHash, secret string
			if err := a.db.QueryRow("SELECT password_hash,two_factor_secret FROM users WHERE id='target'").Scan(&passwordHash, &secret); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusConflict || passwordHash != "unused" || secret != "original" {
				t.Fatalf("status=%d target password changed=%v two-factor changed=%v", w.Code, passwordHash != "unused", secret != "original")
			}
		})
	}
}

func TestAdminUserWritesRecheckAuthority(t *testing.T) {
	for _, scenario := range []string{"create-logout", "create-demotion", "promote-password", "promote-demotion", "rename-grants", "rename-target"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			actor, _ := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 1)
			path := "/api/admin/users/target"
			payload := map[string]string{"currentPassword": a.config().AdminPassword, "role": "admin"}
			if strings.HasPrefix(scenario, "create-") {
				path = "/api/admin/users"
				payload["email"] = "new-user@example.test"
				payload["password"] = "StrongNew123!"
			}
			if strings.HasPrefix(scenario, "rename-") {
				payload = map[string]string{"displayName": "unexpected"}
				if _, err := a.db.Exec("DELETE FROM user_permission_groups WHERE user_id='target'; UPDATE users SET role='user'; INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('other','other@example.test','Other','admin','unused','','')"); err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id='group000'", encodePermissions([]string{PermissionUsersUpdate})); err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.Exec("INSERT INTO user_permission_groups(user_id,group_id,created_at) VALUES(?,'group000','')", actor.ID); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(jsonEncode(payload)))
			req.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(req, a.db, actor.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			changed := false
			instance := interleaveBeforeTransaction(t, a, func() {
				changed = true
				var err error
				switch scenario {
				case "create-logout":
					_, err = a.db.Exec("DELETE FROM sessions WHERE user_id=?", actor.ID)
				case "create-demotion", "promote-demotion":
					_, err = a.db.Exec("UPDATE users SET role='user' WHERE id=?", actor.ID)
				case "promote-password":
					_, err = a.db.Exec("UPDATE users SET password_hash='replaced' WHERE id=?", actor.ID)
				case "rename-grants":
					_, err = a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id='group000'")
				case "rename-target":
					_, err = a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", encodePermissions([]string{PermissionUsersDelete}), PermissionGroupRegular)
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, req)
			want := http.StatusForbidden
			if scenario == "create-logout" {
				want = http.StatusUnauthorized
			}
			if scenario == "promote-password" {
				want = http.StatusConflict
			}
			var n int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM users WHERE email='new-user@example.test' OR (id='target' AND (role<>'user' OR display_name<>'Target'))").Scan(&n); err != nil {
				t.Fatal(err)
			}
			if !changed || w.Code != want || n != 0 {
				t.Fatalf("interleaved=%v status=%d want=%d unexpected writes=%d", changed, w.Code, want, n)
			}
		})
	}
}
