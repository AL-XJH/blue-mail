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
	"time"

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
	stopTestWorkers(a)
	instance := cloneTestApp(a)
	instance.db = sql.OpenDB(adminInterleavingConnector{a.db.Driver(), sqliteDSN(a.config().DBPath), sync.OnceFunc(change)})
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

func TestAdminSelfAssignmentRechecksGroupInsideTransaction(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	current := createPermissionGroupAsAdmin(t, admin, "Current", []string{PermissionUsersUpdate, PermissionUsersView})
	next := createPermissionGroupAsAdmin(t, admin, "Next", []string{PermissionUsersView})
	id := createUserWithGroups(t, admin, "operator@example.test", []string{current})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/users/"+id, strings.NewReader(jsonEncode(map[string]any{"permissionGroupIds": []string{next}, "displayName": "Edited"})))
	req.Header.Set("Content-Type", "application/json")
	cookie, err := a.insertSession(req, a.db, id)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(cookie)
	changed := false
	instance := interleaveBeforeTransaction(t, a, func() {
		if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id=?", next); err != nil {
			t.Fatal(err)
		}
		changed = true
	})
	w := httptest.NewRecorder()
	instance.Router().ServeHTTP(w, req)
	after, err := a.userByID(t.Context(), id)
	if !changed || w.Code != 400 || err != nil || after.DisplayName == "Edited" || len(after.PermissionGroupIDs) != 1 || after.PermissionGroupIDs[0] != current || !userHasAdminAccess(after) {
		t.Fatalf("changed=%v status=%d err=%v or self assignment persisted", changed, w.Code, err)
	}
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", encodePermissions([]string{PermissionUsersView}), next); err != nil {
		t.Fatal(err)
	}
	client := &testClient{t: t, server: admin.server, cookie: cookie}
	var saved AdminUser
	if code := client.do("POST", req.URL.Path, map[string]any{"permissionGroupIds": []string{next}}, &saved); code != 200 || len(saved.PermissionGroupIDs) != 1 || saved.PermissionGroupIDs[0] != next {
		t.Fatalf("valid switch status=%d or unexpected membership", code)
	}
}

// An independent writer can select the target after preflight, including
// while an administrator is reauthenticating for a destructive request.
func TestAdminMutationsRecheckNewCollectionTarget(t *testing.T) {
	for _, op := range []string{"disable-user", "disable-mailbox", "transfer", "delete-user", "delete-mailbox", "api-transfer", "api-delete"} {
		t.Run(op, func(t *testing.T) {
			a, admin, user, owner, domain := setupQuotaTest(t)
			box := createTestMailbox(t, admin, domain.ID, "target", "Target", "", map[string]any{"userId": owner.ID})
			actor, source := defaultAdminUserAndMailbox(t, a)
			method, path, body := "POST", "/api/admin/mailboxes/"+box.ID, `{"status":"disabled"}`
			switch op {
			case "disable-user":
				path, body = "/api/admin/users/"+owner.ID, `{"disabled":true}`
			case "transfer", "api-transfer":
				body = jsonEncode(map[string]string{"userId": actor.ID})
			case "delete-user", "delete-mailbox", "api-delete":
				method, body = "DELETE", jsonEncode(map[string]string{"currentPassword": admin.password})
				if op == "delete-user" {
					path = "/api/admin/users/" + owner.ID
				}
				if op == "api-delete" {
					body = ""
				}
			}
			var token string
			if strings.HasPrefix(op, "api-") {
				token = createTestAPITokenWithScopes(t, admin, "collection", []string{"mailboxes:write"})
				path = "/api/open/v1/mailboxes/" + box.ID
			}
			selected := false
			instance := interleaveBeforeTransaction(t, a, func() {
				setCollection(t, admin, source.DomainID, box.ID)
				selected = true
			})
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			} else {
				req.AddCookie(admin.cookie)
			}
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, req)
			var intact int
			err := a.db.QueryRow(`SELECT COUNT(*) FROM domain_collections c JOIN mailboxes m ON m.id=c.target_mailbox_id JOIN users u ON u.id=m.user_id
    WHERE c.domain_id=? AND m.id=? AND u.id=? AND m.status='active' AND u.disabled=0`, source.DomainID, box.ID, owner.ID).Scan(&intact)
			if !selected || w.Code != http.StatusConflict || err != nil || intact != 1 {
				t.Errorf("selected=%v status=%d intact=%d err=%v", selected, w.Code, intact, err)
			}
			if code := user.do("GET", "/api/me", nil, nil); code != 200 {
				t.Errorf("target session lost, status=%d", code)
			}
		})
	}
}

