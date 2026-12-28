package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func linuxDoLinkFixture(t *testing.T, unlink bool) (*App, *User, *http.Cookie, string, string) {
	t.Helper()
	a := newTestApp(t)
	fake := &fakeLinuxDoOAuthClient{profile: linuxDoProfile{Subject: "subject-1", Username: "linked-user"}}
	enableLinuxDoForTest(a, false, fake)
	user, _ := defaultAdminUserAndMailbox(t, a)
	cookie, err := a.insertSession(httptest.NewRequest(http.MethodGet, "/", nil), a.db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unlink {
		if err := a.bindLinuxDoIdentity(t.Context(), user.ID, fake.profile); err != nil {
			t.Fatal(err)
		}
		return a, user, cookie, http.MethodDelete, "/api/me/auth/linuxdo"
	}
	return a, user, cookie, http.MethodPost, "/api/me/auth/linuxdo/link"
}

func TestLinuxDoLinkWriteRollbackPreservesCode(t *testing.T) {
	for _, scenario := range []string{"link", "unlink"} {
		t.Run(scenario, func(t *testing.T) {
			a, user, cookie, method, path := linuxDoLinkFixture(t, scenario == "unlink")
			_, _, code := loginChallengeFixture(t, a)
			operation := "INSERT ON oauth_login_states"
			if scenario == "unlink" {
				operation = "DELETE ON oauth_identities"
			}
			if _, err := a.db.Exec("CREATE TRIGGER fail_link BEFORE " + operation + " BEGIN SELECT RAISE(ABORT,'unavailable'); END"); err != nil {
				t.Fatal(err)
			}
			submit := func() *httptest.ResponseRecorder {
				return serveLinuxDoRequest(t, a, method, path, map[string]string{"currentPassword": "ChangeMe123!", "twoFactorCode": code}, cookie)
			}
			if rec := submit(); rec.Code != http.StatusInternalServerError {
				t.Fatalf("write failure status=%d body=%s", rec.Code, rec.Body.String())
			}
			var counter int64
			if err := a.db.QueryRow("SELECT two_factor_last_counter FROM users WHERE id=?", user.ID).Scan(&counter); err != nil || counter != 0 {
				t.Fatalf("counter=%d err=%v", counter, err)
			}
			if _, err := a.db.Exec("DROP TRIGGER fail_link"); err != nil {
				t.Fatal(err)
			}
			if rec := submit(); rec.Code != http.StatusOK {
				t.Fatalf("retry status=%d body=%s", rec.Code, rec.Body.String())
			}
			if rec := submit(); rec.Code != http.StatusUnauthorized {
				t.Fatalf("code replay status=%d", rec.Code)
			}
		})
	}
}

func TestLinuxDoUnlinkRevokesPendingLogin(t *testing.T) {
	for _, skippedTable := range []string{"", "oauth_identities", "oauth_login_states", "login_challenges"} {
		name := skippedTable
		if name == "" {
			name = "revokes-before-session-write"
		}
		t.Run(name, func(t *testing.T) {
			a, user, session, method, path := linuxDoLinkFixture(t, true)
			stopTestWorkers(a)
			now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			a.setNow(func() time.Time { return now })
			start := serveLinuxDoRequest(t, a, http.MethodPost, "/api/me/auth/linuxdo/link", map[string]string{"currentPassword": a.config().AdminPassword}, session)
			responseCookie(t, start, a.linuxDoCookieName("state"))

			const seed = "JBSWY3DPEHPK3PXP"
			if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret=? WHERE id=?", seed, user.ID); err != nil {
				t.Fatal(err)
			}
			codeAt := func(at time.Time) string {
				t.Helper()
				code, err := generateTOTP(seed, at)
				if err != nil {
					t.Fatal(err)
				}
				return code
			}
			start = serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/start", nil)
			state := responseCookie(t, start, a.linuxDoCookieName("state"))
			callback := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+state.Value+"&code=valid", nil, state)
			if got := redirectResult(t, callback); got != "2fa" {
				t.Fatalf("callback result=%q", got)
			}
			challenge := responseCookie(t, callback, a.linuxDoCookieName("2fa"))
			unlink := func() *httptest.ResponseRecorder {
				return serveLinuxDoRequest(t, a, method, path, map[string]string{"currentPassword": a.config().AdminPassword, "twoFactorCode": codeAt(now)}, session)
			}
			assertState := func(wantRemaining int, wantCounter int64) {
				t.Helper()
				var identities, states, challenges, sessions int
				var counter int64
				err := a.db.QueryRow(
					`SELECT (SELECT COUNT(*) FROM oauth_identities WHERE user_id=u.id),
					(SELECT COUNT(*) FROM oauth_login_states WHERE user_id=u.id),
					(SELECT COUNT(*) FROM login_challenges WHERE user_id=u.id),
					(SELECT COUNT(*) FROM sessions WHERE user_id=u.id), two_factor_last_counter FROM users u WHERE u.id=?`, user.ID,
				).Scan(&identities, &states, &challenges, &sessions, &counter)
				if err != nil || identities != wantRemaining || states != wantRemaining || challenges != wantRemaining || sessions != 1 || counter != wantCounter {
					t.Fatalf("identities=%d states=%d challenges=%d sessions=%d counter=%d err=%v", identities, states, challenges, sessions, counter, err)
				}
			}
			if skippedTable != "" {
				if _, err := a.db.Exec("CREATE TRIGGER skip_unlink BEFORE DELETE ON " + skippedTable + " BEGIN SELECT RAISE(IGNORE); END"); err != nil {
					t.Fatal(err)
				}
				if rec := unlink(); rec.Code != http.StatusInternalServerError {
					t.Fatalf("incomplete unlink status=%d, want 500", rec.Code)
				}
				assertState(1, 0)
				if _, err := a.db.Exec("DROP TRIGGER skip_unlink"); err != nil {
					t.Fatal(err)
				}
				if rec := unlink(); rec.Code != http.StatusOK {
					t.Fatalf("unlink retry status=%d", rec.Code)
				}
			} else {
				// Complete the unlink after the login handler read the challenge,
				// before it starts the transaction that would issue a session.
				instance := interleaveBeforeTransaction(t, a, func() {
					if rec := unlink(); rec.Code != http.StatusOK {
						t.Fatalf("unlink status=%d", rec.Code)
					}
				})
				later := now.Add(30 * time.Second)
				instance.setNow(func() time.Time { return later })
				rec := serveLinuxDoRequest(t, instance, http.MethodPost, "/api/auth/linuxdo/2fa", map[string]string{"code": codeAt(later)}, challenge)
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("pending login status=%d, want 401", rec.Code)
				}
				for _, cookie := range rec.Result().Cookies() {
					if cookie.Name == a.config().CookieName && cookie.Value != "" {
						t.Fatal("revoked challenge issued a session cookie")
					}
				}
			}
			assertState(0, now.Unix()/30)
		})
	}
}

