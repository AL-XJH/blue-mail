package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type fakeLinuxDoOAuthClient struct {
	profile linuxDoProfile
	err     error
	calls   int
}

func (f *fakeLinuxDoOAuthClient) AuthorizationURL(clientID, redirectURI, state string) string {
	values := url.Values{"client_id": {clientID}, "redirect_uri": {redirectURI}, "state": {state}}
	return "https://linuxdo.test/authorize?" + values.Encode()
}

func (f *fakeLinuxDoOAuthClient) ExchangeProfile(context.Context, string, string, string, string) (linuxDoProfile, error) {
	f.calls++
	return f.profile, f.err
}

func (a *App) createLinuxDoRegistrationChallenge(ctx context.Context, profile linuxDoProfile) (string, error) {
	return a.insertLinuxDoRegistrationChallenge(ctx, a.db, profile)
}

func (a *App) bindLinuxDoIdentity(ctx context.Context, userID string, profile linuxDoProfile) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := a.bindLinuxDoIdentityTx(ctx, tx, userID, profile); err != nil {
		return err
	}
	return tx.Commit()
}

func enableLinuxDoForTest(a *App, registration bool, client linuxDoOAuthClient) {
	a.updateConfig(func(cfg *Config) { cfg.LinuxDoSSOEnabled = true })
	a.updateConfig(func(cfg *Config) { cfg.LinuxDoRegistrationEnabled = registration })
	a.updateConfig(func(cfg *Config) { cfg.LinuxDoClientID = "client-id" })
	a.updateConfig(func(cfg *Config) { cfg.LinuxDoClientSecret = "client-secret" })
	a.linuxDoOAuth = client
}

func serveLinuxDoRequest(t *testing.T, a *App, method, target string, body any, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, target, bytes.NewReader(raw))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	a.Router().ServeHTTP(rec, req)
	return rec
}

func responseCookie(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == name && cookie.Value != "" {
			return cookie
		}
	}
	t.Fatalf("response does not contain cookie %q", name)
	return nil
}

func redirectResult(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return location.Query().Get("linuxdo")
}

func TestLinuxDoSubjectNormalization(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		raw  string
		want string
		ok   bool
	}{
		{name: "number", raw: "123456", want: "123456", ok: true},
		{name: "string", raw: "\"123456\"", want: "123456", ok: true},
		{name: "trimmed string", raw: "\"  abc-123  \"", want: "abc-123", ok: true},
		{name: "missing", raw: "null"},
		{name: "negative", raw: "-1"},
		{name: "object", raw: "{}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := linuxDoSubject(json.RawMessage(test.raw))
			if test.ok && (err != nil || got != test.want) {
				t.Fatalf("linuxDoSubject(%s)=(%q,%v), want %q", test.raw, got, err, test.want)
			}
			if !test.ok && err == nil {
				t.Fatalf("linuxDoSubject(%s) unexpectedly succeeded with %q", test.raw, got)
			}
		})
	}
}

func TestLinuxDoOAuthContractAndEligibility(t *testing.T) {
	t.Parallel()
	client := &linuxDoHTTPClient{}
	authorize, err := url.Parse(client.AuthorizationURL("client", "https://mail.example.test/api/auth/linuxdo/callback", "state"))
	if err != nil {
		t.Fatal(err)
	}
	if authorize.Scheme+"://"+authorize.Host+authorize.Path != linuxDoAuthorizeURL || authorize.Query().Get("scope") != "user" || authorize.Query().Get("response_type") != "code" {
		t.Fatalf("unexpected authorize URL: %s", authorize.String())
	}
	active, silenced := true, false
	profile, err := linuxDoProfileFromUserInfo(linuxDoUserInfo{ID: json.RawMessage("123"), Username: "linux-user", Active: &active, Silenced: &silenced})
	if err != nil || profile.Subject != "123" || profile.DisplayName != "linux-user" {
		t.Fatalf("eligible profile=%+v err=%v", profile, err)
	}
	inactive := false
	if _, err := linuxDoProfileFromUserInfo(linuxDoUserInfo{ID: json.RawMessage("123"), Username: "linux-user", Active: &inactive, Silenced: &silenced}); !errors.Is(err, errLinuxDoIneligible) {
		t.Fatalf("inactive error=%v", err)
	}
	muted := true
	if _, err := linuxDoProfileFromUserInfo(linuxDoUserInfo{ID: json.RawMessage("123"), Username: "linux-user", Active: &active, Silenced: &muted}); !errors.Is(err, errLinuxDoIneligible) {
		t.Fatalf("silenced error=%v", err)
	}
	if _, err := linuxDoProfileFromUserInfo(linuxDoUserInfo{ID: json.RawMessage("123"), Username: "linux-user"}); err == nil {
		t.Fatal("missing active/silenced fields were accepted")
	}
}