func TestAdminCredentialExpiryDuringMutation(t *testing.T) {
	for _, operation := range []string{"create-user", "disable-user", "delete-user", "password", "two-factor", "create-mailbox", "edit-mailbox", "delete-mailbox", "api-create", "api-edit", "api-delete", "api-password", "api-alias", "domain"} {
		t.Run(operation, func(t *testing.T) {
			a, counts := countedAdminApp(t)
			actor, mb := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 0)
			if _, err := a.db.Exec(`UPDATE mailboxes SET user_id='target',password_hash='unused' WHERE id=?`, mb.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`UPDATE users SET two_factor_enabled=1 WHERE id='target'`); err != nil {
				t.Fatal(err)
			}
			now := a.now().UTC()
			a.setNow(func() time.Time { return now })
			api := strings.HasPrefix(operation, "api-")
			method, path, body := "POST", "users/target", map[string]any{}
			switch operation {
			case "create-user":
				path = "users"
				body["email"] = "created@example.test"
				body["password"] = randomToken() + "Az7!"
			case "disable-user":
				body["disabled"] = true
			case "password", "api-password":
				path += "/password"
				body["password"] = randomToken() + "Az7!"
				if api {
					path = "mailboxes/" + mb.ID + "/password"
				}
			case "two-factor":
				path += "/two-factor/reset"
			case "delete-user":
				method = "DELETE"
			case "create-mailbox", "api-create":
				path = "mailboxes"
				body["domainId"] = mb.DomainID
				body["localPart"] = "other"
				if api {
					body["password"] = randomToken() + "Az7!"
				} else {
					body["userId"] = "target"
				}
			case "edit-mailbox", "api-edit":
				path = "mailboxes/" + mb.ID
				body["status"] = "disabled"
			case "delete-mailbox", "api-delete":
				method, path = "DELETE", "mailboxes/"+mb.ID
			case "api-alias":
				path = "aliases"
				body = map[string]any{"domainId": mb.DomainID, "source": "team", "destination": "team@example.test"}
			case "domain":
				path = "domains/" + mb.DomainID
				body["status"] = "disabled"
			}
			prefix := "/api/admin/"
			reauth := !api && (method == "DELETE" || operation == "create-user" || operation == "two-factor" || operation == "password")
			if reauth {
				body["currentPassword"] = a.config().AdminPassword
			}
			if api {
				prefix = "/api/open/v1/"
			}
			req := httptest.NewRequest(method, prefix+path, strings.NewReader(jsonEncode(body)))
			req.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(req, a.db, actor.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			if _, err := a.insertSession(req, a.db, "target"); err != nil {
				t.Fatal(err)
			}
			expires := cookie.Expires
			wantHeader := "expired"
			if api {
				// Keep a valid cookie on the request and last_used_at current. The
				// route must honor only the bearer deadline and leave the cookie alone.
				expires = now.Add(time.Minute)
				wantHeader = ""
				token := randomToken()
				req.Header.Set("Authorization", "Bearer "+token)
				if _, err := a.db.Exec(`INSERT INTO api_tokens(id,user_id,name,token_hash,expires_at,last_used_at,scopes_json,created_at,updated_at)
     VALUES('operator',?,'operator',?,?,?,'["users:reset-password","mailboxes:write","aliases:write"]','','')`, actor.ID, hashToken(token), queueTimestamp(expires), queueTimestamp(now)); err != nil {
					t.Fatal(err)
				}
			}
			// Successful password reauthentication clears a rate-limit row before
			// the mutation. Only cross the deadline after a transactional write.
			deadline := counts.writes + 1 + boolInt(reauth)
			a.setNow(func() time.Time {
				if counts.writes >= deadline {
					return expires
				}
				return now
			})
			w := httptest.NewRecorder()
			a.Router().ServeHTTP(w, req)
			if counts.writes < deadline || w.Code != 401 || w.Header().Get("X-BlueMail-Session") != wantHeader {
				t.Errorf("writes=%d threshold=%d status=%d session=%q", counts.writes, deadline, w.Code, w.Header().Get("X-BlueMail-Session"))
			}
			var intact int
			err = a.db.QueryRow(`SELECT COUNT(*) FROM users u JOIN mailboxes m ON m.user_id=u.id JOIN domains d ON d.id=m.domain_id
    WHERE u.id='target' AND u.two_factor_enabled=1 AND u.disabled=0 AND u.password_hash='unused' AND m.password_hash=u.password_hash
    AND m.status='active' AND d.status='active' AND EXISTS (SELECT 1 FROM sessions WHERE user_id=u.id)
    AND (SELECT COUNT(*) FROM users)=2 AND (SELECT COUNT(*) FROM mailboxes)=1 AND NOT EXISTS (SELECT 1 FROM aliases)`).Scan(&intact)
			if err != nil || intact != 1 {
				t.Errorf("expired request changed state: intact=%d err=%v", intact, err)
			}
		})
	}
}