func TestLinuxDoLinkWriteRechecksSession(t *testing.T) {
	for _, scenario := range []string{"link", "unlink"} {
		t.Run(scenario, func(t *testing.T) {
			a, user, cookie, method, path := linuxDoLinkFixture(t, scenario == "unlink")
			instance := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec("DELETE FROM sessions WHERE user_id=?", user.ID); err != nil {
					t.Fatal(err)
				}
			})
			enableLinuxDoForTest(instance, false, a.linuxDoOAuth)
			req := adminMutationRequest(user, path, `{"currentPassword":"ChangeMe123!"}`)
			req.Method = method
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			if scenario == "unlink" {
				instance.handleLinuxDoUnlink(rec, req)
			} else {
				instance.handleLinuxDoLinkStart(rec, req)
			}
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status=%d", rec.Code)
			}
			var states, identities int
			if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM oauth_login_states WHERE user_id=?),(SELECT COUNT(*) FROM oauth_identities WHERE user_id=?)", user.ID, user.ID).Scan(&states, &identities); err != nil || states != 0 || identities != boolInt(scenario == "unlink") {
				t.Fatalf("states=%d identities=%d err=%v", states, identities, err)
			}
		})
	}
}

type linuxDoExchangeHook struct {
	*fakeLinuxDoOAuthClient
	duringExchange func()
}

func (f linuxDoExchangeHook) ExchangeProfile(ctx context.Context, code, redirect, id, secret string) (linuxDoProfile, error) {
	f.duringExchange()
	return f.fakeLinuxDoOAuthClient.ExchangeProfile(ctx, code, redirect, id, secret)
}

