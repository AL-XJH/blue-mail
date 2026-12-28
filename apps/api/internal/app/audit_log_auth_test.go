package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Inspect the persisted rows too: filtering the response alone is insufficient.
func assertAuditOmits(t *testing.T, a *App, values ...string) {
	t.Helper()
	rows, err := a.db.Query("SELECT * FROM admin_audit_logs")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]string, len(cols))
	dest := make([]any, len(cols))
	for i := range buf {
		dest[i] = &buf[i]
	}
	seen := false
	for rows.Next() {
		seen = true
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		for i, v := range buf {
			for _, secret := range values {
				if secret != "" && strings.Contains(v, secret) {
					t.Fatalf("sensitive value persisted in %s", cols[i])
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Fatal("no events to inspect")
	}
}

func TestAdminAuditLoginAndCredentials(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.TwoFactorEnabled = true })
	now := time.Now().UTC()
	a.setNow(func() time.Time { return now })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, a.config().AdminEmail, "ChangeMe123!")
	id := mustAdminUserID(t, a)
	other := &testClient{t: t, server: ts}
	if status := other.do("POST", "/api/auth/login", map[string]string{"email": a.config().AdminEmail, "password": "WrongPassword!"}, nil); status != 401 {
		t.Fatalf("rejected login=%d", status)
	}
	var setup struct{ Secret string }
	if status := admin.do("POST", "/api/me/2fa/setup", map[string]string{"currentPassword": admin.password}, &setup); status != 200 {
		t.Fatalf("setup=%d", status)
	}
	code := func() string {
		t.Helper()
		c, err := generateTOTP(setup.Secret, now)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if status := admin.do("POST", "/api/me/2fa/enable", map[string]string{"currentPassword": admin.password, "code": code()}, nil); status != 200 {
		t.Fatalf("enable=%d", status)
	}
	now = now.Add(31 * time.Second)
	var challenge struct{ ChallengeToken string }
	if status := other.do("POST", "/api/auth/login", map[string]string{"email": a.config().AdminEmail, "password": admin.password}, &challenge); status != 200 || challenge.ChallengeToken == "" {
		t.Fatalf("challenge=%d", status)
	}
	page := readAuditPage(t, admin, "action=auth.login")
	if len(page.Items) != 1 || page.Items[0].Source != "password" || page.Items[0].ActorID != id {
		t.Fatalf("before verification: %+v", page)
	}
	complete := map[string]string{"challengeToken": challenge.ChallengeToken, "twoFactorCode": code()}
	for _, want := range []int{200, 401} {
		if status := other.do("POST", "/api/auth/login", complete, nil); status != want {
			t.Fatalf("challenge status=%d want=%d", status, want)
		}
	}
	now = now.Add(31 * time.Second)
	if status := other.do("POST", "/api/me/2fa/disable", map[string]string{"currentPassword": admin.password, "code": code()}, nil); status != 200 {
		t.Fatalf("disable=%d", status)
	}
	if status := other.do("POST", "/api/me/password", map[string]string{"currentPassword": admin.password, "newPassword": "Replacement123!"}, nil); status != 200 {
		t.Fatalf("password=%d", status)
	}
	page = readAuditPage(t, other, "actorId="+id)
	want := []string{"auth.password.change", "auth.two_factor.disable", "auth.login", "auth.two_factor.enable", "auth.two_factor.setup", "auth.login"}
	if len(page.Items) != len(want) || page.Items[2].Source != "password_totp" {
		t.Fatalf("credential events: %+v", page)
	}
	for i, action := range want {
		if page.Items[i].Action != action {
			t.Errorf("item %d action=%s want %s", i, page.Items[i].Action, action)
		}
	}
	assertAuditOmits(t, a, admin.password, "WrongPassword!", "Replacement123!", a.config().AdminEmail, setup.Secret, challenge.ChallengeToken, admin.cookie.Value, other.cookie.Value)
}

func TestAdminAuditDelegatedAndOrdinaryLogin(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, a.config().AdminEmail, "ChangeMe123!")
	group := createPermissionGroupAsAdmin(t, admin, "operators", []string{PermissionUsersView})
	delegate := createUserWithGroups(t, admin, "ops@example.test", []string{group})
	createUserWithGroups(t, admin, "regular@example.test", nil)
	loginAs(t, ts, "ops@example.test", "Password123!")
	loginAs(t, ts, "regular@example.test", "Password123!")
	page := readAuditPage(t, admin, "action=auth.login")
	if len(page.Items) != 2 || page.Items[0].ActorID != delegate || page.Items[0].ActorRole != "user" {
		t.Fatalf("login events: %+v", page)
	}
}

func TestAdminAuditLinuxDoLogin(t *testing.T) {
	a := newTestApp(t)
	fake := &fakeLinuxDoOAuthClient{profile: linuxDoProfile{Subject: "private-subject", Username: "private-account", DisplayName: "Private Name"}}
	enableLinuxDoForTest(a, false, fake)
	id := mustAdminUserID(t, a)
	if err := a.bindLinuxDoIdentity(t.Context(), id, fake.profile); err != nil {
		t.Fatal(err)
	}
	state, err := a.createLinuxDoLoginState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rec := serveLinuxDoRequest(t, a, http.MethodGet, "/api/auth/linuxdo/callback?state="+state+"&code=valid", nil, &http.Cookie{Name: a.linuxDoCookieName("state"), Value: state})
	if redirectResult(t, rec) != "success" {
		t.Fatalf("SSO status=%d", rec.Code)
	}
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts, cookie: responseCookie(t, rec, a.config().CookieName)}
	page := readAuditPage(t, admin, "action=auth.login&source=linuxdo")
	if len(page.Items) != 1 || page.Items[0].ActorID != id {
		t.Fatalf("SSO events: %+v", page)
	}
	assertAuditOmits(t, a, state, admin.cookie.Value, fake.profile.Subject, fake.profile.Username)
}

func TestAdminAuditOpenAPIPasswordReset(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	box := createTestMailbox(t, admin, mustDefaultDomainID(t, a), "reset-owner", "Reset Owner", "Password123!", nil)
	operator := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "operator", []string{"users:reset-password"})}
	path := "/api/open/v1/mailboxes/" + box.ID + "/password"
	auditRequest(t, operator, "POST", path, map[string]string{"password": "short"}, 400)
	auditRequest(t, operator, "POST", path, map[string]string{"password": "UpdatedPassword123!"}, 200)
	items := auditActions(t, admin, "action=user.password.reset", "user.password.reset")
	if items[0].Source != "api_token" || items[0].ActorID != mustAdminUserID(t, a) || box.UserID == "" || items[0].TargetID != box.UserID {
		t.Fatal("reset was not attributed to the token owner and affected user")
	}
	assertAuditOmits(t, a, operator.bearer, hashToken(operator.bearer), box.Address, "UpdatedPassword123!")
}
