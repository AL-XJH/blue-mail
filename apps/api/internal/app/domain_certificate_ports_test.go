package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDomainCertificatePortStatusPermissions(t *testing.T) {
	const path = "/api/admin/domain-certificate/port-status"
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.HTTPPort, c.HTTPSPort, c.PublicHostname = 8081, 8444, "" })
	router := a.Router()
	ts := httptest.NewServer(router)
	defer ts.Close()
	admin := loginAs(t, ts, a.config().AdminEmail, a.config().AdminPassword)
	guest := &testClient{t: t, server: ts}
	if code := guest.do("GET", path, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("guest status=%d", code)
	}
	for _, tc := range []struct {
		name, permission string
		want             int
	}{
		{"reader", PermissionMailRead, http.StatusForbidden},
		{"operator", PermissionAdminOverview, http.StatusForbidden},
		{"viewer", PermissionSettingsView, http.StatusOK},
	} {
		id := createPermissionGroupAsAdmin(t, admin, tc.name, []string{tc.permission})
		email := tc.name + "@example.test"
		createUserWithGroups(t, admin, email, []string{id})
		client := loginAs(t, ts, email, "Password123!")
		if code := client.do("GET", path, nil, nil); code != tc.want {
			t.Errorf("%s status=%d want=%d", tc.name, code, tc.want)
		}
	}
	req := httptest.NewRequest(http.MethodGet, path+"?host=ignored.example.test&port=80", nil)
	req.AddCookie(admin.cookie)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	var got map[string]any
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
		len(got) != 4 || got["httpPort"] != float64(8081) || got["httpsPort"] != float64(8444) || got["http01Available"] != false || got["reason"] != "port_80_required" {
		t.Fatalf("unexpected port status response, HTTP %d", w.Code)
	}
}

func TestDomainCertificatePortStatusNativeConfig(t *testing.T) {
	t.Setenv("BLUE_MAIL_DATA_DIR", t.TempDir())
	t.Setenv("BLUE_MAIL_ADDR", "127.0.0.1:8181")
	t.Setenv("BLUE_MAIL_HTTP_PORT", "65536")
	t.Setenv("BLUE_MAIL_HTTPS_PORT", "0")
	cfg := LoadConfig()
	if cfg.HTTPPort != 80 || cfg.HTTPSPort != 443 || cfg.Addr != "127.0.0.1:8181" {
		t.Fatal("unexpected host port defaults or API listener")
	}
	cfg.HTTPPort = 8080
	for _, host := range []string{"", "mail.blue-mail.local", "localhost", "127.0.0.1", "::1", "mail.example.test:80"} {
		cfg.PublicHostname = host
		a := newTestAppWithConfigValue(cfg)
		got := a.certificatePortStatus(t.Context(), func(context.Context, string, string, bool) error {
			t.Fatal("remapped port must not probe a local or invalid host")
			return nil
		})
		if got.HTTP01Available || got.Reason != "port_80_required" {
			t.Fatalf("unexpected result for %q: %+v", host, got)
		}
	}
}

func TestDomainCertificatePortStatusRecovery(t *testing.T) {
	t.Setenv("BLUE_MAIL_DATA_DIR", t.TempDir())
	t.Setenv("BLUE_MAIL_PUBLIC_HOSTNAME", "mail.example.test")
	for _, direct := range []bool{true, false} {
		if direct {
			t.Setenv("BLUE_MAIL_HTTP_PORT", "")
			t.Setenv("BLUE_MAIL_HTTPS_PORT", "")
		} else {
			t.Setenv("BLUE_MAIL_HTTP_PORT", "8080")
			t.Setenv("BLUE_MAIL_HTTPS_PORT", "8443")
		}
		a := newTestAppWithConfigValue(LoadConfig())
		want := domainCertificatePortStatus{80, 443, false, "challenge_unreachable"}
		if !direct {
			want = domainCertificatePortStatus{8080, 8443, false, "port_80_required"}
		}
		for _, up := range []bool{false, true} {
			got := a.certificatePortStatus(t.Context(), func(_ context.Context, root, host string, local bool) error {
				if root != a.acmeWebroot() || host != "mail.example.test" || local != direct {
					t.Fatal("check did not use configured challenge route")
				}
				if !up {
					return errors.New("unavailable")
				}
				return nil
			})
			if up {
				want.HTTP01Available, want.Reason = true, ""
			}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		}
	}
}
