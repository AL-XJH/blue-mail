package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDomainCreateErrorsAcrossRoutes(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	api := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "domains", []string{"domains:write"})}
	if _, err := a.db.Exec("CREATE TRIGGER reject_domain BEFORE INSERT ON domains WHEN NEW.name='failure.example' BEGIN SELECT RAISE(ABORT,'private database detail'); END"); err != nil {
		t.Fatal(err)
	}
	for route, client := range map[string]*testClient{"/api/admin/domains": admin, "/api/open/v1/domains": api, "/api/open/domains": api} {
		for name, want := range map[string]int{"BLUE-MAIL.local": http.StatusBadRequest, "invalid": http.StatusBadRequest, "failure.example": http.StatusInternalServerError} {
			var response map[string]any
			code := client.do("POST", route, map[string]string{"name": name}, &response)
			body := jsonEncode(response)
			if code != want || strings.Contains(body, "private database detail") || strings.Contains(body, "UNIQUE constraint") {
				t.Errorf("%s %s returned %d %s", route, name, code, body)
			}
		}
	}
}

func TestDomainWritesRecheckRouteCredential(t *testing.T) {
	for _, action := range []string{"create", "update", "delete", "collection"} {
		t.Run(action, func(t *testing.T) {
			a, admin, box := newAdminPaginationTest(t)
			d := createTestDomain(t, admin, "original.example")
			token := createTestAPITokenWithScopes(t, admin, "domains", []string{"domains:write"})
			for _, api := range []bool{true, false} {
				prefix := "/api/admin/domains"
				if api {
					prefix = "/api/open/v1/domains"
				}
				method, path, body := "POST", prefix+"/"+d.ID, jsonEncode(map[string]string{"status": "disabled"})
				switch action {
				case "create":
					path, body = prefix, jsonEncode(map[string]string{"name": "new.example"})
				case "delete":
					method, body = "DELETE", ""
				case "collection":
					path += "/collection"
					body = jsonEncode(domainCollection{Enabled: true, TargetMailboxID: box.ID})
				}
				instance := interleaveBeforeTransaction(t, a, func() {
					var err error
					if api {
						_, err = a.db.Exec("UPDATE api_tokens SET scopes_json=? WHERE token_hash=?", jsonEncode([]string{"domains:read"}), hashToken(token))
					} else {
						_, err = a.db.Exec("DELETE FROM sessions WHERE token_hash=?", hashToken(admin.cookie.Value))
					}
					if err != nil {
						t.Fatal(err)
					}
				})
				req := httptest.NewRequest(method, path, strings.NewReader(body))
				req.AddCookie(admin.cookie)
				want := http.StatusUnauthorized
				if api {
					req.Header.Set("Authorization", "Bearer "+token)
					want = http.StatusForbidden
				}
				w := httptest.NewRecorder()
				instance.Router().ServeHTTP(w, req)
				if w.Code != want {
					t.Fatalf("%s got %d, want %d", path, w.Code, want)
				}
				var original, created, collection, audit int
				if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM domains WHERE id=? AND status='active'),(SELECT COUNT(*) FROM domains WHERE name='new.example'),(SELECT COUNT(*) FROM domain_collections),(SELECT COUNT(*) FROM domain_collection_audit)", d.ID).Scan(&original, &created, &collection, &audit); err != nil || original != 1 || created+collection+audit != 0 {
					t.Fatalf("changed domain or collection rows after rejected write: %d %d %d %d %v", original, created, collection, audit, err)
				}
			}
		})
	}
}