func TestLinuxDoStateIsHashedExpiringAndSingleUse(t *testing.T) {
	a := newTestApp(t)
	enableLinuxDoForTest(a, false, &fakeLinuxDoOAuthClient{})
	rec := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/start", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("start status=%d body=%s", rec.Code, rec.Body.String())
	}
	stateCookie := responseCookie(t, rec, a.linuxDoCookieName("state"))
	if !stateCookie.HttpOnly || stateCookie.SameSite != http.SameSiteLaxMode || stateCookie.Path != "/api/auth/linuxdo/callback" || stateCookie.MaxAge != int(linuxDoOAuthStateTTL.Seconds()) {
		t.Fatalf("unexpected state cookie: %+v", stateCookie)
	}
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state := location.Query().Get("state")
	if state == "" || state != stateCookie.Value {
		t.Fatal("state URL/cookie mismatch")
	}
	var stored string
	if err := a.db.QueryRow("SELECT token_hash FROM oauth_login_states").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == state || stored != hashToken(state) {
		t.Fatal("state was not stored only as a hash")
	}
	if _, err := a.consumeLinuxDoState(context.Background(), state, ""); err != nil {
		t.Fatalf("first consume: %v", err)
	}
	if _, err := a.consumeLinuxDoState(context.Background(), state, ""); err == nil {
		t.Fatal("replayed state was accepted")
	}
	expired := "expired-state"
	now := a.now().UTC()
	if _, err := a.db.Exec("INSERT INTO oauth_login_states(token_hash,purpose,user_id,expires_at,created_at) VALUES(?,?,?,?,?)", hashToken(expired), "login", nil, now.Add(-time.Minute).Format(time.RFC3339Nano), now.Add(-time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.consumeLinuxDoState(context.Background(), expired, ""); err == nil {
		t.Fatal("expired state was accepted")
	}
	mismatch, err := a.createLinuxDoLoginState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	mismatchResponse := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+mismatch+"&code=valid", nil, &http.Cookie{Name: a.linuxDoCookieName("state"), Value: "different"})
	if redirectResult(t, mismatchResponse) != "state" {
		t.Fatalf("mismatched cookie result=%q", redirectResult(t, mismatchResponse))
	}
	if _, err := a.consumeLinuxDoState(context.Background(), mismatch, ""); err != nil {
		t.Fatalf("cookie mismatch consumed server-side state: %v", err)
	}
}

func TestLinuxDoCallbackFailuresDoNotLeakOrReuseState(t *testing.T) {
	a := newTestApp(t)
	fake := &fakeLinuxDoOAuthClient{err: errLinuxDoIneligible}
	enableLinuxDoForTest(a, false, fake)
	state, err := a.createLinuxDoLoginState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stateCookie := &http.Cookie{Name: a.linuxDoCookieName("state"), Value: state}
	rec := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+url.QueryEscape(state)+"&code=secret-code", nil, stateCookie)
	if rec.Code != http.StatusFound || redirectResult(t, rec) != "ineligible" {
		t.Fatalf("callback status=%d location=%s", rec.Code, rec.Header().Get("Location"))
	}
	if strings.Contains(rec.Body.String()+rec.Header().Get("Location"), "secret-code") {
		t.Fatal("authorization code leaked in callback response")
	}
	rec = serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+url.QueryEscape(state)+"&code=again", nil, stateCookie)
	if redirectResult(t, rec) != "state" || fake.calls != 1 {
		t.Fatalf("replayed callback result=%q calls=%d", redirectResult(t, rec), fake.calls)
	}
	cancelState, err := a.createLinuxDoLoginState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rec = serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+url.QueryEscape(cancelState)+"&error=access_denied", nil, &http.Cookie{Name: a.linuxDoCookieName("state"), Value: cancelState})
	if redirectResult(t, rec) != "cancelled" || fake.calls != 1 {
		t.Fatalf("cancel result=%q calls=%d", redirectResult(t, rec), fake.calls)
	}
}

