package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func loginChallengeFixture(t *testing.T, a *App) (string, string, string) {
	t.Helper()
	stopTestWorkers(a)
	now := time.Now().UTC()
	a.setNow(func() time.Time { return now })
	id := mustAdminUserID(t, a)
	seed, err := newTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := a.encryptTOTPSecret(seed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret=?,two_factor_last_counter=0 WHERE id=?", stored, id); err != nil {
		t.Fatal(err)
	}
	challenge, err := a.createLoginChallenge(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	code, err := generateTOTP(seed, now)
	if err != nil {
		t.Fatal(err)
	}
	return id, challenge, code
}

func submitLoginChallenge(a *App, challenge, code string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(jsonEncode(map[string]string{"challengeToken": challenge, "twoFactorCode": code})))
	a.handleLogin(w, r)
	return w
}

func TestLoginChallengeSurvivesUnavailableKey(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(c *Config) { c.NotificationSecretKey = "login-test-original-key" })
	_, challenge, code := loginChallengeFixture(t, a)
	a.updateConfig(func(c *Config) { c.NotificationSecretKey = "login-test-wrong-key" })
	w := submitLoginChallenge(a, challenge, code)
	if w.Code != http.StatusInternalServerError || len(w.Result().Cookies()) != 0 {
		t.Errorf("key failure status=%d", w.Code)
	}
	var failures int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM login_rate_limits").Scan(&failures); err != nil || failures != 0 {
		t.Errorf("charged failures=%d err=%v", failures, err)
	}
	a.updateConfig(func(c *Config) { c.NotificationSecretKey = "login-test-original-key" })
	if w := submitLoginChallenge(a, challenge, code); w.Code != http.StatusOK {
		t.Fatalf("retry status=%d", w.Code)
	}
}

func TestLoginChallengeSessionAtomicity(t *testing.T) {
	for _, table := range []string{"sessions", "login_challenges"} {
		t.Run(table, func(t *testing.T) {
			a := newTestApp(t)
			id, challenge, code := loginChallengeFixture(t, a)
			op := "INSERT"
			if table == "login_challenges" {
				op = "DELETE"
			}
			if _, err := a.db.Exec("CREATE TRIGGER fail_login BEFORE " + op + " ON " + table + " BEGIN SELECT RAISE(ABORT, 'unavailable'); END"); err != nil {
				t.Fatal(err)
			}
			w := submitLoginChallenge(a, challenge, code)
			if w.Code != http.StatusInternalServerError || len(w.Result().Cookies()) != 0 {
				t.Errorf("write failure status=%d", w.Code)
			}
			var sessions, counter, challenges int
			if err := a.db.QueryRow("SELECT (SELECT count(*) FROM sessions),two_factor_last_counter,(SELECT count(*) FROM login_challenges) FROM users WHERE id=?", id).Scan(&sessions, &counter, &challenges); err != nil || sessions != 0 || counter != 0 || challenges != 1 {
				t.Errorf("sessions=%d counter=%d challenges=%d err=%v", sessions, counter, challenges, err)
			}
			if _, err := a.db.Exec("DROP TRIGGER fail_login"); err != nil {
				t.Fatal(err)
			}
			if w := submitLoginChallenge(a, challenge, code); w.Code != http.StatusOK || len(w.Result().Cookies()) != 1 {
				t.Fatalf("retry status=%d", w.Code)
			}
			if _, err := a.loginChallengeByToken(t.Context(), challenge); err != errLoginChallengeInvalid {
				t.Fatal("challenge not consumed", err)
			}
		})
	}
}

func TestLoginChallengeRequiresCurrentState(t *testing.T) {
	for name, query := range map[string]string{"revoked": "DELETE FROM login_challenges WHERE user_id=?", "disabled": "UPDATE users SET disabled=1 WHERE id=?", "changed": "UPDATE users SET two_factor_secret='changed' WHERE id=?"} {
		t.Run(name, func(t *testing.T) {
			a := newTestApp(t)
			id, challenge, code := loginChallengeFixture(t, a)
			instance := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec(query, id); err != nil {
					t.Fatal(err)
				}
			})
			w := submitLoginChallenge(instance, challenge, code)
			var sessions, counter int
			if err := a.db.QueryRow("SELECT (SELECT count(*) FROM sessions),two_factor_last_counter FROM users WHERE id=?", id).Scan(&sessions, &counter); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 || sessions != 0 || counter != 0 {
				t.Fatalf("status=%d sessions=%d counter=%d", w.Code, sessions, counter)
			}
		})
	}
}

