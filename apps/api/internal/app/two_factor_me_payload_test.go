package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestTwoFactorChangeRollsBackWhenPreferencesUnavailable(t *testing.T) {
	for _, action := range []string{"enable", "disable"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(cfg *Config) { cfg.TwoFactorEnabled = true })
			user, _ := defaultAdminUserAndMailbox(t, a)
			now := a.now().UTC()
			a.setNow(func() time.Time { return now })
			const secret = "JBSWY3DPEHPK3PXP"
			wasEnabled := action == "disable"
			if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=?,two_factor_secret=?,two_factor_last_counter=0 WHERE id=?", boolInt(wasEnabled), secret, user.ID); err != nil {
				t.Fatal(err)
			}
			newSession := func() *http.Cookie {
				t.Helper()
				c, err := a.insertSession(httptest.NewRequest(http.MethodGet, "/", nil), a.db, user.ID)
				if err != nil {
					t.Fatal(err)
				}
				return c
			}
			keep, other := newSession(), newSession()
			code, err := generateTOTP(secret, now)
			if err != nil {
				t.Fatal(err)
			}
			submit := func() *httptest.ResponseRecorder {
				return serveLinuxDoRequest(t, a, http.MethodPost, "/api/me/2fa/"+action, map[string]string{"currentPassword": a.config().AdminPassword, "code": code}, keep)
			}
			if _, err := a.db.Exec("ALTER TABLE system_settings RENAME TO unavailable_settings"); err != nil {
				t.Fatal(err)
			}
			if rec := submit(); rec.Code != http.StatusInternalServerError {
				t.Fatalf("failed preference read status=%d", rec.Code)
			}
			var enabled, sessions int
			var counter int64
			var stored string
			err = a.db.QueryRow("SELECT two_factor_enabled,two_factor_secret,two_factor_last_counter,(SELECT COUNT(*) FROM sessions WHERE user_id=?) FROM users WHERE id=?", user.ID, user.ID).Scan(&enabled, &stored, &counter, &sessions)
			if err != nil || enabled != boolInt(wasEnabled) || stored != secret || counter != 0 || sessions != 2 {
				t.Fatalf("failed change persisted: enabled=%d seed replaced=%v counter=%d sessions=%d err=%v", enabled, stored != secret, counter, sessions, err)
			}
			if _, err := a.db.Exec("ALTER TABLE unavailable_settings RENAME TO system_settings"); err != nil {
				t.Fatal(err)
			}
			if rec := submit(); rec.Code != http.StatusOK {
				t.Fatalf("retry status=%d", rec.Code)
			}
			if err := a.db.QueryRow("SELECT two_factor_enabled FROM users WHERE id=?", user.ID).Scan(&enabled); err != nil || enabled != boolInt(!wasEnabled) {
				t.Fatalf("retry enabled=%d err=%v", enabled, err)
			}
			wantOther := http.StatusUnauthorized
			if wasEnabled {
				wantOther = http.StatusOK
			}
			if rec := serveLinuxDoRequest(t, a, http.MethodGet, "/api/me", nil, other); rec.Code != wantOther {
				t.Fatalf("other session status=%d, want %d", rec.Code, wantOther)
			}
		})
	}
}
