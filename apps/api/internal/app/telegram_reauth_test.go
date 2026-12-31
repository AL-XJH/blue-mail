package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// LQ-050：Telegram 设置是「把邮件持续外发到第三方」的持久化通道，改目标
// 必须再过一次当前密码，光有会话不算本人。只停用保持免密，便于被改动时
// 立刻掐断。
func TestTelegramSettingsChangeRequiresCurrentPassword(t *testing.T) {
	a := newTelegramTestApp(t)
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = io.WriteString(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL
	_, client := loginTelegramTestAdmin(t, a)

	configured := func() bool {
		t.Helper()
		var settings TelegramSettings
		if code := client.do("GET", "/api/me/telegram", nil, &settings); code != http.StatusOK {
			t.Fatalf("get settings code=%d", code)
		}
		return settings.Configured
	}

	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": testTelegramBotToken, "chatId": "-1001234567890", "enabled": true,
	}, nil); code != http.StatusUnauthorized {
		t.Fatalf("first save without password code=%d, want 401", code)
	}
	if configured() {
		t.Fatal("settings saved without reauthentication")
	}
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": testTelegramBotToken, "chatId": "-1001234567890", "enabled": true,
		"currentPassword": "wrong-password",
	}, nil); code != http.StatusUnauthorized {
		t.Fatalf("save with wrong password code=%d, want 401", code)
	}
	if configured() {
		t.Fatal("settings saved with a wrong current password")
	}

	var saved TelegramSettings
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": testTelegramBotToken, "chatId": "-1001234567890", "enabled": true,
		"currentPassword": "ChangeMe123!",
	}, &saved); code != http.StatusOK {
		t.Fatalf("save with password code=%d", code)
	}
	if !saved.Configured || !saved.Enabled {
		t.Fatalf("saved settings=%+v", saved)
	}

	// 停用：不改目标、只关开关，必须免密成功（他人持有的会话也要能掐断外发）。
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": "", "chatId": "-1001234567890", "enabled": false,
	}, &saved); code != http.StatusOK || saved.Enabled {
		t.Fatalf("disable without password code=%d settings=%+v", code, saved)
	}

	// 重新启用 = 重新打开外发通道，要密码。
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": "", "chatId": "-1001234567890", "enabled": true,
	}, nil); code != http.StatusUnauthorized {
		t.Fatalf("re-enable without password code=%d, want 401", code)
	}
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": "", "chatId": "-1001234567890", "enabled": true, "currentPassword": "ChangeMe123!",
	}, &saved); code != http.StatusOK || !saved.Enabled {
		t.Fatalf("re-enable with password code=%d settings=%+v", code, saved)
	}

	// 改聊天 ID（同一个 token）= 把邮件改发到别处，要密码。
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": "", "chatId": "-1009999999999", "enabled": true,
	}, nil); code != http.StatusUnauthorized {
		t.Fatalf("change chat id without password code=%d, want 401", code)
	}
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": "", "chatId": "-1009999999999", "enabled": true, "currentPassword": "ChangeMe123!",
	}, &saved); code != http.StatusOK || saved.ChatID != "-1009999999999" {
		t.Fatalf("change chat id with password code=%d settings=%+v", code, saved)
	}
}