func TestFirstFactorRequiresCurrentAccount(t *testing.T) {
	for _, scenario := range []string{"reset", "disabled", "enable", "reset-before-challenge", "linuxdo-unlink", "linuxdo-unlink-before-challenge"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			user, _ := defaultAdminUserAndMailbox(t, a)
			profile := linuxDoProfile{Subject: "4321", Username: "test"}
			sso := strings.HasPrefix(scenario, "linuxdo")
			if sso {
				enableLinuxDoForTest(a, false, &fakeLinuxDoOAuthClient{profile: profile})
				if err := a.bindLinuxDoIdentity(t.Context(), user.ID, profile); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasSuffix(scenario, "before-challenge") {
				if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret='JBSWY3DPEHPK3PXP' WHERE id=?", user.ID); err != nil {
					t.Fatal(err)
				}
			}
			instance := interleaveBeforeTransaction(t, a, func() {
				query := "UPDATE users SET password_hash='changed' WHERE id=?"
				switch scenario {
				case "disabled":
					query = "UPDATE users SET disabled=1 WHERE id=?"
				case "enable":
					query = "UPDATE users SET two_factor_enabled=1,two_factor_secret='JBSWY3DPEHPK3PXP' WHERE id=?"
				case "linuxdo-unlink", "linuxdo-unlink-before-challenge":
					query = "DELETE FROM oauth_identities WHERE user_id=?"
				}
				if _, err := a.db.Exec(query, user.ID); err != nil {
					t.Fatal(err)
				}
			})
			w := httptest.NewRecorder()
			if sso {
				instance.finishLinuxDoLogin(w, httptest.NewRequest(http.MethodGet, "/api/auth/linuxdo/callback", nil), profile, linuxDoCallbackGuard{instance.config(), instance.now().Add(linuxDoOAuthStateTTL)})
				if redirectResult(t, w) != "session" {
					t.Errorf("result=%s", redirectResult(t, w))
				}
			} else {
				r := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(jsonEncode(map[string]string{"email": user.Email, "password": a.config().AdminPassword})))
				instance.handleLogin(w, r)
				if w.Code != http.StatusUnauthorized {
					t.Errorf("status=%d", w.Code)
				}
			}
			var count int
			if err := a.db.QueryRow("SELECT (SELECT count(*) FROM login_challenges)+(SELECT count(*) FROM sessions)+(SELECT count(*) FROM login_rate_limits)").Scan(&count); err != nil || count != 0 || len(w.Result().Cookies()) != 0 {
				t.Fatalf("persisted rows=%d cookies=%d err=%v", count, len(w.Result().Cookies()), err)
			}
		})
	}
}