func TestLinuxDoBoundLoginAndLocalTwoFactor(t *testing.T) {
	a := newTestApp(t)
	fake := &fakeLinuxDoOAuthClient{profile: linuxDoProfile{Subject: "42", Username: "linux-user", DisplayName: "Linux User"}}
	enableLinuxDoForTest(a, false, fake)
	user, _ := defaultAdminUserAndMailbox(t, a)
	if err := a.bindLinuxDoIdentity(context.Background(), user.ID, fake.profile); err != nil {
		t.Fatal(err)
	}
	state, err := a.createLinuxDoLoginState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rec := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+state+"&code=valid", nil, &http.Cookie{Name: a.linuxDoCookieName("state"), Value: state})
	if rec.Code != http.StatusFound || redirectResult(t, rec) != "success" {
		t.Fatalf("login status=%d location=%s", rec.Code, rec.Header().Get("Location"))
	}
	_ = responseCookie(t, rec, a.config().CookieName)

	secret := "JBSWY3DPEHPK3PXP"
	if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret=? WHERE id=?", secret, user.ID); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(cfg *Config) { cfg.TwoFactorEnabled = false })
	state, err = a.createLinuxDoLoginState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rec = serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+state+"&code=valid", nil, &http.Cookie{Name: a.linuxDoCookieName("state"), Value: state})
	if redirectResult(t, rec) != "2fa" {
		t.Fatalf("2fa callback location=%s", rec.Header().Get("Location"))
	}
	challengeCookie := responseCookie(t, rec, a.linuxDoCookieName("2fa"))
	wrong := serveLinuxDoRequest(t, a, http.MethodPost, "/api/auth/linuxdo/2fa", map[string]string{"code": "000000"}, challengeCookie)
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("wrong 2fa status=%d", wrong.Code)
	}
	code, err := generateTOTP(secret, a.now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	ok := serveLinuxDoRequest(t, a, http.MethodPost, "/api/auth/linuxdo/2fa", map[string]string{"code": code}, challengeCookie)
	if ok.Code != http.StatusOK {
		t.Fatalf("2fa status=%d body=%s", ok.Code, ok.Body.String())
	}
	_ = responseCookie(t, ok, a.config().CookieName)
	replay := serveLinuxDoRequest(t, a, http.MethodPost, "/api/auth/linuxdo/2fa", map[string]string{"code": code}, challengeCookie)
	if replay.Code != http.StatusUnauthorized {
		t.Fatalf("replayed 2fa challenge status=%d", replay.Code)
	}
}

func TestLinuxDoLoginRejectsUnboundAndDisabledUsers(t *testing.T) {
	a := newTestApp(t)
	fake := &fakeLinuxDoOAuthClient{profile: linuxDoProfile{Subject: "unbound", Username: "unbound", DisplayName: "Unbound"}}
	enableLinuxDoForTest(a, false, fake)
	callback := func() *httptest.ResponseRecorder {
		state, err := a.createLinuxDoLoginState(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+state+"&code=valid", nil, &http.Cookie{Name: a.linuxDoCookieName("state"), Value: state})
	}
	if rec := callback(); redirectResult(t, rec) != "unbound" {
		t.Fatalf("unbound result=%q", redirectResult(t, rec))
	}
	user, _ := defaultAdminUserAndMailbox(t, a)
	if err := a.bindLinuxDoIdentity(context.Background(), user.ID, fake.profile); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE users SET disabled=1 WHERE id=?", user.ID); err != nil {
		t.Fatal(err)
	}
	if rec := callback(); redirectResult(t, rec) != "disabled" {
		t.Fatalf("disabled result=%q", redirectResult(t, rec))
	}
}

