package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 站点级双因素开关关掉时 /me/2fa/setup 一律 400，但个人设置页照样渲染「启用」
// 按钮（点开才报错）。公开设置必须把这个开关带出去，前端才能不给死按钮。
func TestPublicSettingsReportsTwoFactorSwitch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}

	type publicSettings struct {
		TwoFactorEnabled bool `json:"twoFactorEnabled"`
	}
	var off publicSettings
	if code := client.do("GET", "/api/public/settings", nil, &off); code != http.StatusOK {
		t.Fatalf("public settings=%d", code)
	}
	if off.TwoFactorEnabled {
		t.Fatalf("public settings reports 2FA on while the site switch is off: %+v", off)
	}

	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	var body map[string]any
	if code := client.do("POST", "/api/me/2fa/setup", map[string]string{"currentPassword": "ChangeMe123!"}, &body); code != http.StatusBadRequest {
		t.Fatalf("2fa setup with the site switch off=%d body=%v, want 400", code, body)
	}

	a.updateConfig(func(cfg *Config) { cfg.TwoFactorEnabled = true })
	var on publicSettings
	if code := client.do("GET", "/api/public/settings", nil, &on); code != http.StatusOK {
		t.Fatalf("public settings after enable=%d", code)
	}
	if !on.TwoFactorEnabled {
		t.Fatalf("public settings still reports 2FA off after enabling: %+v", on)
	}
	var setup struct {
		Secret string `json:"secret"`
	}
	if code := client.do("POST", "/api/me/2fa/setup", map[string]string{"currentPassword": "ChangeMe123!"}, &setup); code != http.StatusOK || setup.Secret == "" {
		t.Fatalf("2fa setup after enabling=%d setup=%+v", code, setup)
	}
}