func TestLoginChallengeExhaustedEvenWhenRateLimited(t *testing.T) {
	for _, scenario := range []string{"password", "linuxdo", "cleanup-failed"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			enableLinuxDoForTest(a, false, &fakeLinuxDoOAuthClient{})
			_, token, code := loginChallengeFixture(t, a)
			if scenario == "cleanup-failed" {
				if _, err := a.db.Exec("CREATE TRIGGER reject_cleanup BEFORE DELETE ON login_challenges BEGIN SELECT RAISE(ABORT,'cleanup failed'); END"); err != nil {
					t.Fatal(err)
				}
			}
			for i := 1; i <= loginChallengeMaxAttempts; i++ {
				var w *httptest.ResponseRecorder
				if scenario == "linuxdo" {
					w = serveLinuxDoRequest(t, a, http.MethodPost, "/api/auth/linuxdo/2fa", map[string]string{"code": "invalid"}, &http.Cookie{Name: a.linuxDoCookieName("2fa"), Value: token})
				} else {
					w = submitLoginChallenge(a, token, "invalid")
				}
				want := http.StatusUnauthorized
				if i == loginRateLimitAccountFailures {
					want = http.StatusTooManyRequests
				}
				if w.Code != want {
					t.Fatalf("attempt=%d status=%d want=%d", i, w.Code, want)
				}
			}
			if _, err := a.loginChallengeByToken(t.Context(), token); err != errLoginChallengeInvalid {
				t.Errorf("exhausted challenge lookup: %v", err)
			}
			if _, err := a.db.Exec("DROP TRIGGER IF EXISTS reject_cleanup"); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(jsonEncode(map[string]string{"challengeToken": token, "twoFactorCode": code})))
			r.RemoteAddr = "198.51.100.72:3880"
			w := httptest.NewRecorder()
			a.handleLogin(w, r)
			if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
				t.Fatalf("expired challenge status=%d", w.Code)
			}
		})
	}
}

func TestFirstFactorRechecksTurnstileBeforeCommit(t *testing.T) {
	for _, scenario := range []string{"session", "challenge", "unrelated"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			if scenario == "challenge" {
				if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret='JBSWY3DPEHPK3PXP'"); err != nil {
					t.Fatal(err)
				}
			}
			var instance *App
			instance = interleaveBeforeTransaction(t, a, func() {
				instance.updateConfig(func(c *Config) {
					if scenario == "unrelated" {
						c.SiteTitle = "changed"
						return
					}
					c.TurnstileEnabled = true
					c.TurnstileSiteKey = "site"
					c.TurnstileSecretKey = "secret"
				})
			})
			r := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(jsonEncode(map[string]string{"email": a.config().AdminEmail, "password": a.config().AdminPassword})))
			w := httptest.NewRecorder()
			instance.handleLogin(w, r)
			status, count := http.StatusUnauthorized, 0
			if scenario == "unrelated" {
				status, count = http.StatusOK, 1
			}
			var sessions, challenges int
			if err := a.db.QueryRow("SELECT (SELECT count(*) FROM sessions),(SELECT count(*) FROM login_challenges)").Scan(&sessions, &challenges); err != nil || sessions != count || challenges != 0 || len(w.Result().Cookies()) != count || w.Code != status {
				t.Fatalf("status=%d sessions=%d challenges=%d err=%v", w.Code, sessions, challenges, err)
			}
		})
	}
}

func TestLoginChallengeExpiresDuringSessionWrite(t *testing.T) {
	a, counts := countedAdminApp(t)
	id, token, code := loginChallengeFixture(t, a)
	challenge, err := a.loginChallengeByToken(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now()
	// Counter update, challenge deletion and session insertion all succeed,
	// but the last write finishes at the exact challenge deadline.
	afterSession := counts.writes + 3
	a.setNow(func() time.Time {
		if counts.writes >= afterSession {
			return challenge.ExpiresAt
		}
		return now
	})
	w := submitLoginChallenge(a, token, code)
	if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 || counts.writes < afterSession {
		t.Fatalf("status=%d writes=%d", w.Code, counts.writes)
	}
	assertLoginChallengeRolledBack(t, a, id)
}

func TestLoginChallengeLinuxDoClientRotatedDuringVerification(t *testing.T) {
	a := newTestApp(t)
	enableLinuxDoForTest(a, false, &fakeLinuxDoOAuthClient{})
	id, token, code := loginChallengeFixture(t, a)
	var instance *App
	instance = interleaveBeforeTransaction(t, a, func() { instance.updateConfig(func(c *Config) { c.LinuxDoClientSecret = "changed" }) })
	w := serveLinuxDoRequest(t, instance, http.MethodPost, "/api/auth/linuxdo/2fa", map[string]string{"code": code}, &http.Cookie{Name: a.linuxDoCookieName("2fa"), Value: token})
	if w.Code != http.StatusUnauthorized {
		t.Fatal(w.Code)
	}
	for _, cookie := range w.Result().Cookies() {
		if cookie.Value != "" {
			t.Fatal("unexpected cookie", cookie.Name)
		}
	}
	assertLoginChallengeRolledBack(t, a, id)
}

func assertLoginChallengeRolledBack(t *testing.T, a *App, id string) {
	t.Helper()
	var sessions, challenges, counter, failures int
	err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM sessions),(SELECT COUNT(*) FROM login_challenges),two_factor_last_counter,(SELECT COUNT(*) FROM login_rate_limits) FROM users WHERE id=?", id).Scan(&sessions, &challenges, &counter, &failures)
	if err != nil || sessions != 0 || challenges != 1 || counter != 0 || failures != 0 {
		t.Fatalf("sessions=%d challenges=%d counter=%d failures=%d err=%v", sessions, challenges, counter, failures, err)
	}
}