func TestLinuxDoRegistrationIsTransactionalAndSingleUse(t *testing.T) {
	a := newTestApp(t)
	profile := linuxDoProfile{Subject: "registration-1", Username: "new-user", DisplayName: "Linux Name"}
	enableLinuxDoForTest(a, true, &fakeLinuxDoOAuthClient{profile: profile})
	token, err := a.createLinuxDoRegistrationChallenge(context.Background(), profile)
	if err != nil {
		t.Fatal(err)
	}
	registrationCookie := &http.Cookie{Name: a.linuxDoCookieName("registration"), Value: token}
	pending := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/pending-registration", nil, registrationCookie)
	if pending.Code != http.StatusOK {
		t.Fatalf("pending status=%d body=%s", pending.Code, pending.Body.String())
	}
	var pendingBody struct {
		Username string
		Domains  []PublicDomain
	}
	if err := json.Unmarshal(pending.Body.Bytes(), &pendingBody); err != nil {
		t.Fatal(err)
	}
	if pendingBody.Username != profile.Username || len(pendingBody.Domains) == 0 {
		t.Fatalf("pending body=%+v", pendingBody)
	}
	payload := map[string]string{"domainId": pendingBody.Domains[0].ID, "localPart": "linux-user", "displayName": "", "password": "Password123!"}
	rec := serveLinuxDoRequest(t, a, http.MethodPost, "/api/auth/linuxdo/register", payload, registrationCookie)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register status=%d body=%s", rec.Code, rec.Body.String())
	}
	var userID, displayName, subject string
	if err := a.db.QueryRow("SELECT id,display_name FROM users WHERE email=?", "linux-user@"+pendingBody.Domains[0].Name).Scan(&userID, &displayName); err != nil {
		t.Fatal(err)
	}
	if displayName != profile.DisplayName {
		t.Fatalf("display name=%q want=%q", displayName, profile.DisplayName)
	}
	if err := a.db.QueryRow("SELECT subject FROM oauth_identities WHERE user_id=?", userID).Scan(&subject); err != nil || subject != profile.Subject {
		t.Fatalf("identity subject=%q err=%v", subject, err)
	}
	replay := serveLinuxDoRequest(t, a, http.MethodPost, "/api/auth/linuxdo/register", payload, registrationCookie)
	if replay.Code != http.StatusUnauthorized {
		t.Fatalf("registration replay status=%d", replay.Code)
	}
	a.updateConfig(func(cfg *Config) { cfg.ReservedMailboxPrefixes = "reserved" })
	reservedProfile := linuxDoProfile{Subject: "registration-2", Username: "reserved-user", DisplayName: "Reserved"}
	reservedToken, err := a.createLinuxDoRegistrationChallenge(context.Background(), reservedProfile)
	if err != nil {
		t.Fatal(err)
	}
	reserved := serveLinuxDoRequest(t, a, http.MethodPost, "/api/auth/linuxdo/register", map[string]string{"domainId": pendingBody.Domains[0].ID, "localPart": "reserved", "password": "Password123!"}, &http.Cookie{Name: a.linuxDoCookieName("registration"), Value: reservedToken})
	if reserved.Code != http.StatusForbidden {
		t.Fatalf("reserved registration status=%d", reserved.Code)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM users WHERE email=?", "reserved@"+pendingBody.Domains[0].Name).Scan(&count); err != nil || count != 0 {
		t.Fatalf("reserved registration count=%d err=%v", count, err)
	}
}

