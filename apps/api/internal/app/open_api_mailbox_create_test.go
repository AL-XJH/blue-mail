package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMailboxCreationRechecksOwnerAndAuthority(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{
		{"deleted", 404}, {"replaced-email", 409}, {"created", 409}, {"revoked", 401}, {"scope", 403}, {"password", 201}, {"admin-logout", 401}, {"lost-user-create", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			actor, mb := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 0)
			if tc.name == "lost-user-create" {
				if _, err := a.db.Exec("UPDATE users SET role='user' WHERE id=?", actor.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", encodePermissions([]string{PermissionMailboxesCreate, PermissionUsersCreate}), PermissionGroupRegular); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.db.Exec("INSERT INTO api_tokens(id,user_id,name,token_hash,expires_at,scopes_json,created_at,updated_at) VALUES('operator',?,'operator',?,?,?,'','')", actor.ID, hashToken("create-token"), a.now().Add(time.Hour).Format(time.RFC3339Nano), jsonEncode([]string{"mailboxes:write"})); err != nil {
				t.Fatal(err)
			}
			path := "/api/open/v1/mailboxes"
			payload := map[string]string{"domainId": mb.DomainID, "localPart": "mailbox-create", "ownerEmail": "target@example.test", "password": "Password123!"}
			switch tc.name {
			case "created", "revoked", "lost-user-create":
				payload["ownerEmail"] = "new@example.test"
			case "admin-logout":
				path = "/api/admin/mailboxes"
				payload["userId"] = "target"
			}
			req := httptest.NewRequest("POST", path, strings.NewReader(jsonEncode(payload)))
			req.Header.Set("Content-Type", "application/json")
			if tc.name != "admin-logout" {
				req.Header.Set("Authorization", "Bearer create-token")
			}
			cookie, err := a.insertSession(req, a.db, actor.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			changed := false
			instance := interleaveBeforeTransaction(t, a, func() {
				changed = true
				var err error
				switch tc.name {
				case "deleted":
					_, err = a.db.Exec("DELETE FROM users WHERE id='target'")
				case "replaced-email":
					_, err = a.db.Exec("UPDATE users SET email='moved@example.test' WHERE id='target'")
				case "created":
					_, err = a.db.Exec("INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('other','new@example.test','Other','admin','unused','','')")
				case "revoked":
					_, err = a.db.Exec("UPDATE api_tokens SET disabled=1 WHERE id='operator'")
				case "scope":
					_, err = a.db.Exec("UPDATE api_tokens SET scopes_json='[]' WHERE id='operator'")
				case "password":
					_, err = a.db.Exec("UPDATE users SET password_hash='current' WHERE id='target'")
				case "admin-logout":
					_, err = a.db.Exec("DELETE FROM sessions WHERE user_id=?", actor.ID)
				case "lost-user-create":
					_, err = a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", encodePermissions([]string{PermissionMailboxesCreate}), PermissionGroupRegular)
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, req)
			var count, matched, extra int
			err = a.db.QueryRow("SELECT COUNT(*),COUNT(CASE WHEN user_id='target' AND password_hash='current' THEN 1 END),(SELECT COUNT(*) FROM users WHERE id NOT IN (?,'target','other')) FROM mailboxes WHERE local_part='mailbox-create'", actor.ID).Scan(&count, &matched, &extra)
			if !changed || err != nil || w.Code != tc.want || count != boolInt(tc.want == http.StatusCreated) || matched != count || extra != 0 {
				t.Fatalf("interleaved=%v status=%d want=%d count=%d matched=%d extra=%d err=%v", changed, w.Code, tc.want, count, matched, extra, err)
			}
		})
	}
}

func TestMailboxCreationRollsBackIncompleteState(t *testing.T) {
	a, admin, user, owner, domain := setupQuotaTest(t)
	api := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "create", []string{"mailboxes:write"})}
	type state struct{ users, boxes, folders, events, total int }
	read := func() state {
		t.Helper()
		var s state
		err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM users), (SELECT COUNT(*) FROM mailboxes),
    (SELECT COUNT(*) FROM folders), (SELECT COUNT(*) FROM mailbox_creation_events),
    (SELECT SUM(mailboxes_created_total) FROM users)`).Scan(&s.users, &s.boxes, &s.folders, &s.events, &s.total)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, tc := range []struct {
		client               *testClient
		path, local, trigger string
	}{
		{user, "/api/me/mailboxes/apply", "applybox", "AFTER INSERT ON mailboxes BEGIN UPDATE mailboxes SET quota_mb='invalid' WHERE id=NEW.id; END"},
		{admin, "/api/admin/mailboxes", "panelbox", "BEFORE INSERT ON folders WHEN NEW.role='sent' BEGIN SELECT RAISE(IGNORE); END"},
		{api, "/api/open/v1/mailboxes", "openbox", "BEFORE INSERT ON mailbox_creation_events BEGIN SELECT RAISE(IGNORE); END"},
		{api, "/api/open/v1/mailboxes", "renamedbox", "AFTER INSERT ON mailboxes BEGIN UPDATE mailboxes SET display_name='changed' WHERE id=NEW.id; END"},
	} {
		t.Run(tc.local, func(t *testing.T) {
			payload := map[string]string{"domainId": domain.ID, "localPart": tc.local}
			switch tc.client {
			case admin:
				payload["userId"] = owner.ID
			case api:
				payload["password"] = randomToken() + "Az7!"
			}
			before := read()
			if _, err := a.db.Exec("CREATE TRIGGER incomplete_create " + tc.trigger); err != nil {
				t.Fatal(err)
			}
			code := tc.client.do("POST", tc.path, payload, nil)
			if _, err := a.db.Exec("DROP TRIGGER incomplete_create"); err != nil {
				t.Fatal(err)
			}
			if after := read(); code != 500 || after != before {
				t.Fatalf("status=%d before=%+v after=%+v", code, before, after)
			}
			var saved Mailbox
			if code := tc.client.do("POST", tc.path, payload, &saved); code != 201 || saved.ID == "" || saved.Address != tc.local+"@"+domain.Name || saved.DisplayName != saved.Address || saved.UserEmail == "" {
				t.Fatalf("retry status=%d or inconsistent mailbox response", code)
			}
			before.users += boolInt(tc.client == api)
			before.boxes++
			before.folders += len(defaultFolderDefs())
			before.events++
			before.total++
			if after := read(); after != before {
				t.Fatalf("retry state=%+v want=%+v", after, before)
			}
		})
	}
}
