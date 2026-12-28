package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Run real cookie/token middleware and the persistence path, supplying a
// completed DNS result so the test never depends on an external resolver.
func TestDNSCheckCommitAfterLookup(t *testing.T) {
	a, admin, mb := newAdminPaginationTest(t)
	token := createTestAPITokenWithScopes(t, admin, "dns", []string{"dns:check"})
	load := func() *Domain {
		t.Helper()
		domain, err := a.domainByID(t.Context(), mb.DomainID)
		if err != nil {
			t.Fatal(err)
		}
		return domain
	}
	save := func(api bool, d *Domain, status string, change func(), want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/", nil)
		middleware := a.requireAuth
		if api {
			middleware = a.requireAPIToken
			req.Header.Set("Authorization", "Bearer "+token)
		} else {
			req.AddCookie(admin.cookie)
		}
		w := httptest.NewRecorder()
		ran := false
		middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ran = true
			if change != nil {
				change()
			}
			a.saveDNSCheck(w, r, d, a.config().PublicHostname, DNSCheckResult{Domain: d.Name, Status: status, Checks: map[string]DNSCheckStatus{"mx": {OK: status == "ok", Message: "checked"}}})
		})).ServeHTTP(w, req)
		if !ran || w.Code != want {
			t.Fatalf("api=%t status=%d want=%d body=%s", api, w.Code, want, w.Body.String())
		}
		if want == 200 {
			var response struct {
				DNSCheckResult
				CheckedAt time.Time
			}
			got := load()
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Domain != d.Name || response.Status != status || response.Checks["mx"].Message != "checked" || got.DNSStatus != status || got.DNSCheckedAt == nil || !response.CheckedAt.Equal(*got.DNSCheckedAt) {
				t.Fatalf("receipt=%s stored=%+v err=%v", w.Body.String(), got, err)
			}
		}
	}
	original := load()
	save(true, original, "error", nil, 200)
	save(false, original, "ok", nil, 409)
	if load().DNSStatus != "error" {
		t.Fatal("old check overwrote newer result")
	}
	save(false, load(), "unknown", nil, 200)
	last := load()
	save(true, last, "ok", func() {
		if _, err := a.db.Exec("UPDATE domains SET dkim_selector='changed' WHERE id=?", mb.DomainID); err != nil {
			t.Fatal(err)
		}
	}, 409)
	save(true, load(), "ok", func() {
		if _, err := a.db.Exec("UPDATE api_tokens SET scopes_json=? WHERE token_hash=?", jsonEncode([]string{"dns:read"}), hashToken(token)); err != nil {
			t.Fatal(err)
		}
	}, 403)
	save(false, load(), "ok", func() {
		if _, err := a.db.Exec("DELETE FROM sessions WHERE token_hash=?", hashToken(admin.cookie.Value)); err != nil {
			t.Fatal(err)
		}
	}, 401)
	if got := load(); got.DNSStatus != last.DNSStatus || got.DNSCheckedAt == nil || !got.DNSCheckedAt.Equal(*last.DNSCheckedAt) {
		t.Fatalf("failed check changed domain: %+v", got)
	}
}

func TestDNSDomainLookupErrors(t *testing.T) {
	a, admin, mb := newAdminPaginationTest(t)
	check := func(id string, want int) {
		t.Helper()
		for endpoint, method := range map[string]string{"dns-records": "GET", "check-dns": "POST"} {
			req := httptest.NewRequest(method, "/api/admin/domains/"+id+"/"+endpoint, nil)
			req.AddCookie(admin.cookie)
			w := httptest.NewRecorder()
			a.Router().ServeHTTP(w, req)
			if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s status=%d %s", endpoint, w.Code, w.Body.String())
			}
		}
	}
	check("missing", 404)
	if _, err := a.db.Exec("ALTER TABLE domains RENAME COLUMN dns_checked_at TO unavailable"); err != nil {
		t.Fatal(err)
	}
	check(mb.DomainID, 500)
}
