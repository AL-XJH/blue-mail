package app

import (
	"net/http"
	"testing"
)

// allowInsecureHttp / publicBaseUrl / publicHostname 与 SMTP 中继、注册开关
// 同属实例级安全边界：只持有 admin.settings.view+update 的委派管理员不能改。
func TestTransportSecuritySettingsRequireSuperAdmin(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	group := createAssignableGroup(t, admin, "传输设置操作员", []string{PermissionSettingsView, PermissionSettingsUpdate})
	var operator AdminUser
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "transport-op@example.net", "displayName": "Transport Op", "role": "user",
		"password": "Password123!", "permissionGroupIds": []string{group.ID},
	}, &operator); code != http.StatusCreated {
		t.Fatalf("create operator=%d", code)
	}
	ops := &testClient{t: t, server: admin.server}
	if code := ops.do("POST", "/api/auth/login", map[string]string{"email": "transport-op@example.net", "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("operator login=%d", code)
	}
	var settings SystemSettings
	if code := ops.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("operator get settings=%d", code)
	}
	before := a.config()

	var body map[string]any
	update := systemSettingsPayload(settings)
	update["allowInsecureHttp"] = true
	update["publicBaseUrl"] = "http://mail.example.test"
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegated allowInsecureHttp=%d body=%v, want 403", code, body)
	}
	update = systemSettingsPayload(settings)
	update["publicBaseUrl"] = "https://other.example.test"
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegated publicBaseUrl=%d, want 403", code)
	}
	update = systemSettingsPayload(settings)
	update["publicHostname"] = "other.example.test"
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegated publicHostname=%d, want 403", code)
	}
	if got := a.config(); got.AllowInsecureHTTP != before.AllowInsecureHTTP ||
		got.PublicBaseURL != before.PublicBaseURL || got.PublicHostname != before.PublicHostname {
		t.Fatalf("rejected transport update was partially applied: %+v", got)
	}

	// 无关设置项仍可保存。
	update = systemSettingsPayload(settings)
	update["catchAllEnabled"] = !settings.CatchAllEnabled
	if code := ops.do("POST", "/api/admin/settings", update, &settings); code != http.StatusOK {
		t.Fatalf("operator saving unrelated settings=%d", code)
	}

	// 超管可以改。
	if code := admin.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("admin get settings=%d", code)
	}
	update = systemSettingsPayload(settings)
	update["allowInsecureHttp"] = true
	update["publicBaseUrl"] = "http://mail.example.test"
	if code := admin.do("POST", "/api/admin/settings", update, &settings); code != http.StatusOK {
		t.Fatalf("superadmin allowInsecureHttp=%d", code)
	}
}
