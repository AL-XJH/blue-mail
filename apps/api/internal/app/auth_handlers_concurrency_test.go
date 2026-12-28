package app

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestChangePasswordRejectsConcurrentAccountChange(t *testing.T) {
	for _, scenario := range []string{"password", "disabled"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			user, mb := defaultAdminUserAndMailbox(t, a)
			var hash string
			if err := a.db.QueryRow("SELECT password_hash FROM users WHERE id=?", user.ID).Scan(&hash); err != nil {
				t.Fatal(err)
			}
			instance := interleaveBeforeTransaction(t, a, func() {
				if scenario == "disabled" {
					if _, err := a.db.Exec("UPDATE users SET disabled=1 WHERE id=?", user.ID); err != nil {
						t.Fatal(err)
					}
					return
				}
				newHash, err := bcrypt.GenerateFromPassword([]byte("ConcurrentChange817!"), bcrypt.MinCost)
				if err != nil {
					t.Fatal(err)
				}
				hash = string(newHash)
				if _, err := a.db.Exec("UPDATE users SET password_hash=? WHERE id=?", hash, user.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.Exec("UPDATE mailboxes SET password_hash=? WHERE user_id=?", hash, user.ID); err != nil {
					t.Fatal(err)
				}
			})
			w := httptest.NewRecorder()
			instance.handleChangePassword(w, adminMutationRequest(user, "/api/me/password", `{"currentPassword":"ChangeMe123!","newPassword":"FreshProfile729!"}`))
			var account, mailbox string
			if err := a.db.QueryRow("SELECT u.password_hash,m.password_hash FROM users u JOIN mailboxes m ON m.user_id=u.id WHERE m.id=?", mb.ID).Scan(&account, &mailbox); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusConflict || account != hash || mailbox != hash {
				t.Fatalf("stale update status=%d account changed=%v mailbox changed=%v", w.Code, account != hash, mailbox != hash)
			}
		})
	}
}

func TestCredentialChangeRechecksInitiatingSession(t *testing.T) {
	for _, action := range []string{"password", "2fa/setup", "2fa/enable", "2fa/disable", "2fa/cancel-setup"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(c *Config) { c.TwoFactorEnabled = true })
			user, _ := defaultAdminUserAndMailbox(t, a)
			seed, err := newTOTPSecret()
			if err != nil {
				t.Fatal(err)
			}
			stored, err := a.encryptTOTPSecret(seed)
			if err != nil {
				t.Fatal(err)
			}
			enabled := boolInt(action == "2fa/disable")
			if _, err := a.db.Exec("UPDATE users SET two_factor_secret=?,two_factor_enabled=? WHERE id=?", stored, enabled, user.ID); err != nil {
				t.Fatal(err)
			}
			var hash string
			if err := a.db.QueryRow("SELECT password_hash FROM users WHERE id=?", user.ID).Scan(&hash); err != nil {
				t.Fatal(err)
			}
			body := map[string]string{"currentPassword": a.config().AdminPassword}
			var handler http.HandlerFunc
			if action == "password" {
				body["newPassword"] = "FreshProfile729!"
			}
			if action == "2fa/enable" || action == "2fa/disable" {
				body["code"], err = generateTOTP(seed, a.now())
				if err != nil {
					t.Fatal(err)
				}
			}
			r := adminMutationRequest(user, "/api/me/"+action, jsonEncode(body))
			cookie, err := a.insertSession(r, a.db, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			r.AddCookie(cookie)
			other, err := a.insertSession(r, a.db, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			instance := interleaveBeforeTransaction(t, a, func() {
				query := "DELETE FROM sessions WHERE token_hash=?"
				if action == "2fa/disable" {
					query = "UPDATE sessions SET expires_at='2000-01-01T00:00:00Z' WHERE token_hash=?"
				}
				if _, err := a.db.Exec(query, hashToken(cookie.Value)); err != nil {
					t.Fatal(err)
				}
			})
			switch action {
			case "password":
				handler = instance.handleChangePassword
			case "2fa/setup":
				handler = instance.handleTwoFactorSetup
			case "2fa/enable":
				handler = instance.handleTwoFactorEnable
			default:
				handler = instance.handleTwoFactorDisable
			}
			w := httptest.NewRecorder()
			instance.requireAuth(handler).ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" {
				t.Fatalf("stale session returned %d", w.Code)
			}
			var gotHash, gotSecret string
			var gotEnabled, counter int
			if err := a.db.QueryRow("SELECT password_hash,two_factor_secret,two_factor_enabled,two_factor_last_counter FROM users WHERE id=?", user.ID).Scan(&gotHash, &gotSecret, &gotEnabled, &counter); err != nil {
				t.Fatal(err)
			}
			if gotHash != hash || gotSecret != stored || gotEnabled != enabled || counter != 0 {
				t.Fatal("credential change was not rolled back")
			}
			var n int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM sessions WHERE token_hash=?", hashToken(other.Value)).Scan(&n); err != nil || n != 1 {
				t.Fatal("other session revoked", err)
			}
		})
	}
}

