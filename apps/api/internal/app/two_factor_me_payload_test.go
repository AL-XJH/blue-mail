package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// 个人页的「启用/关闭双因素」把接口响应整体写进 ["me"] 查询缓存
// （profile.tsx 的 setQueryData(["me"], data)）。如果接口只回 {user}，同一份
// 缓存里的 avatarUrl 与 preferences 会被覆盖掉：头像立刻变回字母占位，
// 「默认显示远程图片」偏好回到关闭，直到下次重新拉 /api/me。
// 响应必须与 GET /api/me 同形。
func TestTwoFactorResponsesMatchMePayload(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.TwoFactorEnabled = true })
	user, _ := defaultAdminUserAndMailbox(t, a)
	avatarPath := filepath.Join(a.config().DataDir, "avatars", user.ID)
	if err := os.MkdirAll(filepath.Dir(avatarPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(avatarPath, []byte("\x89PNG\r\n\x1a\nfake"), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	if code := client.do("POST", "/api/me/preferences", map[string]any{"showRemoteImages": true}, nil); code != http.StatusOK {
		t.Fatalf("preferences code=%d", code)
	}
	var setup struct {
		Secret string `json:"secret"`
	}
	if code := client.do("POST", "/api/me/2fa/setup", map[string]string{"currentPassword": "ChangeMe123!"}, &setup); code != http.StatusOK || setup.Secret == "" {
		t.Fatalf("setup code=%d secret=%q", code, setup.Secret)
	}
	code, err := generateTOTP(setup.Secret, a.now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	checkPayload := func(label string, body map[string]any) {
		t.Helper()
		userBody, _ := body["user"].(map[string]any)
		if userBody == nil {
			t.Fatalf("%s: response has no user object: %v", label, body)
		}
		if got, _ := userBody["avatarUrl"].(string); got == "" {
			t.Fatalf("%s: user.avatarUrl missing from response; replacing the [\"me\"] cache drops the avatar", label)
		}
		prefs, _ := body["preferences"].(map[string]any)
		if prefs == nil {
			t.Fatalf("%s: preferences missing from response; the remote-image preference is wiped", label)
		}
		if shown, _ := prefs["showRemoteImages"].(bool); !shown {
			t.Fatalf("%s: preferences.showRemoteImages=%v, want the stored true", label, prefs["showRemoteImages"])
		}
	}

	var enable map[string]any
	if status := client.do("POST", "/api/me/2fa/enable", map[string]string{"code": code, "currentPassword": "ChangeMe123!"}, &enable); status != http.StatusOK {
		t.Fatalf("enable code=%d", status)
	}
	checkPayload("enable", enable)

	// 关闭 2FA 也要回同样的形状（这次需要新的 TOTP 码）。
	code, err = generateTOTP(setup.Secret, a.now().UTC().Add(30e9))
	if err != nil {
		t.Fatal(err)
	}
	var disable map[string]any
	if status := client.do("POST", "/api/me/2fa/disable", map[string]string{"code": code, "currentPassword": "ChangeMe123!"}, &disable); status != http.StatusOK {
		t.Fatalf("disable code=%d", status)
	}
	checkPayload("disable", disable)
}