func TestLinuxDoLinkCallbackRechecksAuthorization(t *testing.T) {
	for _, scenario := range []string{"password", "unlink", "expired", "other-session", "upstream", "revoked", "write-failure"} {
		t.Run(scenario, func(t *testing.T) {
			a, user, session, method, path := linuxDoLinkFixture(t, false)
			stopTestWorkers(a)
			password := map[string]string{"currentPassword": "ChangeMe123!"}
			start := serveLinuxDoRequest(t, a, method, path, password, session)
			state := responseCookie(t, start, a.linuxDoCookieName("state"))
			callback := func(cookie *http.Cookie) string {
				rec := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+state.Value+"&code=valid", nil, cookie, state)
				return redirectResult(t, rec)
			}
			fake := a.linuxDoOAuth.(*fakeLinuxDoOAuthClient)
			if scenario == "other-session" {
				other, err := a.insertSession(httptest.NewRequest(http.MethodGet, "/", nil), a.db, user.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got := callback(other); got != "state" || fake.calls != 0 {
					t.Fatalf("other session result=%q exchanges=%d", got, fake.calls)
				}
				if got := callback(session); got != "linked" {
					t.Fatalf("original session result=%q", got)
				}
				return
			}
			a.linuxDoOAuth = linuxDoExchangeHook{fake, func() {
				// A second callback must not reach the provider while this one is in flight.
				a.linuxDoOAuth = fake
				if got := callback(session); got != "state" || fake.calls != 0 {
					t.Fatalf("replay during exchange result=%q exchanges=%d", got, fake.calls)
				}
				switch scenario {
				case "revoked":
					if _, err := a.db.Exec("DELETE FROM sessions WHERE user_id=?", user.ID); err != nil {
						t.Fatal(err)
					}
				case "write-failure":
					if _, err := a.db.Exec("CREATE TRIGGER fail_bind BEFORE INSERT ON oauth_identities BEGIN SELECT RAISE(ABORT,'unavailable'); END"); err != nil {
						t.Fatal(err)
					}
				case "expired":
					after := a.now().Add(linuxDoOAuthStateTTL)
					a.setNow(func() time.Time { return after })
				case "upstream":
					fake.err = context.DeadlineExceeded
				case "password", "unlink":
					method, path := http.MethodDelete, "/api/me/auth/linuxdo"
					if scenario == "password" {
						method, path = http.MethodPost, "/api/me/password"
						password["newPassword"] = "Replacement123!"
					}
					if rec := serveLinuxDoRequest(t, a, method, path, password, session); rec.Code != http.StatusOK {
						t.Fatalf("%s status=%d body=%s", scenario, rec.Code, rec.Body.String())
					}
				}
			}}
			want := "state"
			switch scenario {
			case "upstream":
				want = "upstream"
			case "revoked":
				want = "session"
			case "write-failure":
				want = "save"
			}
			if got := callback(session); got != want {
				t.Errorf("callback result=%q want=%q", got, want)
			}
			if got := callback(session); got != "state" || fake.calls != 1 {
				t.Errorf("replay result=%q exchanges=%d", got, fake.calls)
			}
			var states, identities int
			if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM oauth_login_states WHERE user_id=?),(SELECT COUNT(*) FROM oauth_identities WHERE user_id=?)", user.ID, user.ID).Scan(&states, &identities); err != nil || states != 0 || identities != 0 {
				t.Fatalf("states=%d identities=%d err=%v", states, identities, err)
			}
		})
	}
}

func TestLinuxDoLoginRechecksExchange(t *testing.T) {
	for _, scenario := range []string{"disabled", "client", "expired", "unrelated"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			fake := &fakeLinuxDoOAuthClient{profile: linuxDoProfile{Subject: "exchange", Username: "user"}}
			enableLinuxDoForTest(a, true, linuxDoExchangeHook{fake, func() {
				switch scenario {
				case "disabled":
					a.updateConfig(func(c *Config) { c.LinuxDoSSOEnabled = false })
				case "client":
					a.updateConfig(func(c *Config) { c.LinuxDoClientSecret = "new-secret" })
				case "expired":
					after := a.now().Add(linuxDoOAuthStateTTL)
					a.setNow(func() time.Time { return after })
				case "unrelated":
					a.updateConfig(func(c *Config) { c.SiteTitle = "updated" })
				}
			}})
			user, _ := defaultAdminUserAndMailbox(t, a)
			if err := a.bindLinuxDoIdentity(t.Context(), user.ID, fake.profile); err != nil {
				t.Fatal(err)
			}
			state, err := a.createLinuxDoLoginState(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			callback := func() string {
				rec := serveLinuxDoRequest(t, a, "GET", "/api/auth/linuxdo/callback?state="+state+"&code=valid", nil, &http.Cookie{Name: a.linuxDoCookieName("state"), Value: state})
				return redirectResult(t, rec)
			}
			want := "configuration"
			sessions := 0
			if scenario == "expired" {
				want = "state"
			} else if scenario == "unrelated" {
				want = "success"
				sessions = 1
			}
			if got := callback(); got != want {
				t.Fatalf("got %s want %s", got, want)
			}
			if got := callback(); got != "state" || fake.calls != 1 {
				t.Fatalf("replay=%s calls=%d", got, fake.calls)
			}
			var n int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&n); err != nil || n != sessions {
				t.Fatalf("sessions=%d err=%v", n, err)
			}
		})
	}
}