func TestLinuxDoRegistrationRollsBackWhenSessionInsertFails(t *testing.T) {
	a := newTestApp(t)
	profile := linuxDoProfile{Subject: "registration-session-failure", Username: "new-user", DisplayName: "Linux Name"}
	enableLinuxDoForTest(a, true, &fakeLinuxDoOAuthClient{profile: profile})
	token, err := a.createLinuxDoRegistrationChallenge(context.Background(), profile)
	if err != nil {
		t.Fatal(err)
	}
	domains, err := a.activePublicDomains(context.Background())
	if err != nil || len(domains) == 0 {
		t.Fatalf("active domains=%d err=%v", len(domains), err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER reject_registration_session BEFORE INSERT ON sessions BEGIN SELECT RAISE(ABORT, 'synthetic session failure'); END"); err != nil {
		t.Fatal(err)
	}
	rec := serveLinuxDoRequest(t, a, http.MethodPost, "/api/auth/linuxdo/register", map[string]string{
		"domainId": domains[0].ID, "localPart": "session-failure", "password": "Password123!",
	}, &http.Cookie{Name: a.linuxDoCookieName("registration"), Value: token})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("register status=%d body=%s", rec.Code, rec.Body.String())
	}
	var users, identities, challenges int
	err = a.db.QueryRow("SELECT (SELECT COUNT(*) FROM users WHERE email=?),(SELECT COUNT(*) FROM oauth_identities WHERE subject=?),(SELECT COUNT(*) FROM oauth_registration_challenges WHERE token_hash=?)", "session-failure@"+domains[0].Name, profile.Subject, hashToken(token)).Scan(&users, &identities, &challenges)
	if err != nil {
		t.Fatal(err)
	}
	if users != 0 || identities != 0 || challenges != 1 {
		t.Fatalf("partial registration after session failure: users=%d identities=%d challenges=%d", users, identities, challenges)
	}
}

func TestLinuxDoLinkAndUnlinkRequireReauthentication(t *testing.T) {
	a := newTestApp(t)
	fake := &fakeLinuxDoOAuthClient{profile: linuxDoProfile{Subject: "linked-1", Username: "linked-user", DisplayName: "Linked"}}
	enableLinuxDoForTest(a, false, fake)
	user, _ := defaultAdminUserAndMailbox(t, a)
	sessionRecorder := httptest.NewRecorder()
	if err := a.issueSession(sessionRecorder, httptest.NewRequest(http.MethodGet, "/", nil), user.ID); err != nil {
		t.Fatal(err)
	}
	sessionCookie := responseCookie(t, sessionRecorder, a.config().CookieName)
	wrong := serveLinuxDoRequest(t, a, http.MethodPost, "/api/me/auth/linuxdo/link", map[string]string{"currentPassword": "wrong"}, sessionCookie)
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password link status=%d", wrong.Code)
	}
	start := serveLinuxDoRequest(t, a, http.MethodPost, "/api/me/auth/linuxdo/link", map[string]string{"currentPassword": "ChangeMe123!"}, sessionCookie)
	if start.Code != http.StatusOK {
		t.Fatalf("link start status=%d body=%s", start.Code, start.Body.String())
	}
	var startBody struct{ URL string }
	if err := json.Unmarshal(start.Body.Bytes(), &startBody); err != nil {
		t.Fatal(err)
	}
	authorizeURL, err := url.Parse(startBody.URL)
	if err != nil {
		t.Fatal(err)
	}
	state := authorizeURL.Query().Get("state")
	stateCookie := responseCookie(t, start, a.linuxDoCookieName("state"))
	callback := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+state+"&code=valid", nil, sessionCookie, stateCookie)
	if redirectResult(t, callback) != "linked" {
		t.Fatalf("link callback location=%s", callback.Header().Get("Location"))
	}
	var boundUserID string
	if err := a.db.QueryRow("SELECT user_id FROM oauth_identities WHERE provider=? AND subject=?", linuxDoProvider, fake.profile.Subject).Scan(&boundUserID); err != nil || boundUserID != user.ID {
		t.Fatalf("bound user=%q err=%v", boundUserID, err)
	}
	wrong = serveLinuxDoRequest(t, a, http.MethodDelete, "/api/me/auth/linuxdo", map[string]string{"currentPassword": "wrong"}, sessionCookie)
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password unlink status=%d", wrong.Code)
	}
	unlink := serveLinuxDoRequest(t, a, http.MethodDelete, "/api/me/auth/linuxdo", map[string]string{"currentPassword": "ChangeMe123!"}, sessionCookie)
	if unlink.Code != http.StatusOK {
		t.Fatalf("unlink status=%d body=%s", unlink.Code, unlink.Body.String())
	}
	if _, err := a.linuxDoLoginUser(context.Background(), fake.profile.Subject); !errors.Is(err, errNotFound) {
		t.Fatalf("identity still linked: %v", err)
	}
}