func TestTwoFactorLoginReturnsCurrentAccountAndGrants(t *testing.T) {
	for _, provider := range []string{"password", "linuxdo"} {
		t.Run(provider, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			if provider == "linuxdo" {
				enableLinuxDoForTest(a, false, &fakeLinuxDoOAuthClient{})
			}
			now := a.now()
			a.setNow(func() time.Time { return now })
			seed := seedTwoFactorLogin(t, a)
			token, err := a.createLoginChallenge(t.Context(), "target")
			if err != nil {
				t.Fatal(err)
			}
			code, err := generateTOTP(seed, now)
			if err != nil {
				t.Fatal(err)
			}
			instance := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec("UPDATE users SET display_name='Fresh',mailbox_quota_bonus=1 WHERE id='target'; DELETE FROM user_permission_groups WHERE user_id='target' AND group_id='group001'"); err != nil {
					t.Fatal(err)
				}
			})
			var w *httptest.ResponseRecorder
			if provider == "linuxdo" {
				w = serveLinuxDoRequest(t, instance, http.MethodPost, "/api/auth/linuxdo/2fa", map[string]string{"code": code}, &http.Cookie{Name: a.linuxDoCookieName("2fa"), Value: token})
			} else {
				w = submitLoginChallenge(instance, token, code)
			}
			var out struct{ User User }
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
				t.Fatalf("status=%d", w.Code)
			}
			if u := &out.User; u.DisplayName != "Fresh" || u.MailboxQuotaBonus != 1 || len(u.PermissionGroupIDs) != 1 || userHasPermission(u, PermissionUsersView) {
				t.Fatal("login returned stale account data or grants")
			}
			var count int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM sessions WHERE user_id='target'").Scan(&count); err != nil || count != 1 {
				t.Fatalf("sessions=%d err=%v", count, err)
			}
		})
	}
}

func TestLoginSkippedCredentialInserts(t *testing.T) {
	a := newTestApp(t)
	_, challenge, code := loginChallengeFixture(t, a)
	for _, table := range []string{"login_challenges", "sessions"} {
		if _, err := a.db.Exec("CREATE TRIGGER skip_login BEFORE INSERT ON " + table + " BEGIN SELECT RAISE(IGNORE); END"); err != nil {
			t.Fatal(err)
		}
		var w *httptest.ResponseRecorder
		if table == "login_challenges" {
			cfg := a.config()
			body := jsonEncode(map[string]string{"email": cfg.AdminEmail, "password": cfg.AdminPassword})
			w = httptest.NewRecorder()
			a.handleLogin(w, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(body)))
		} else {
			w = submitLoginChallenge(a, challenge, code)
		}
		var response struct{ ChallengeToken string }
		if w.Code != http.StatusInternalServerError || len(w.Result().Cookies()) != 0 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.ChallengeToken != "" {
			t.Errorf("skipped %s insert returned status %d or published a credential", table, w.Code)
		}
		if _, err := a.db.Exec("DROP TRIGGER skip_login"); err != nil {
			t.Fatal(err)
		}
	}
	// A failed session write rolls back the consumed challenge and TOTP step.
	if w := submitLoginChallenge(a, challenge, code); w.Code != http.StatusOK || len(w.Result().Cookies()) != 1 {
		t.Fatalf("retry status=%d", w.Code)
	}
}
