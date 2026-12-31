package app

import (
	"crypto/tls"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
)

// The session cookie's Secure flag follows the protocol the request arrived on.
// Here publicBaseUrl is https while the browser reaches the server over plain
// http, which is the IP-access case before any certificate exists. A Secure
// cookie is never stored for an http URL, so the login would look successful
// and the next request would be anonymous. The login must not set Secure.
func TestHTTPRequestSessionCookieOmitsSecureWhenBaseURLIsHTTPS(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) {
		cfg.PublicBaseURL = "https://mail.example.test"
		cfg.AllowInsecureHTTP = false
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	response, err := client.Post(ts.URL+"/api/auth/login", "application/json", strings.NewReader(`{"email":"admin@blue-mail.local","password":"ChangeMe123!"}`))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login: %d", response.StatusCode)
	}
	found := false
	for _, cookie := range response.Cookies() {
		if cookie.Name == a.config().CookieName {
			found = true
			if cookie.Secure {
				t.Fatal("session cookie carries Secure although the request arrived over http")
			}
			if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" {
				t.Fatal("unexpected session cookie attributes")
			}
		}
	}
	if !found {
		t.Fatal("missing session cookie")
	}
	response, err = client.Get(ts.URL + "/api/me")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("me with the login cookie: %d, want 200", response.StatusCode)
	}
}

// Behind a trusted reverse proxy, the protocol comes from the rightmost
// X-Forwarded-Proto entry, which the nearest proxy appended. Without a trusted
// proxy the header is ignored, because a direct client could mismatch it.
func TestSessionCookieSecureFollowsRequestProtocol(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted int
		tls     bool
		proto   string
		secure  bool
	}{
		{name: "plain http, no proxy", trusted: 0, secure: false},
		{name: "terminated TLS here", trusted: 0, tls: true, secure: true},
		{name: "forwarded https behind trusted proxy", trusted: 1, proto: "https", secure: true},
		{name: "forwarded http behind trusted proxy", trusted: 1, proto: "http", secure: false},
		{name: "forged https without trusted proxy", trusted: 0, proto: "https", secure: false},
		{name: "chain ends in http", trusted: 1, proto: "https, http", secure: false},
		{name: "chain ends in https", trusted: 1, proto: "http, https", secure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAppWithConfigValue(Config{PublicBaseURL: "http://mail.example.test", TrustedProxyCount: tc.trusted})
			req := httptest.NewRequest(http.MethodPost, "http://mail.example.test/api/auth/login", nil)
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			if tc.proto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.proto)
			}
			if got := a.secureCookieFor(req); got != tc.secure {
				t.Fatalf("secureCookieFor=%v, want %v", got, tc.secure)
			}
		})
	}
}
