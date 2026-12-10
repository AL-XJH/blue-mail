package app

import (
	"net/http"
	"testing"
)

// LQ-032：空串必须继续表示「不修改」，否则编辑其它设置会顺手清掉口令；
// 退役凭据只能通过 clearSecrets 显式删除。
func TestSettingsSecretClearPaths(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	var settings SystemSettings
	if code := admin.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("get settings=%d", code)
	}

	// 1) 覆盖：非空值照旧写入。
	update := systemSettingsPayload(settings)
	update["smtpPassword"] = "first-secret"
	if code := admin.do("POST", "/api/admin/settings", update, nil); code != http.StatusOK {
		t.Fatalf("set smtpPassword=%d", code)
	}
	if got := a.config().SMTPPassword; got != "first-secret" {
		t.Fatalf("SMTPPassword=%q, want first-secret", got)
	}

	// 2) 留空不变。
	update = systemSettingsPayload(settings)
	update["smtpPassword"] = ""
	if code := admin.do("POST", "/api/admin/settings", update, nil); code != http.StatusOK {
		t.Fatalf("blank smtpPassword=%d", code)
	}
	if got := a.config().SMTPPassword; got != "first-secret" {
		t.Fatalf("blank overwrite cleared the secret: %q", got)
	}

	// 3) 显式清除：内存配置与 system_settings 都要空。
	update = systemSettingsPayload(settings)
	update["clearSecrets"] = []string{"smtpPassword"}
	if code := admin.do("POST", "/api/admin/settings", update, nil); code != http.StatusOK {
		t.Fatalf("clear smtpPassword=%d", code)
	}
	if got := a.config().SMTPPassword; got != "" {
		t.Fatalf("SMTPPassword after clear=%q", got)
	}
	var stored string
	if err := a.db.QueryRow(`SELECT value FROM system_settings WHERE key='smtpPassword'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "" {
		t.Fatalf("smtpPassword still persisted: %q", stored)
	}

	// 4) 未知字段报错，避免前端拼错名字后以为清掉了。
	update = systemSettingsPayload(settings)
	update["clearSecrets"] = []string{"smtpPasswrod"}
	if code := admin.do("POST", "/api/admin/settings", update, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown clearSecrets key=%d, want 400", code)
	}

	// 5) 功能启用中不能清除它依赖的密钥。
	update = systemSettingsPayload(settings)
	update["turnstileEnabled"] = true
	update["turnstileSiteKey"] = "site-key"
	update["turnstileSecretKey"] = "turnstile-secret"
	if code := admin.do("POST", "/api/admin/settings", update, nil); code != http.StatusOK {
		t.Fatalf("enable turnstile=%d", code)
	}
	if got := a.config().TurnstileSecretKey; got != "turnstile-secret" {
		t.Fatalf("TurnstileSecretKey=%q", got)
	}
	var enabled SystemSettings
	if code := admin.do("GET", "/api/admin/settings", nil, &enabled); code != http.StatusOK {
		t.Fatalf("get settings after enable=%d", code)
	}
	update = systemSettingsPayload(enabled)
	update["turnstileSecretKey"] = ""
	update["clearSecrets"] = []string{"turnstileSecretKey"}
	if code := admin.do("POST", "/api/admin/settings", update, nil); code != http.StatusBadRequest {
		t.Fatalf("clearing live turnstile secret=%d, want 400", code)
	}
	if got := a.config().TurnstileSecretKey; got != "turnstile-secret" {
		t.Fatalf("rejected clear still wiped the secret: %q", got)
	}
}