func TestLinuxDoSettingsHideAndPreserveClientSecret(t *testing.T) {
	a := newTestApp(t)
	server := httptest.NewServer(a.Router())
	defer server.Close()
	admin := &testClient{t: t, server: server}
	var login map[string]any
	if code := admin.do(http.MethodPost, "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login status=%d body=%v", code, login)
	}
	var settings SystemSettings
	if code := admin.do(http.MethodGet, "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("settings status=%d", code)
	}
	payload := systemSettingsPayload(settings)
	payload["linuxDoSSOEnabled"] = true
	payload["linuxDoRegistrationEnabled"] = true
	payload["linuxDoClientId"] = "linuxdo-client"
	payload["linuxDoClientSecret"] = "top-secret"
	var updated map[string]any
	if code := admin.do(http.MethodPost, "/api/admin/settings", payload, &updated); code != http.StatusOK {
		t.Fatalf("update settings status=%d body=%v", code, updated)
	}
	if _, exposed := updated["linuxDoClientSecret"]; exposed {
		t.Fatal("settings response exposed linuxDoClientSecret")
	}
	if updated["linuxDoClientSecretSet"] != true || updated["linuxDoCallbackUrl"] != "http://localhost:5173/api/auth/linuxdo/callback" {
		t.Fatalf("unexpected Linux.do settings response: %v", updated)
	}
	payload["linuxDoClientSecret"] = ""
	if code := admin.do(http.MethodPost, "/api/admin/settings", payload, &updated); code != http.StatusOK {
		t.Fatalf("blank secret update status=%d body=%v", code, updated)
	}
	if a.config().LinuxDoClientSecret != "top-secret" {
		t.Fatal("blank Client Secret did not preserve the configured value")
	}
	var stored string
	// 配置了加密密钥时，库里只能存 enc:v1: 密文，不能落明文。
	if err := a.db.QueryRow("SELECT value FROM system_settings WHERE key=?", "linuxDoClientSecret").Scan(&stored); err != nil || stored == "top-secret" || !strings.HasPrefix(stored, "enc:v1:") {
		t.Fatalf("stored secret=%q err=%v", stored, err)
	}
	var public PublicSettings
	if code := admin.do(http.MethodGet, "/api/public/settings", nil, &public); code != http.StatusOK || !public.LinuxDoSSOEnabled || !public.LinuxDoRegistrationEnabled {
		t.Fatalf("public settings status=%d body=%+v", code, public)
	}
}

func TestLinuxDoChallengeCompletionIsAtomic(t *testing.T) {
	for _, scenario := range []string{"session-write", "revoked", "unavailable-key"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			enableLinuxDoForTest(a, false, &fakeLinuxDoOAuthClient{})
			a.updateConfig(func(c *Config) { c.NotificationSecretKey = "linuxdo-original-key" })
			id, token, code := loginChallengeFixture(t, a)
			cookie := &http.Cookie{Name: a.linuxDoCookieName("2fa"), Value: token}
			submit := func(instance *App) *httptest.ResponseRecorder {
				return serveLinuxDoRequest(t, instance, http.MethodPost, "/api/auth/linuxdo/2fa", map[string]string{"code": code}, cookie)
			}
			instance := a
			want, remaining := 500, 1
			switch scenario {
			case "session-write":
				if _, err := a.db.Exec("CREATE TRIGGER reject_session BEFORE INSERT ON sessions BEGIN SELECT RAISE(ABORT, 'unavailable'); END"); err != nil {
					t.Fatal(err)
				}
			case "revoked":
				want, remaining = 401, 0
				instance = interleaveBeforeTransaction(t, a, func() {
					if _, err := a.db.Exec("DELETE FROM login_challenges WHERE user_id=?", id); err != nil {
						t.Fatal(err)
					}
				})
			case "unavailable-key":
				a.updateConfig(func(c *Config) { c.NotificationSecretKey = "wrong-key" })
			}
			w := submit(instance)
			var challenges, sessions, step, failures int
			err := a.db.QueryRow("SELECT (SELECT count(*) FROM login_challenges),(SELECT count(*) FROM sessions),two_factor_last_counter,(SELECT count(*) FROM login_rate_limits) FROM users WHERE id=?", id).Scan(&challenges, &sessions, &step, &failures)
			if err != nil || w.Code != want || challenges != remaining || sessions != 0 || step != 0 || failures != 0 {
				t.Fatalf("status=%d challenges=%d sessions=%d step=%d failures=%d err=%v", w.Code, challenges, sessions, step, failures, err)
			}
			if scenario == "revoked" {
				return
			}
			if len(w.Result().Cookies()) != 0 {
				t.Fatal("retryable failure modified cookies")
			}
			if _, err := a.db.Exec("DROP TRIGGER IF EXISTS reject_session"); err != nil {
				t.Fatal(err)
			}
			a.updateConfig(func(c *Config) { c.NotificationSecretKey = "linuxdo-original-key" })
			if w := submit(a); w.Code != 200 {
				t.Fatalf("retry=%d", w.Code)
			} else {
				responseCookie(t, w, a.config().CookieName)
			}
			if w := submit(a); w.Code != 401 {
				t.Fatalf("replay=%d", w.Code)
			}
		})
	}
}