func TestSessionReauthRollsBackWhenSessionExpiresDuringWrite(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, _ := defaultAdminUserAndMailbox(t, a)
	req := adminMutationRequest(user, "/api/me/sessions/revoke", "")
	cookie, err := a.insertSession(req, a.db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(cookie)
	other, err := a.insertSession(req, a.db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	write := func(tx *sql.Tx) bool {
		n, _, err := deleteUserSessionRowsTx(req.Context(), tx, user.ID, hashToken(cookie.Value))
		if err != nil || n != 1 {
			t.Fatalf("revocation count=%d err=%v", n, err)
		}
		a.setNow(func() time.Time { return cookie.Expires })
		return true
	}
	ok := a.writeWithSessionReauth(w, req, user, a.config().AdminPassword, "", nil, write)
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM sessions WHERE token_hash=?", hashToken(other.Value)).Scan(&n); err != nil || n != 1 || ok || w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" {
		t.Fatalf("committed=%v status=%d other sessions=%d err=%v", ok, w.Code, n, err)
	}
}

func TestCredentialChangeExpiresWhileRevokingOtherSessions(t *testing.T) {
	for _, action := range []string{"password", "2fa/enable"} {
		t.Run(action, func(t *testing.T) {
			a, counts := countedAdminApp(t)
			a.updateConfig(func(c *Config) { c.TwoFactorEnabled = true })
			user, mb := defaultAdminUserAndMailbox(t, a)
			_, _, code := loginChallengeFixture(t, a)
			if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=0 WHERE id=?", user.ID); err != nil {
				t.Fatal(err)
			}
			var hash string
			if err := a.db.QueryRow("SELECT password_hash FROM users WHERE id=?", user.ID).Scan(&hash); err != nil {
				t.Fatal(err)
			}
			body := map[string]string{"currentPassword": a.config().AdminPassword}
			handler := a.handleChangePassword
			if action == "password" {
				body["newPassword"] = "FreshProfile729!"
			} else {
				body["code"] = code
				handler = a.handleTwoFactorEnable
			}
			r := adminMutationRequest(user, "/api/me/"+action, jsonEncode(body))
			cookie, err := a.insertSession(r, a.db, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			r.AddCookie(cookie)
			if _, err := a.insertSession(r, a.db, user.ID); err != nil {
				t.Fatal(err)
			}
			// Each handler writes credentials twice, then deletes challenges and
			// other sessions. Expire the initiating session after all four writes.
			now := a.now()
			deadline := counts.writes + 4
			a.setNow(func() time.Time {
				if counts.writes >= deadline {
					return cookie.Expires
				}
				return now
			})
			w := httptest.NewRecorder()
			a.requireAuth(http.HandlerFunc(handler)).ServeHTTP(w, r)
			if counts.writes < deadline || w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" {
				t.Fatalf("status=%d writes=%d want at least %d", w.Code, counts.writes, deadline)
			}
			var account, mailbox string
			var enabled, counter, sessions, challenges int
			err = a.db.QueryRow(`SELECT u.password_hash,m.password_hash,u.two_factor_enabled,u.two_factor_last_counter,
 (SELECT COUNT(*) FROM sessions WHERE user_id=u.id),(SELECT COUNT(*) FROM login_challenges WHERE user_id=u.id)
 FROM users u JOIN mailboxes m ON u.id=m.user_id WHERE m.id=?`, mb.ID).Scan(&account, &mailbox, &enabled, &counter, &sessions, &challenges)
			if err != nil || account != hash || mailbox != hash || enabled != 0 || counter != 0 || sessions != 2 || challenges != 1 {
				t.Fatalf("rollback enabled=%d counter=%d sessions=%d challenges=%d err=%v", enabled, counter, sessions, challenges, err)
			}
		})
	}
}

func TestProfileWritesRecheckSessionAfterRequestBody(t *testing.T) {
	for _, action := range []string{"profile", "preferences"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			user, _ := defaultAdminUserAndMailbox(t, a)
			body := `{"displayName":"New display"}`
			handler := a.handleUpdateProfile
			if action == "preferences" {
				body = `{"showRemoteImages":true}`
				handler = a.handleUpdatePreferences
			}
			r := adminMutationRequest(user, "/api/me/"+action, body)
			cookie, err := a.insertSession(r, a.db, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			r.AddCookie(cookie)
			w := httptest.NewRecorder()
			a.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := a.db.Exec("DELETE FROM sessions WHERE token_hash=?", hashToken(cookie.Value)); err != nil {
					t.Fatal(err)
				}
				handler(w, r)
			})).ServeHTTP(w, r)
			var name string
			if err := a.db.QueryRow("SELECT display_name FROM users WHERE id=?", user.ID).Scan(&name); err != nil {
				t.Fatal(err)
			}
			prefs, err := a.userPreferences(t.Context(), user.ID)
			if err != nil || w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" || name != user.DisplayName || prefs.ShowRemoteImages {
				t.Fatalf("status=%d name=%q prefs=%+v err=%v", w.Code, name, prefs, err)
			}
		})
	}
}
