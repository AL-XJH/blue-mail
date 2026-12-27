package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminAliasUpdateRejectsStaleSnapshot(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	var item Alias
	if status := admin.do("POST", "/api/admin/aliases", map[string]string{"domainId": box.DomainID, "source": "team", "destination": "old@example.org"}, &item); status != http.StatusCreated {
		t.Fatal(status)
	}
	instance := interleaveBeforeTransaction(t, a, func() {
		if _, err := a.db.Exec("UPDATE aliases SET destination='new@example.org' WHERE id=?", item.ID); err != nil {
			t.Fatal(err)
		}
	})
	req := httptest.NewRequest("POST", "/api/admin/aliases/"+item.ID, strings.NewReader(jsonEncode(map[string]bool{"enabled": false})))
	req.AddCookie(admin.cookie)
	w := httptest.NewRecorder()
	instance.Router().ServeHTTP(w, req)
	var destination string
	var enabled int
	if err := a.db.QueryRow("SELECT destination, enabled FROM aliases WHERE id=?", item.ID).Scan(&destination, &enabled); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusConflict || destination != "new@example.org" || enabled != 1 {
		t.Fatalf("stale write returned %d, destination=%q enabled=%d", w.Code, destination, enabled)
	}
	if _, err := a.db.Exec("CREATE TRIGGER block_alias_update BEFORE UPDATE ON aliases BEGIN SELECT RAISE(ABORT,'write failed'); END"); err != nil {
		t.Fatal(err)
	}
	if status := admin.do("POST", "/api/admin/aliases/"+item.ID, map[string]bool{"enabled": false}, nil); status != http.StatusInternalServerError {
		t.Fatalf("write failure returned %d", status)
	}
}

func TestAdminAliasValidatesEachAddressWithoutSilentRewrite(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	const route = "/api/admin/aliases"
	var item Alias
	good := "first@example.org, Second+tag@example.org"
	if status := admin.do("POST", route, map[string]string{"domainId": box.DomainID, "source": " Sales ", "destination": good}, &item); status != http.StatusCreated || item.Source != "sales@blue-mail.local" || item.Destination != "first@example.org,second+tag@example.org" {
		t.Fatalf("multiple recipients: %d %+v", status, item)
	}
	for _, bad := range []struct{ field, value string }{
		{"source", "a b"}, {"source", ".team@blue-mail.local"}, {"source", "one@two@blue-mail.local"}, {"source", "ops@example.org"},
		{"destination", "abc def@example.org"}, {"destination", "a@example.org, .sales@example.org"}, {"destination", "good@example.org,broken"}, {"destination", "a@example.org,,b@example.org"}, {"destination", "a@"},
	} {
		create := map[string]string{"domainId": box.DomainID, "source": "support", "destination": good}
		create[bad.field] = bad.value
		if status := admin.do("POST", route, create, nil); status != http.StatusBadRequest {
			t.Errorf("create with %s=%q: %d", bad.field, bad.value, status)
		}
		if status := admin.do("POST", route+"/"+item.ID, map[string]string{bad.field: bad.value}, nil); status != http.StatusBadRequest {
			t.Errorf("update with %s=%q: %d", bad.field, bad.value, status)
		}
	}
	var after Alias
	if status := admin.do("POST", route+"/"+item.ID, map[string]bool{"enabled": false}, &after); status != http.StatusOK || after.Enabled || after.Source != item.Source || after.Destination != item.Destination {
		t.Fatalf("toggle lost addresses: %d %+v", status, after)
	}
	if _, err := a.db.Exec("UPDATE aliases SET destination='old@' WHERE id=?", item.ID); err != nil {
		t.Fatal(err)
	}
	if status := admin.do("POST", route+"/"+item.ID, map[string]bool{"enabled": true}, nil); status != http.StatusBadRequest {
		t.Fatal("enabled invalid legacy address", status)
	}
	if status := admin.do("POST", route+"/"+item.ID, map[string]bool{"enabled": false}, nil); status != http.StatusOK {
		t.Fatal("cannot disable invalid legacy address", status)
	}
}

