package app

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRegistrationConflictsReleaseTransaction(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	a.updateConfig(func(cfg *Config) { cfg.InviteRegistrationEnabled = true; cfg.OpenRegistration = false })
	domain := mustDefaultDomainID(t, a)
	var invite RegistrationInvite
	if code := admin.do("POST", "/api/admin/registration-invites", map[string]any{"maxUses": 1}, &invite); code != 201 {
		t.Fatal(code)
	}
	if code := admin.do("POST", "/api/admin/mailboxes", map[string]any{"userId": mustAdminUserID(t, a), "domainId": domain, "localPart": "taken"}, nil); code != 201 {
		t.Fatal(code)
	}
	if _, err := a.db.Exec("INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) SELECT 'owner','occupied@'||name,'Owner','user','unused','','' FROM domains WHERE id=?", domain); err != nil {
		t.Fatal(err)
	}
	if code := admin.do("POST", "/api/admin/aliases", map[string]string{"domainId": domain, "source": "alias-taken", "destination": "other@example.test"}, nil); code != 201 {
		t.Fatal(code)
	}
	for i, prefix := range []string{"taken", "occupied", "alias-taken", "race"} {
		instance := a
		if prefix == "race" {
			instance = interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec("INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('racing','new@example.test','Racing','user','unused','','')"); err != nil {
					t.Fatal(err)
				}
			})
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		payload := map[string]string{"email": "new@example.test", "password": "Password123!", "inviteCode": invite.Code, "domainId": domain, "localPart": prefix}
		req := httptest.NewRequestWithContext(ctx, "POST", "/api/auth/register", strings.NewReader(jsonEncode(payload)))
		w := httptest.NewRecorder()
		instance.handleRegister(w, req)
		cancel()
		var uses, failures, users int
		err := a.db.QueryRow("SELECT used_count,(SELECT COALESCE(SUM(failure_count),0) FROM login_rate_limits WHERE scope='ip'),(SELECT count(*) FROM users WHERE email='new@example.test' AND id<>'racing') FROM registration_invites WHERE id=?", invite.ID).Scan(&uses, &failures, &users)
		if err != nil || w.Code != 409 || uses != 0 || users != 0 || failures != i+1 {
			t.Fatalf("%s status=%d uses=%d users=%d failures=%d err=%v", prefix, w.Code, uses, users, failures, err)
		}
	}
}

func TestRegistrationSessionFailureIsRetryable(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	enableInviteRegistration(t, admin)
	var invite RegistrationInvite
	if code := admin.do("POST", "/api/admin/registration-invites", map[string]int{"maxUses": 1}, &invite); code != 201 {
		t.Fatal(code)
	}
	if _, err := a.db.Exec("CREATE TRIGGER reject_session BEFORE INSERT ON sessions BEGIN SELECT RAISE(ABORT,'session unavailable'); END"); err != nil {
		t.Fatal(err)
	}
	client := &testClient{t: t, server: admin.server}
	payload := map[string]string{"email": "retry@example.test", "password": "Password123!", "inviteCode": invite.Code, "domainId": mustDefaultDomainID(t, a), "localPart": "retry"}
	if code := client.do("POST", "/api/auth/register", payload, nil); code != 500 || client.cookie != nil {
		t.Fatalf("failure status=%d cookie=%t", code, client.cookie != nil)
	}
	var used, users, boxes int
	if err := a.db.QueryRow("SELECT used_count,(SELECT COUNT(*) FROM users WHERE email=?),(SELECT COUNT(*) FROM mailboxes WHERE local_part=?) FROM registration_invites WHERE id=?", payload["email"], payload["localPart"], invite.ID).Scan(&used, &users, &boxes); err != nil || used != 0 || users != 0 || boxes != 0 {
		t.Fatalf("used=%d users=%d boxes=%d err=%v", used, users, boxes, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER reject_session"); err != nil {
		t.Fatal(err)
	}
	var registered, me struct{ User User }
	if code := client.do("POST", "/api/auth/register", payload, &registered); code != 201 || registered.User.MailboxCount != 1 || len(registered.User.Permissions) == 0 {
		t.Fatalf("retry status=%d boxes=%d permissions=%d", code, registered.User.MailboxCount, len(registered.User.Permissions))
	}
	if code := client.do("GET", "/api/me", nil, &me); code != 200 || me.User.ID != registered.User.ID || me.User.Email != payload["email"] {
		t.Fatalf("session status=%d", code)
	}
}

func TestRegistrationClosedDuringRequest(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	enableInviteRegistration(t, admin)
	var invite RegistrationInvite
	if code := admin.do("POST", "/api/admin/registration-invites", map[string]int{"maxUses": 1}, &invite); code != 201 {
		t.Fatal(code)
	}
	var instance *App
	instance = interleaveBeforeTransaction(t, a, func() { instance.updateConfig(func(cfg *Config) { cfg.InviteRegistrationEnabled = false }) })
	payload := map[string]string{"email": "closed@example.test", "password": "Password123!", "inviteCode": invite.Code}
	req := httptest.NewRequest("POST", "/api/auth/register", strings.NewReader(jsonEncode(payload)))
	w := httptest.NewRecorder()
	instance.handleRegister(w, req)
	if w.Code != 403 || a.validateRegistrationInvite(t.Context(), invite.Code) != nil {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestRegistrationPolicyChangeRollsBackInvite(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	enableInviteRegistration(t, admin)
	var invite RegistrationInvite
	if got := admin.do("POST", "/api/admin/registration-invites", map[string]int{"maxUses": 1}, &invite); got != 201 {
		t.Fatal(got)
	}
	payload := map[string]string{"email": "policy@example.test", "password": "Password123!", "inviteCode": invite.Code, "domainId": mustDefaultDomainID(t, a), "localPart": "chosen"}
	for _, tc := range []struct {
		name   string
		change func(*Config)
		status int
	}{
		{"reserved", func(c *Config) { c.ReservedMailboxPrefixes = "CHOSEN" }, 403},
		{"verification", func(c *Config) { c.TurnstileEnabled = true }, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var instance *App
			instance = interleaveBeforeTransaction(t, a, func() { instance.updateConfig(tc.change) })
			req := httptest.NewRequest("POST", "/api/auth/register", strings.NewReader(jsonEncode(payload)))
			w := httptest.NewRecorder()
			instance.handleRegister(w, req)
			if w.Code != tc.status || len(w.Result().Cookies()) != 0 {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			var used, users, boxes int
			err := a.db.QueryRow("SELECT used_count,(SELECT COUNT(*) FROM users WHERE email=?),(SELECT COUNT(*) FROM mailboxes WHERE local_part=?) FROM registration_invites WHERE id=?", payload["email"], payload["localPart"], invite.ID).Scan(&used, &users, &boxes)
			if err != nil || used != 0 || users != 0 || boxes != 0 {
				t.Fatalf("used=%d users=%d boxes=%d err=%v", used, users, boxes, err)
			}
		})
	}
}
