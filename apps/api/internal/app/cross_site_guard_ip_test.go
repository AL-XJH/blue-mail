package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// postLoginWithOrigin sends a login the way a browser does from a page served by
// this instance: the Host header is the address the user typed, and Origin repeats
// it with the scheme and port.
func postLoginWithOrigin(t *testing.T, serverURL, host, origin string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, serverURL+"/api/auth/login", strings.NewReader(`{"email":"admin@blue-mail.local","password":"ChangeMe123!"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// With no domain configured, the admin reaches the site at http://IP:28369. The
// configured publicBaseUrl does not match that address, so the guard must accept
// the same-host Origin on its own, port included, or login returns 403.
func TestCrossSiteGuardAcceptsIPOriginWithPort(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) {
		cfg.PublicHostname = ""
		cfg.PublicBaseURL = ""
		cfg.AllowInsecureHTTP = false
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()

	if code := postLoginWithOrigin(t, ts.URL, "203.0.113.5:28369", "http://203.0.113.5:28369"); code != http.StatusOK {
		t.Fatalf("login from http://203.0.113.5:28369 code=%d, want 200", code)
	}
}

// Sibling subdomains and other hosts stay rejected even when they look close to
// the request host. Only an exact host match passes.
func TestCrossSiteGuardRejectsSiblingAndForeignOrigins(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) {
		cfg.PublicHostname = "mail.example.test"
		cfg.PublicBaseURL = "https://mail.example.test"
		cfg.AllowInsecureHTTP = false
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()

	for _, tc := range []struct {
		name   string
		host   string
		origin string
	}{
		{"sibling subdomain of the configured domain", "mail.example.test", "https://www.mail.example.test"},
		{"sibling subdomain with port", "mail.example.test:8443", "https://www.mail.example.test:8443"},
		{"foreign host against an IP request", "203.0.113.5:28369", "https://evil.example.test"},
		{"neighbouring IP", "203.0.113.5:28369", "http://203.0.113.6:28369"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code := postLoginWithOrigin(t, ts.URL, tc.host, tc.origin); code != http.StatusForbidden {
				t.Fatalf("origin %s host %s code=%d, want 403", tc.origin, tc.host, code)
			}
		})
	}
}

// originHostMatchesRequest compares only the host. The port is ignored on the
// request side because a reverse proxy sets Host from $host, which carries none.
func TestOriginHostMatchesRequest(t *testing.T) {
	for _, tc := range []struct {
		origin, host string
		want         bool
	}{
		{"http://203.0.113.5:28369", "203.0.113.5:28369", true},
		{"http://203.0.113.5:28369", "203.0.113.5", true},
		{"http://[2001:db8::1]:28369", "[2001:db8::1]:28369", true},
		{"https://mail.example.test", "mail.example.test", true},
		{"https://MAIL.example.test", "mail.example.test:443", true},
		{"https://www.mail.example.test", "mail.example.test", false},
		{"http://203.0.113.6:28369", "203.0.113.5:28369", false},
		{"null", "203.0.113.5:28369", false},
		{"ftp://203.0.113.5", "203.0.113.5", false},
		{"https://user@203.0.113.5", "203.0.113.5", false},
		{"http://203.0.113.5:28369/path", "203.0.113.5:28369", false},
	} {
		if got := originHostMatchesRequest(tc.origin, tc.host); got != tc.want {
			t.Errorf("originHostMatchesRequest(%q, %q)=%v, want %v", tc.origin, tc.host, got, tc.want)
		}
	}
}
