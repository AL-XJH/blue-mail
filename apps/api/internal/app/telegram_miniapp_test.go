package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// signTelegramInitData 按 Telegram 的算法给测试数据签名。
func signTelegramInitData(t *testing.T, botToken string, values map[string]string) string {
	t.Helper()
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		lines = append(lines, key+"="+values[key])
	}
	secret := hmac.New(sha256.New, []byte("WebAppData"))
	secret.Write([]byte(botToken))
	mac := hmac.New(sha256.New, secret.Sum(nil))
	mac.Write([]byte(strings.Join(lines, "\n")))
	values["hash"] = hex.EncodeToString(mac.Sum(nil))
	query := url.Values{}
	for key, value := range values {
		query.Set(key, value)
	}
	return query.Encode()
}

func TestVerifyTelegramInitData(t *testing.T) {
	const token = "123456:test-token"
	now := time.Unix(1_800_000_000, 0)
	base := map[string]string{
		"auth_date": strconv.FormatInt(now.Unix(), 10),
		"query_id":  "AAH-test",
		"user":      `{"id":636769525,"first_name":"XJH","username":"alxjh"}`,
	}

	user, err := verifyTelegramInitData(signTelegramInitData(t, token, cloneStringMap(base)), token, now)
	if err != nil {
		t.Fatalf("valid init data rejected: %v", err)
	}
	if user.ID != 636769525 || user.Username != "alxjh" {
		t.Fatalf("unexpected user: %+v", user)
	}

	if _, err := verifyTelegramInitData(signTelegramInitData(t, token, cloneStringMap(base)), "999:other-token", now); err == nil {
		t.Fatal("signature from another bot token accepted")
	}

	tampered := cloneStringMap(base)
	signed := signTelegramInitData(t, token, tampered)
	if _, err := verifyTelegramInitData(strings.Replace(signed, "636769525", "636769526", 1), token, now); err == nil {
		t.Fatal("tampered user accepted")
	}

	expired := cloneStringMap(base)
	expired["auth_date"] = strconv.FormatInt(now.Add(-2*time.Hour).Unix(), 10)
	if _, err := verifyTelegramInitData(signTelegramInitData(t, token, expired), token, now); err == nil {
		t.Fatal("expired init data accepted")
	}

	if _, err := verifyTelegramInitData("auth_date="+strconv.FormatInt(now.Unix(), 10), token, now); err == nil {
		t.Fatal("init data without hash accepted")
	}
}

func cloneStringMap(source map[string]string) map[string]string {
	out := make(map[string]string, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

func TestPasswordChangeClearsTelegramBinding(t *testing.T) {
	a := newTelegramTestApp(t)
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL
	_, client := loginTelegramTestAdmin(t, a)
	var saved TelegramSettings
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": testTelegramBotToken, "chatId": "-1001234567890", "enabled": true, "currentPassword": "ChangeMe123!",
	}, &saved); code != http.StatusOK {
		t.Fatalf("save telegram settings code=%d", code)
	}
	if code := client.do("POST", "/api/me/password", map[string]any{
		"currentPassword": "ChangeMe123!", "newPassword": "NewChange123!",
	}, nil); code != http.StatusOK {
		t.Fatalf("change password code=%d", code)
	}
	var bindings int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_settings WHERE user_id=(SELECT id FROM users WHERE email=?)`, a.config().AdminEmail).Scan(&bindings); err != nil || bindings != 0 {
		t.Fatalf("telegram binding survived password change: count=%d err=%v", bindings, err)
	}
}

func TestTelegramMiniAppRejects2FAAndReplay(t *testing.T) {
	a := newTelegramTestApp(t)
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL
	_, client := loginTelegramTestAdmin(t, a)

	const telegramUserID = "636769525"
	var saved TelegramSettings
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": testTelegramBotToken, "chatId": telegramUserID, "enabled": true, "currentPassword": "ChangeMe123!",
	}, &saved); code != http.StatusOK {
		t.Fatalf("save telegram settings code=%d", code)
	}
	a.updateConfig(func(cfg *Config) { cfg.TelegramMiniAppEnabled = true })
	now := a.now().Unix()
	initData := signTelegramInitData(t, testTelegramBotToken, map[string]string{
		"auth_date": strconv.FormatInt(now, 10),
		"query_id":  "AAH-miniapp",
		"user":      `{"id":636769525,"first_name":"XJH","username":"alxjh"}`,
	})
	sessionPayload := map[string]any{"initData": initData}

	if _, err := a.db.Exec(`UPDATE users SET two_factor_enabled=1 WHERE email=?`, a.config().AdminEmail); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/telegram/miniapp/session", sessionPayload, nil); code != http.StatusForbidden {
		t.Fatalf("2FA account miniapp login code=%d, want 403", code)
	}
	if _, err := a.db.Exec(`UPDATE users SET two_factor_enabled=0 WHERE email=?`, a.config().AdminEmail); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/telegram/miniapp/session", sessionPayload, nil); code != http.StatusOK {
		t.Fatalf("miniapp login code=%d, want 200", code)
	}
	replayCode := client.do("POST", "/api/telegram/miniapp/session", sessionPayload, nil)
	if replayCode != http.StatusUnauthorized {
		t.Fatalf("replayed initData code=%d, want 401", replayCode)
	}
}
