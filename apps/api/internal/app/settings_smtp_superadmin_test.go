package app

import (
	"net/http"
	"testing"
)

// SMTP 中继参数决定所有外域邮件的去向：只持有 admin.settings.update 的委派
// 管理员把 host 指到自己的服务器，就能收到全站出站邮件（含正文与收件人）。
// 与注册入口同一口径，属于超级管理员专属。
func TestSMTPRelaySettingsRequireSuperAdmin(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	group := createAssignableGroup(t, admin, "SMTP 中继操作员", []string{PermissionSettingsView, PermissionSettingsUpdate})
	var operator AdminUser
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "smtp-op@example.net", "displayName": "SMTP Op", "role": "user",
		"password": "Password123!", "permissionGroupIds": []string{group.ID},
	}, &operator); code != http.StatusCreated {
		t.Fatalf("create operator=%d", code)
	}
	ops := &testClient{t: t, server: admin.server}
	if code := ops.do("POST", "/api/auth/login", map[string]string{"email": "smtp-op@example.net", "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("operator login=%d", code)
	}
	var settings SystemSettings
	if code := ops.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("operator get settings=%d", code)
	}
	beforeHost, beforePort, beforeUser := a.config().SMTPHost, a.config().SMTPPort, a.config().SMTPUsername

	var body map[string]any
	update := systemSettingsPayload(settings)
	update["smtpHost"] = "smtp.attacker.test"
	update["smtpRequireTls"] = true
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegated admin changing smtpHost=%d body=%v, want 403", code, body)
	}
	update = systemSettingsPayload(settings)
	update["smtpPort"] = "2525"
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegated admin changing smtpPort=%d, want 403", code)
	}
	update = systemSettingsPayload(settings)
	update["smtpUsername"] = "relay-user"
	update["smtpRequireTls"] = true
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegated admin changing smtpUsername=%d, want 403", code)
	}
	update = systemSettingsPayload(settings)
	update["smtpPassword"] = "relay-password"
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegated admin changing smtpPassword=%d, want 403", code)
	}
	if got := a.config(); got.SMTPHost != beforeHost || got.SMTPPort != beforePort || got.SMTPUsername != beforeUser {
		t.Fatalf("rejected SMTP update was partially applied: host=%q port=%q user=%q", got.SMTPHost, got.SMTPPort, got.SMTPUsername)
	}
	if a.config().SMTPPassword != "" {
		t.Fatal("rejected SMTP password reached the running config")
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
	update["smtpHost"] = "relay.example.test"
	update["smtpRequireTls"] = true
	if code := admin.do("POST", "/api/admin/settings", update, &settings); code != http.StatusOK {
		t.Fatalf("super admin changing smtpHost=%d", code)
	}
	if a.config().SMTPHost != "relay.example.test" {
		t.Fatalf("super admin smtpHost=%q, want relay.example.test", a.config().SMTPHost)
	}
}
