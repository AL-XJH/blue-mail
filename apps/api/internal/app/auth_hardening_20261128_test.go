package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// SameSite=Lax cookies are still sent by sibling subdomains. A page on
// www.example.test could otherwise POST to mail.example.test with the user's
// session cookie; Origin/Sec-Fetch-Site must stop it.
func TestCrossSiteRequestGuardRejectsSiblingSubdomain(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	if code := client.doWithHeaders("POST", "/api/auth/logout", nil, map[string]string{"Origin": "https://www.example.test"}, nil); code != http.StatusForbidden {
		t.Fatalf("foreign origin code=%d, want 403", code)
	}
	if code := client.doWithHeaders("POST", "/api/auth/logout", nil, map[string]string{"Sec-Fetch-Site": "same-site"}, nil); code != http.StatusForbidden {
		t.Fatalf("same-site fetch code=%d, want 403", code)
	}
	if code := client.do("GET", "/api/me", nil, nil); code != http.StatusOK {
		t.Fatalf("session should survive rejected requests: code=%d", code)
	}
	// 同源请求必须继续放行，否则整个前端都写不了。
	if code := client.doWithHeaders("POST", "/api/auth/logout", nil, map[string]string{
		"Origin":         "http://localhost:5173",
		"Sec-Fetch-Site": "same-origin",
	}, nil); code != http.StatusOK {
		t.Fatalf("same-origin logout code=%d, want 200", code)
	}
}

func TestDuplicateSessionCookieRejected(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	if client.cookie == nil {
		t.Fatal("login did not set a session cookie")
	}

	do := func(cookies ...*http.Cookie) int {
		req, err := http.NewRequest("GET", ts.URL+"/api/me", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if code := do(client.cookie); code != http.StatusOK {
		t.Fatalf("single cookie code=%d, want 200", code)
	}
	// 子域可以种一条 Domain 同名 Cookie；服务端不能替用户猜哪条是真的。
	if code := do(client.cookie, &http.Cookie{Name: "blue_mail_test", Value: "forged"}); code != http.StatusUnauthorized {
		t.Fatalf("duplicate cookie code=%d, want 401", code)
	}
}

// 后台同步必须尊重用户停用和 reauth 状态：前者代表账号已被托管方收回，
// 后者代表再拨也不会成功，继续每 5 分钟打第三方服务没有意义。
func TestDueExternalIMAPAccountsSkipsDisabledUsersAndReauth(t *testing.T) {
	a := newExternalOAuthTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	insertExternalOAuthAccount(t, a, "ximap_due_ok", user.ID, mailbox.ID, "ok@example.test", "ok", "")
	insertExternalOAuthAccount(t, a, "ximap_due_reauth", user.ID, mailbox.ID, "reauth@example.test", "reauth", externalIMAPReauthMessage)

	ids, err := a.dueExternalIMAPAccountIDs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "ximap_due_ok" {
		t.Fatalf("due ids=%v, want [ximap_due_ok]", ids)
	}

	if _, err := a.db.Exec(`UPDATE users SET disabled=1 WHERE id=?`, user.ID); err != nil {
		t.Fatal(err)
	}
	ids, err = a.dueExternalIMAPAccountIDs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("disabled user still due: %v", ids)
	}
	if _, err := a.db.Exec(`UPDATE users SET disabled=0 WHERE id=?`, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE external_imap_accounts SET last_status='reauth' WHERE id=?`, "ximap_due_ok"); err != nil {
		t.Fatal(err)
	}
	ids, err = a.dueExternalIMAPAccountIDs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("reauth account still due: %v", ids)
	}
}

// 自助改密必须解除 Linux.do 绑定：否则外部调用方绑定的第三方身份在改密后仍能登录。
func TestSelfPasswordChangeRevokesLinkedSSO(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("admin login code=%d", code)
	}
	var created struct {
		ID string `json:"id"`
	}
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "sso@blue-mail.local", "displayName": "SSO", "password": "Password123!", "role": "user",
	}, &created); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create user code=%d", code)
	}
	now := a.now().UTC().Format("2006-01-02T15:04:05Z07:00")
	if _, err := a.db.Exec(`INSERT INTO oauth_identities(provider,subject,user_id,username,created_at,updated_at) VALUES(?,?,?,?,?,?)`,
		"linuxdo", "subject-1", created.ID, "attacker", now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO oauth_login_states(token_hash,purpose,user_id,expires_at,created_at) VALUES(?,?,?,?,?)`,
		"state-hash", "login", created.ID, now, now); err != nil {
		t.Fatal(err)
	}

	victim := &testClient{t: t, server: ts}
	if code := victim.do("POST", "/api/auth/login", map[string]string{"email": "sso@blue-mail.local", "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("victim login code=%d", code)
	}
	if code := victim.do("POST", "/api/me/password", map[string]string{
		"currentPassword": "Password123!", "newPassword": "Replacement123!",
	}, nil); code != http.StatusOK {
		t.Fatalf("change password code=%d", code)
	}
	var identities, states int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM oauth_identities WHERE user_id=?`, created.ID).Scan(&identities); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM oauth_login_states WHERE user_id=?`, created.ID).Scan(&states); err != nil {
		t.Fatal(err)
	}
	if identities != 0 || states != 0 {
		t.Fatalf("identities=%d loginStates=%d after password change, want 0/0", identities, states)
	}
	// 当前会话保留，用户不会被踢出正在操作的页面。
	if code := victim.do("GET", "/api/me", nil, nil); code != http.StatusOK {
		t.Fatalf("current session after password change code=%d, want 200", code)
	}
}

// 开启 2FA 时必须踢掉其它已有会话，否则外部调用方的旧 Cookie 还能继续用。
func TestEnablingTwoFactorRevokesOtherSessions(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.TwoFactorEnabled = true })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	owner := &testClient{t: t, server: ts}
	other := &testClient{t: t, server: ts}
	for _, client := range []*testClient{owner, other} {
		if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
			t.Fatalf("login code=%d", code)
		}
	}
	var setup struct {
		Secret string `json:"secret"`
	}
	if code := owner.do("POST", "/api/me/2fa/setup", map[string]string{"currentPassword": "ChangeMe123!"}, &setup); code != http.StatusOK || setup.Secret == "" {
		t.Fatalf("setup code=%d secret=%q", code, setup.Secret)
	}
	code, err := generateTOTP(setup.Secret, a.now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if status := owner.do("POST", "/api/me/2fa/enable", map[string]string{"code": code, "currentPassword": "ChangeMe123!"}, nil); status != http.StatusOK {
		t.Fatalf("enable code=%d", status)
	}
	if status := other.do("GET", "/api/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("other session after enabling 2FA code=%d, want 401", status)
	}
	if status := owner.do("GET", "/api/me", nil, nil); status != http.StatusOK {
		t.Fatalf("owner session after enabling 2FA code=%d, want 200", status)
	}
}