func TestMailboxCreationRejectsExistingAliasAcrossRoutes(t *testing.T) {
	a, admin, user, owner, domain := setupQuotaTest(t)
	if code := admin.do("POST", "/api/admin/aliases", map[string]string{"domainId": domain.ID, "source": "reserved-alias", "destination": "other@example.test"}, nil); code != http.StatusCreated {
		t.Fatal(code)
	}
	if code := applyMailbox(t, user, domain.ID, "reserved-alias"); code != http.StatusConflict {
		t.Fatal("apply", code)
	}
	payload := map[string]string{"domainId": domain.ID, "localPart": "reserved-alias", "userId": owner.ID}
	if code := admin.do("POST", "/api/admin/mailboxes", payload, nil); code != http.StatusConflict {
		t.Fatal("admin", code)
	}
	api := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "alias", []string{"mailboxes:write"})}
	delete(payload, "userId")
	payload["password"] = "Password123!"
	if code := api.do("POST", "/api/open/v1/mailboxes", payload, nil); code != http.StatusConflict {
		t.Fatal("open", code)
	}
	var count int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM mailboxes WHERE address=?)+(SELECT COUNT(*) FROM users WHERE email=?)", "reserved-alias@quota.test", "reserved-alias@quota.test").Scan(&count); err != nil || count != 0 {
		t.Fatal("partial creation", count, err)
	}
}

func TestOpenAPIAliasBearerCRUD(t *testing.T) {
	_, admin, box := newAdminPaginationTest(t)
	api := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "aliases", []string{"aliases:read", "aliases:write"})}
	const route = "/api/open/v1/aliases"
	var item Alias
	if code := api.do("POST", route, map[string]string{"domainId": box.DomainID, "source": "team", "destination": "test@example.org"}, &item); code != 201 || item.ID == "" {
		t.Fatal("create", code, item)
	}
	path := route + "/" + item.ID
	if code := api.do("POST", path, map[string]bool{"enabled": false}, nil); code != 200 {
		t.Fatal("update", code)
	}
	if code := api.do("GET", path, nil, &item); code != 200 || item.Enabled || item.Destination != "test@example.org" {
		t.Fatal("read", code, item)
	}
	if code := api.do("DELETE", path, nil, nil); code != 200 {
		t.Fatal("delete", code)
	}
	if code := api.do("GET", path, nil, nil); code != 404 {
		t.Fatal("deleted alias", code)
	}
}

func TestOpenAPIAliasRechecksBearerDespiteCookie(t *testing.T) {
	for _, tc := range []struct {
		method, change string
		want           int
	}{
		{"POST", "disabled=1", 401},
		{"DELETE", `scopes_json='["aliases:read"]'`, 403},
	} {
		t.Run(tc.method, func(t *testing.T) {
			a, admin, box := newAdminPaginationTest(t)
			var item Alias
			if status := admin.do("POST", "/api/admin/aliases", map[string]string{"domainId": box.DomainID, "source": "team", "destination": "test@example.org"}, &item); status != 201 {
				t.Fatal(status)
			}
			token := createTestAPITokenWithScopes(t, admin, "aliases", []string{"aliases:write"})
			instance := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec("UPDATE api_tokens SET "+tc.change+" WHERE token_hash=?", hashToken(token)); err != nil {
					t.Fatal(err)
				}
			})
			r := httptest.NewRequest(tc.method, "/api/open/v1/aliases/"+item.ID, strings.NewReader(`{"enabled":false}`))
			r.AddCookie(admin.cookie)
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, r)
			var enabled int
			if err := a.db.QueryRow("SELECT enabled FROM aliases WHERE id=?", item.ID).Scan(&enabled); err != nil || enabled != 1 || w.Code != tc.want {
				t.Fatalf("status=%d enabled=%d err=%v body=%s", w.Code, enabled, err, w.Body.String())
			}
		})
	}
}