func TestLinuxDoRegistrationRechecksPolicyBeforeCommit(t *testing.T) {
	for _, scenario := range []string{"disabled", "reserved", "groups", "turnstile"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			enableLinuxDoForTest(a, true, &fakeLinuxDoOAuthClient{})
			token, err := a.createLinuxDoRegistrationChallenge(t.Context(), linuxDoProfile{Subject: "policy", Username: "policy"})
			if err != nil {
				t.Fatal(err)
			}
			var instance *App
			instance = interleaveBeforeTransaction(t, a, func() {
				instance.updateConfig(func(c *Config) {
					switch scenario {
					case "disabled":
						c.LinuxDoRegistrationEnabled = false
					case "reserved":
						c.ReservedMailboxPrefixes = "policy"
					case "groups":
						c.LinuxDoRegistrationGroupIDs = "changed"
					case "turnstile":
						c.TurnstileEnabled = true
					}
				})
			})
			req := map[string]string{"domainId": mustDefaultDomainID(t, a), "localPart": "policy", "password": "Password123!"}
			rec := serveLinuxDoRequest(t, instance, "POST", "/api/auth/linuxdo/register", req, &http.Cookie{Name: a.linuxDoCookieName("registration"), Value: token})
			want := http.StatusForbidden
			if scenario == "groups" || scenario == "turnstile" {
				want = http.StatusConflict
			}
			if rec.Code != want || len(rec.Result().Cookies()) != 0 {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var writes, challenges int
			err = a.db.QueryRow("SELECT (SELECT COUNT(*) FROM sessions)+(SELECT COUNT(*) FROM users WHERE email LIKE 'policy@%')+(SELECT COUNT(*) FROM mailboxes WHERE local_part='policy')+(SELECT COUNT(*) FROM oauth_identities WHERE subject='policy'),(SELECT COUNT(*) FROM oauth_registration_challenges WHERE token_hash=?)", hashToken(token)).Scan(&writes, &challenges)
			if err != nil || writes != 0 || challenges != 1 {
				t.Fatalf("writes=%d challenges=%d err=%v", writes, challenges, err)
			}
		})
	}
}