// 停用用户必须是 containment：旧会话和 90 天 API token 不能在重新启用后复活。
func TestDisablingUserRevokesSessionsAndTokens(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("admin login code=%d", code)
	}
	var created struct {
		ID string `json:"id"`
	}
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "victim@blue-mail.local", "displayName": "Victim", "password": "Password123!", "role": "user",
	}, &created); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create user code=%d", code)
	}
	if created.ID == "" {
		t.Fatal("created user has no id")
	}
	victim := &testClient{t: t, server: ts}
	if code := victim.do("POST", "/api/auth/login", map[string]string{"email": "victim@blue-mail.local", "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("victim login code=%d", code)
	}
	var tokenResp struct {
		Token string `json:"token"`
	}
	if code := victim.do("POST", "/api/me/api-tokens", map[string]any{"name": "audit", "scopes": []string{"messages:read"}, "currentPassword": "Password123!"}, &tokenResp); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create api token code=%d", code)
	}
	if tokenResp.Token == "" {
		t.Fatal("api token missing")
	}

	updateBody := map[string]any{"displayName": "Victim", "role": "user", "disabled": true}
	if code := admin.do("POST", "/api/admin/users/"+created.ID, updateBody, nil); code != http.StatusOK {
		t.Fatalf("disable user code=%d", code)
	}
	if code := victim.do("GET", "/api/me", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("old session after disable code=%d, want 401", code)
	}
	var sessions, activeTokens int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id=?`, created.ID).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM api_tokens WHERE user_id=? AND disabled=0`, created.ID).Scan(&activeTokens); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 || activeTokens != 0 {
		t.Fatalf("sessions=%d activeTokens=%d after disable, want 0/0", sessions, activeTokens)
	}

	// 重新启用不能让被撤销的凭据复活。
	updateBody["disabled"] = false
	if code := admin.do("POST", "/api/admin/users/"+created.ID, updateBody, nil); code != http.StatusOK {
		t.Fatalf("re-enable user code=%d", code)
	}
	if code := victim.do("GET", "/api/me", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("old session after re-enable code=%d, want 401", code)
	}
}
