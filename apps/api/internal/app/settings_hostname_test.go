package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// publicHostname 会进 EHLO、出站 Message-ID 的域名部分、以及域名管理页生成的
// DNS 记录名。管理员把「邮件主机名」填成带端口的地址（或带空格、@、中文）时
// 旧代码原样落库并提示已保存，之后外发邮件的 `Message-ID: <…@host:25>` 与
// EHLO 都不合法，问题要到收件方退信才暴露。
func TestSettingsRejectsHostnameWithPortOrSpaces(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	before := a.config().PublicHostname
	for _, bad := range []string{
		"mail.example.test:25",
		"mail example.test",
		"mail@example.test",
		"邮件.example.test",
		"mail..example.test",
	} {
		if code := admin.do("POST", "/api/admin/settings", map[string]string{"publicHostname": bad}, nil); code != http.StatusBadRequest {
			t.Fatalf("publicHostname %q accepted with code=%d, want 400", bad, code)
		}
	}
	if got := a.config().PublicHostname; got != before {
		t.Fatalf("rejected hostnames still changed the config: %q -> %q", before, got)
	}

	// 正常域名与 IP 字面量（内网部署）必须照旧可保存。
	for _, good := range []string{"mail.example.test", "192.0.2.10"} {
		if code := admin.do("POST", "/api/admin/settings", map[string]string{"publicHostname": good}, nil); code != http.StatusOK {
			t.Fatalf("publicHostname %q rejected with code=%d, want 200", good, code)
		}
		if got := a.config().PublicHostname; got != good {
			t.Fatalf("publicHostname=%q, want %q", got, good)
		}
	}
}

func TestSettingsPublicBaseURLBrowserOrigin(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	const path = "/api/admin/settings"
	save := func(value string) int {
		t.Helper()
		return admin.do("POST", path, map[string]string{"publicBaseUrl": value}, nil)
	}
	for _, tc := range []struct{ input, origin string }{
		{"https://mail.example.test:00443/", "https://mail.example.test"},
		{"https://mail.example.test:08443", "https://mail.example.test:8443"},
		{"https://[2001:0db8:0:0:0:0:0:1]:443", "https://[2001:db8::1]"},
		{"https://bücher.example:8080", "https://xn--bcher-kva.example:8080"},
	} {
		if code := save(tc.input); code != 200 || a.config().PublicBaseURL != tc.origin || !a.allowedCORSOrigin(tc.origin) {
			t.Errorf("save %q status=%d, origin=%q want %q", tc.input, code, a.config().PublicBaseURL, tc.origin)
		}
	}
	before := a.config().PublicBaseURL
	for _, raw := range []string{"https://:443", "https://example.test:65536", "https://example.test:0", "https://[mail.example.test]", "https://[fe80::1%25eth0]"} {
		if code := save(raw); code != 400 || a.config().PublicBaseURL != before {
			t.Errorf("invalid origin %q returned %d or changed settings", raw, code)
		}
	}
	if err := a.loadPersistedSystemSettings(t.Context()); err != nil || a.config().PublicBaseURL != before {
		t.Fatalf("reloaded origin=%q err=%v", a.config().PublicBaseURL, err)
	}
}