func TestLinuxDoCallbackPolicyChangesDuringTransaction(t *testing.T) {
	for _, path := range []string{"login", "challenge", "registration", "link"} {
		for _, change := range []string{"expired", "rotated"} {
			t.Run(path+"/"+change, func(t *testing.T) {
				a := newTestApp(t)
				stopTestWorkers(a)
				user, _ := defaultAdminUserAndMailbox(t, a)
				fake := &fakeLinuxDoOAuthClient{profile: linuxDoProfile{Subject: "checked", Username: "updated"}}
				enableLinuxDoForTest(a, true, fake)
				var state string
				var err error
				var cookies []*http.Cookie
				wantIdentities, wantSessions := 0, 0
				if path == "link" {
					session, err := a.insertSession(httptest.NewRequest(http.MethodGet, "/", nil), a.db, user.ID)
					if err != nil {
						t.Fatal(err)
					}
					cookies = append(cookies, session)
					wantSessions = 1
					start := serveLinuxDoRequest(t, a, http.MethodPost, "/api/me/auth/linuxdo/link", map[string]string{"currentPassword": a.config().AdminPassword}, session)
					state = responseCookie(t, start, a.linuxDoCookieName("state")).Value
				} else {
					if path != "registration" {
						if err := a.bindLinuxDoIdentity(t.Context(), user.ID, linuxDoProfile{Subject: fake.profile.Subject, Username: "previous"}); err != nil {
							t.Fatal(err)
						}
						wantIdentities = 1
						if path == "challenge" {
							if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret='JBSWY3DPEHPK3PXP' WHERE id=?", user.ID); err != nil {
								t.Fatal(err)
							}
						}
					}
					state, err = a.createLinuxDoLoginState(t.Context())
					if err != nil {
						t.Fatal(err)
					}
				}
				cookies = append(cookies, &http.Cookie{Name: a.linuxDoCookieName("state"), Value: state})
				var instance *App
				instance = interleaveBeforeTransaction(t, a, func() {
					if change == "expired" {
						expired := a.now().Add(linuxDoOAuthStateTTL)
						instance.setNow(func() time.Time { return expired })
					} else {
						instance.updateConfig(func(c *Config) { c.LinuxDoClientSecret = "new-secret" })
					}
				})
				instance.linuxDoOAuth = fake
				rec := serveLinuxDoRequest(t, instance, http.MethodGet, "/api/auth/linuxdo/callback?state="+state+"&code=valid", nil, cookies...)
				want := "configuration"
				if change == "expired" {
					want = "state"
				}
				if got := redirectResult(t, rec); got != want || fake.calls != 1 {
					t.Errorf("result=%q want=%q calls=%d", got, want, fake.calls)
				}
				for _, cookie := range rec.Result().Cookies() {
					if cookie.Value != "" {
						t.Errorf("unexpected cookie %s", cookie.Name)
					}
				}
				var sessions, identities, changed, remaining int
				err = a.db.QueryRow("SELECT (SELECT COUNT(*) FROM sessions),(SELECT COUNT(*) FROM oauth_identities),(SELECT COUNT(*) FROM oauth_identities WHERE username='updated'),(SELECT COUNT(*) FROM login_challenges)+(SELECT COUNT(*) FROM oauth_registration_challenges)+(SELECT COUNT(*) FROM oauth_login_states)").Scan(&sessions, &identities, &changed, &remaining)
				if err != nil || sessions != wantSessions || identities != wantIdentities || changed != 0 || remaining != 0 {
					t.Fatalf("sessions=%d identities=%d changed=%d pending=%d err=%v", sessions, identities, changed, remaining, err)
				}
			})
		}
	}
}

func TestLinuxDoLinkSessionExpiresDuringIdentityWrite(t *testing.T) {
	a, counts := countedAdminApp(t)
	fake := &fakeLinuxDoOAuthClient{profile: linuxDoProfile{Subject: "linked", Username: "linked-user"}}
	enableLinuxDoForTest(a, false, fake)
	user, _ := defaultAdminUserAndMailbox(t, a)
	session, err := a.insertSession(httptest.NewRequest(http.MethodGet, "/", nil), a.db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	expires := now.Add(time.Minute)
	if _, err := a.db.Exec("UPDATE sessions SET expires_at=? WHERE token_hash=?", messageTimestamp(expires), hashToken(session.Value)); err != nil {
		t.Fatal(err)
	}
	start := serveLinuxDoRequest(t, a, http.MethodPost, "/api/me/auth/linuxdo/link", map[string]string{"currentPassword": a.config().AdminPassword}, session)
	state := responseCookie(t, start, a.linuxDoCookieName("state"))
	// The provider returns while both credentials are valid. The state claim,
	// its deletion and the identity insert finish at the session deadline.
	deadline := counts.writes + 3
	a.setNow(func() time.Time {
		if counts.writes >= deadline {
			return expires
		}
		return now
	})
	callback := func() string {
		w := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+state.Value+"&code=valid", nil, session, state)
		return redirectResult(t, w)
	}
	if got := callback(); got != "session" || counts.writes < deadline {
		t.Errorf("callback=%q writes=%d want at least %d", got, counts.writes, deadline)
	}
	var identities, states int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM oauth_identities),(SELECT COUNT(*) FROM oauth_login_states)").Scan(&identities, &states); err != nil || identities != 0 || states != 0 {
		t.Fatalf("identities=%d states=%d err=%v", identities, states, err)
	}
	if got := callback(); got != "state" || fake.calls != 1 {
		t.Fatalf("replay=%q exchanges=%d", got, fake.calls)
	}
}