func BenchmarkAdminSessionWriteGuard(b *testing.B) {
	a, counts := countedAdminApp(b)
	user := benchUser(b, a)
	req := benchHandlerReq(b, user, "/api/me/contacts")
	cookie, err := a.insertSession(req, a.db, user.ID)
	if err != nil {
		b.Fatal(err)
	}
	req.AddCookie(cookie)
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		tx, actor, session := a.beginAdminSessionWriteWithSession(w, req, PermissionMailContacts)
		if tx == nil || actor == nil || !session.expiresAt.Equal(cookie.Expires) {
			b.Fatal(w.Code)
		}
		if err := tx.Rollback(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestAdminSessionWriteGuardReads(t *testing.T) {
	a, counts := countedAdminApp(t)
	user := benchUser(t, a)
	seedAdminTarget(t, a, 0)
	req := benchHandlerReq(t, user, "/api/me/contacts")
	cookie, err := a.insertSession(req, a.db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.insertSession(req, a.db, "target")
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []bool{false, true} {
		for _, tc := range []struct {
			name          string
			cookies       []*http.Cookie
			status, reads int
		}{
			{"own", []*http.Cookie{cookie}, 200, 1},
			{"foreign", []*http.Cookie{other}, 401, 1},
			{"ambiguous", []*http.Cookie{cookie, other}, 401, 0},
			{"missing", nil, 401, 0},
		} {
			r := req.Clone(req.Context())
			for _, c := range tc.cookies {
				r.AddCookie(c)
			}
			w := httptest.NewRecorder()
			*counts = adminSQLCounts{}
			var tx *sql.Tx
			var session lockedSession
			if profile {
				tx, session = a.beginProfileWrite(w, r)
			} else {
				tx, _, session = a.beginAdminSessionWriteWithSession(w, r, PermissionMailContacts)
			}
			if tx != nil {
				tx.Rollback()
			}
			if w.Code != tc.status || (tx != nil) != (tc.status == 200) || counts.reads != tc.reads || counts.writes != 0 {
				t.Fatalf("profile=%t %s status=%d reads=%d writes=%d", profile, tc.name, w.Code, counts.reads, counts.writes)
			}
			if tx != nil && (!session.expiresAt.Equal(cookie.Expires) || session.tokenHash != hashToken(cookie.Value)) {
				t.Fatal("session mismatch")
			}
			if tx == nil && w.Header().Get("X-BlueMail-Session") != "expired" {
				t.Fatal("missing expiry header")
			}
		}
	}
}
