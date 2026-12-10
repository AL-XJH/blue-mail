package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// publicBaseUrl is compared verbatim against the browser Origin header. Saving it
// with a trailing slash used to 403 every write request, including login.
func TestSettingsNormalizesPublicBaseURL(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	if code := admin.do("POST", "/api/admin/settings", map[string]string{"publicBaseUrl": "https://mail.example.test/"}, nil); code != http.StatusOK {
		t.Fatalf("trailing slash settings update=%d, want 200", code)
	}
	if got := a.config().PublicBaseURL; got != "https://mail.example.test" {
		t.Fatalf("publicBaseUrl=%q, want normalized origin", got)
	}
	for _, bad := range []string{
		"https://mail.example.test/prefix",
		"https://mail.example.test/?probe=1",
		"https://mail.example.test/#fragment",
	} {
		if code := admin.do("POST", "/api/admin/settings", map[string]string{"publicBaseUrl": bad}, nil); code != http.StatusBadRequest {
			t.Fatalf("publicBaseUrl %q accepted with code=%d, want 400", bad, code)
		}
	}
}

// 把「访问地址」清空保存过：存成空串后 crossSiteRequestGuard 对所有带 Origin 的
// 写请求（含 /api/auth/login）返回 403，且 DB 值启动时覆盖 env，重启不自愈。
// 留空必须按「不修改」处理，并保留按 publicHostname 回退的兜底。
func TestClearingPublicBaseURLKeepsExistingOrigin(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) {
		cfg.PublicBaseURL = "https://mail.example.test"
		cfg.AllowInsecureHTTP = false
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	if code := admin.do("POST", "/api/admin/settings", map[string]string{"publicBaseUrl": "  "}, nil); code != http.StatusOK {
		t.Fatalf("clearing publicBaseUrl code=%d, want 200", code)
	}
	if got := a.config().PublicBaseURL; got != "https://mail.example.test" {
		t.Fatalf("publicBaseUrl=%q after blank save, want the previous origin", got)
	}
	// 浏览器同源写请求必须还能进到登录逻辑（401 而不是 403）。
	req, _ := http.NewRequest("POST", ts.URL+"/api/auth/login", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://mail.example.test")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		t.Fatal("same-origin write still rejected after saving a blank publicBaseUrl")
	}
}

// 存量配置里 publicBaseUrl 已经是空串时（老 DB / 手改 env），守卫要退回
// publicHostname，不能把整站写请求锁死；非本域名仍然拒绝。
func TestCrossSiteGuardFallsBackToPublicHostnameWhenBaseURLEmpty(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) {
		cfg.PublicBaseURL = ""
		cfg.AllowInsecureHTTP = false
	})
	if !a.allowedCORSOrigin("https://mail.example.test") {
		t.Fatal("empty publicBaseUrl must fall back to publicHostname")
	}
	if a.allowedCORSOrigin("https://www.mail.example.test") {
		t.Fatal("sibling subdomain must stay rejected")
	}
	if a.allowedCORSOrigin("http://mail.example.test") {
		t.Fatal("plain http must not match an https hostname")
	}
}

func TestCrossSiteGuardAcceptsPublicBaseURLWithTrailingSlash(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) {
		cfg.PublicBaseURL = "https://mail.example.test/"
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()

	// Same origin the browser actually sends: must reach the login handler.
	req, _ := http.NewRequest("POST", ts.URL+"/api/auth/login", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://mail.example.test")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		t.Fatalf("same-origin login rejected with trailing-slash base URL")
	}

	// A sibling subdomain must still be rejected.
	req, _ = http.NewRequest("POST", ts.URL+"/api/auth/login", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://www.mail.example.test")
	req.Header.Set("Sec-Fetch-Site", "same-site")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("sibling subdomain login code=%d, want 403", resp.StatusCode)
	}
}

// 管理员把「访问地址」写成 https://mail.example.test:443（文档/地址栏里常见的
// 显式默认端口）时，旧代码把 :443 原样存库；CSRF 守卫拿浏览器 Origin（永远不带
// 默认端口）逐字比较，之后所有带 Origin 的写请求（含登录）403，而且 DB 值在启动
// 时覆盖 env，重启不自愈——与结尾斜杠那次锁死同类。
func TestSettingsNormalizesDefaultPortInPublicBaseURL(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	if code := admin.do("POST", "/api/admin/settings", map[string]string{"publicBaseUrl": "https://mail.example.test:443"}, nil); code != http.StatusOK {
		t.Fatalf("default-port settings update=%d, want 200", code)
	}
	if got := a.config().PublicBaseURL; got != "https://mail.example.test" {
		t.Fatalf("publicBaseUrl=%q, want the origin without the default port", got)
	}

	// 浏览器发的同源 Origin 不带 :443，必须放行。
	req, _ := http.NewRequest("POST", ts.URL+"/api/auth/login", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://mail.example.test")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		t.Fatal("same-origin login rejected after saving an explicit :443 base URL")
	}

	// 非默认端口不是等价物：必须保留，并且只认带端口的 Origin。
	if code := admin.do("POST", "/api/admin/settings", map[string]string{"publicBaseUrl": "https://mail.example.test:8443"}, nil); code != http.StatusOK {
		t.Fatalf("non-default port settings update=%d, want 200", code)
	}
	if got := a.config().PublicBaseURL; got != "https://mail.example.test:8443" {
		t.Fatalf("publicBaseUrl=%q, want the explicit non-default port kept", got)
	}
	for origin, wantForbidden := range map[string]bool{
		"https://mail.example.test":      true,
		"https://mail.example.test:8443": false,
	} {
		req, _ := http.NewRequest("POST", ts.URL+"/api/auth/login", nil)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.StatusCode == http.StatusForbidden; got != wantForbidden {
			t.Fatalf("origin %q forbidden=%v, want %v (code=%d)", origin, got, wantForbidden, resp.StatusCode)
		}
	}
}

// 老配置/手改 .env 里已经存了带默认端口的地址时也不能把管理员锁在门外：
// 比较 Origin 时把缺失端口补成 scheme 默认值再比。
func TestCrossSiteGuardAcceptsLegacyBaseURLWithDefaultPort(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.PublicBaseURL = "https://mail.example.test:443" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()

	req, _ := http.NewRequest("POST", ts.URL+"/api/auth/login", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://mail.example.test")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		t.Fatal("same-origin login rejected with a legacy :443 base URL")
	}
}

// 访问地址没有写进 publicBaseUrl（例如用 IP 打开，或安装时填的域名与实际访问不同）时，
// 与请求 Host 同主机名的 Origin 不是跨站请求，登录不能被挡成 403。兄弟子域名仍然拒绝。
func TestCrossSiteGuardAcceptsOriginMatchingRequestHost(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.PublicBaseURL = "http://mail.example.test" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	send := func(host, origin string) int {
		req, _ := http.NewRequest("POST", ts.URL+"/api/auth/login", strings.NewReader("{}"))
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := send("203.0.113.9", "http://203.0.113.9:18099"); code == http.StatusForbidden {
		t.Fatal("same-host origin with a port was rejected")
	}
	if code := send("mail.example.test", "https://www.mail.example.test"); code != http.StatusForbidden {
		t.Fatalf("sibling origin code=%d, want 403", code)
	}
}