func TestLinuxDoRegistrationReadFailures(t *testing.T) {
	a := newTestApp(t)
	enableLinuxDoForTest(a, true, &fakeLinuxDoOAuthClient{})
	token, err := a.createLinuxDoRegistrationChallenge(t.Context(), linuxDoProfile{Subject: "read-errors", Username: "read-errors"})
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: a.linuxDoCookieName("registration"), Value: token}
	a.updateConfig(func(cfg *Config) { cfg.LinuxDoRegistrationGroupIDs = "custom" })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.linuxDoRegistrationGroupIDs(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("group query error = %v", err)
	}
	payload := map[string]string{"domainId": "unavailable", "localPart": "read-errors", "password": "Password123!"}
	register := func() int {
		return serveLinuxDoRequest(t, a, http.MethodPost, "/api/auth/linuxdo/register", payload, cookie).Code
	}
	if got := register(); got != http.StatusBadRequest {
		t.Fatalf("missing domain status=%d", got)
	}
	if _, err := a.db.Exec("ALTER TABLE domains RENAME TO unavailable_domains"); err != nil {
		t.Fatal(err)
	}
	if got := register(); got != http.StatusInternalServerError {
		t.Fatalf("domain query failure status=%d", got)
	}
	if _, err := a.db.Exec("ALTER TABLE oauth_registration_challenges RENAME TO unavailable_challenges"); err != nil {
		t.Fatal(err)
	}
	if got := register(); got != http.StatusInternalServerError {
		t.Fatalf("challenge query failure status=%d", got)
	}
	if rec := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/pending-registration", nil, cookie); rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "oauth_registration_challenges") {
		t.Fatalf("pending response=%d %s", rec.Code, rec.Body.String())
	}
}

func TestLinuxDoBoundLoginQueries(t *testing.T) {
	a, counts := countedAdminApp(t)
	seedAdminTarget(t, a, 2)
	profile := linuxDoProfile{Subject: "42", Username: "test"}
	enableLinuxDoForTest(a, false, &fakeLinuxDoOAuthClient{profile: profile})
	if err := a.bindLinuxDoIdentity(t.Context(), "target", profile); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	*counts = adminSQLCounts{}
	a.finishLinuxDoLogin(w, httptest.NewRequest(http.MethodGet, "/api/auth/linuxdo/callback", nil), profile, linuxDoCallbackGuard{a.config(), a.now().Add(linuxDoOAuthStateTTL)})
	if redirectResult(t, w) != "success" || len(w.Result().Cookies()) != 1 {
		t.Fatal("bound login failed")
	}
	// Three login reads plus two reads for the audit actor and grants.
	// The identity refresh and session insert are followed by audit schema
	// initialization and the audit insert.
	if counts.reads != 5 || counts.writes != 4 {
		t.Fatalf("bound sign-in SQL: %+v", *counts)
	}
	var audits int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM admin_audit_logs WHERE actor_id=? AND action=? AND source=?",
		"target", "auth.login", "linuxdo").Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("bound sign-in audit rows=%d err=%v", audits, err)
	}
}
