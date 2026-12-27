package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTwoFactorChangesRequireVerifiedState(t *testing.T) {
	for _, action := range []string{"enable", "disable", "cancel-setup", "setup"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(cfg *Config) { cfg.TwoFactorEnabled = true })
			user, _ := defaultAdminUserAndMailbox(t, a)
			now := time.Now().UTC()
			a.setNow(func() time.Time { return now })
			seed, err := newTOTPSecret()
			if err != nil {
				t.Fatal(err)
			}
			stored, err := a.encryptTOTPSecret(seed)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=?,two_factor_secret=? WHERE id=?", boolInt(action == "disable"), stored, user.ID); err != nil {
				t.Fatal(err)
			}
			replacement, err := newTOTPSecret()
			if err != nil {
				t.Fatal(err)
			}
			next, err := a.encryptTOTPSecret(replacement)
			if err != nil {
				t.Fatal(err)
			}
			enabled := boolInt(action != "enable")
			change := func() {
				if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=?,two_factor_secret=?,two_factor_last_counter=17 WHERE id=?", enabled, next, user.ID); err != nil {
					t.Fatal(err)
				}
			}
			instance := interleaveBeforeTransaction(t, a, change)
			code, err := generateTOTP(seed, now)
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			body := jsonEncode(map[string]string{"currentPassword": a.config().AdminPassword, "code": code})
			switch action {
			case "setup":
				instance.handleTwoFactorSetup(w, adminMutationRequest(user, "/api/me/2fa/setup", jsonEncode(map[string]string{"currentPassword": a.config().AdminPassword})))
			case "enable":
				instance.handleTwoFactorEnable(w, adminMutationRequest(user, "/api/me/2fa/enable", body))
			default:
				instance.handleTwoFactorDisable(w, adminMutationRequest(user, "/api/me/2fa/disable", body))
			}
			var got string
			var active, counter int
			if err := a.db.QueryRow("SELECT two_factor_enabled,two_factor_secret,two_factor_last_counter FROM users WHERE id=?", user.ID).Scan(&active, &got, &counter); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusConflict || got != next || active != enabled || counter != 17 {
				t.Fatalf("status=%d enabled=%d seed changed=%v counter=%d", w.Code, active, got != next, counter)
			}
		})
	}
}
