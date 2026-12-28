package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const lane9RegistrationInvitesPath = "/api/admin/registration-invites"

func createLane9RegistrationInvite(t *testing.T, admin *testClient, uses int, groups ...string) RegistrationInvite {
	t.Helper()
	var invite RegistrationInvite
	payload := map[string]any{"maxUses": uses}
	if len(groups) > 0 {
		payload["permissionGroupIds"] = groups
	}
	if status := admin.do(http.MethodPost, lane9RegistrationInvitesPath, payload, &invite); status != http.StatusCreated || invite.ID == "" || invite.Revision == "" {
		t.Fatalf("create invite: status=%d has ID=%t has revision=%t", status, invite.ID != "", invite.Revision != "")
	}
	return invite
}

func TestLane9InviteLastUseInvalidatesAdminSelection(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	enableInviteRegistration(t, admin)
	group := createAssignableGroup(t, admin, "Invite mailbox readers", []string{PermissionMailAccess, PermissionMailRead})
	invite := createLane9RegistrationInvite(t, admin, 1, group.ID)
	spare := createLane9RegistrationInvite(t, admin, 2)
	domain := mustDefaultDomainID(t, a)
	payload := func(local string) map[string]string {
		return map[string]string{"email": local + "@example.test", "password": "RegistrationFixture123!", "inviteCode": invite.Code, "domainId": domain, "localPart": local}
	}

	winner := &testClient{t: t, server: admin.server}
	var registered struct{ User User }
	// An independent request spends the last use after the first request's
	// preflight and before it opens its write transaction.
	interleaved := false
	instance := interleaveBeforeTransaction(t, a, func() {
		interleaved = true
		if status := winner.do(http.MethodPost, "/api/auth/register", payload("invite-winner"), &registered); status != http.StatusCreated || winner.cookie == nil {
			t.Fatalf("winner registration: status=%d session=%t", status, winner.cookie != nil)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/auth/register", strings.NewReader(jsonEncode(payload("invite-loser"))))
	response := httptest.NewRecorder()
	instance.Router().ServeHTTP(response, req)
	if !interleaved || response.Code != http.StatusForbidden || len(response.Result().Cookies()) != 0 {
		t.Fatalf("loser registration: interleaved=%t status=%d cookies=%d", interleaved, response.Code, len(response.Result().Cookies()))
	}
	var losingUsers, losingMailboxes, uses int
	if err := a.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM users WHERE email=?),
		(SELECT COUNT(*) FROM mailboxes WHERE domain_id=? AND local_part=?),
		used_count FROM registration_invites WHERE id=?`,
		"invite-loser@example.test", domain, "invite-loser", invite.ID).Scan(&losingUsers, &losingMailboxes, &uses); err != nil || losingUsers != 0 || losingMailboxes != 0 || uses != 1 {
		t.Fatalf("after contention: users=%d mailboxes=%d uses=%d err=%v", losingUsers, losingMailboxes, uses, err)
	}

	_, _, code := loginChallengeFixture(t, a)
	type selection struct {
		ID       string `json:"id"`
		Revision string `json:"revision"`
	}
	revoke := func(selected selection, want int) {
		t.Helper()
		var result struct{ Revoked int }
		args := map[string]any{"currentPassword": admin.password, "twoFactorCode": code, "items": []selection{{spare.ID, spare.Revision}, selected}}
		if status := admin.do(http.MethodPost, lane9RegistrationInvitesPath+"/revoke", args, &result); status != want || (want == http.StatusOK && result.Revoked != 2) {
			t.Fatalf("batch revoke: status=%d want=%d revoked=%d", status, want, result.Revoked)
		}
	}
	revoke(selection{invite.ID, invite.Revision}, http.StatusConflict)
	var page struct{ Items []RegistrationInvite }
	if status := admin.do(http.MethodGet, lane9RegistrationInvitesPath, nil, &page); status != http.StatusOK || len(page.Items) != 2 {
		t.Fatalf("invite list after stale revoke: status=%d items=%d", status, len(page.Items))
	}
	pos := slices.IndexFunc(page.Items, func(item RegistrationInvite) bool { return item.ID == invite.ID })
	if pos < 0 {
		t.Fatal("exhausted invite missing after stale revoke")
	}
	updated := page.Items[pos]
	if updated.UsedCount != 1 || updated.RemainingUses != 0 || updated.Revision == invite.Revision {
		t.Fatalf("redemption not reflected in selection: used=%d remaining=%d revision changed=%t", updated.UsedCount, updated.RemainingUses, updated.Revision != invite.Revision)
	}
	// The conflict leaves the other invite and the administrator's second
	// factor usable. Revocation affects codes without removing redeemed grants.
	revoke(selection{invite.ID, updated.Revision}, http.StatusOK)
	if status := admin.do(http.MethodGet, lane9RegistrationInvitesPath, nil, &page); status != http.StatusOK || len(page.Items) != 0 {
		t.Fatalf("invite list after refresh and revoke: status=%d items=%d", status, len(page.Items))
	}
	var me struct{ User User }
	if status := winner.do(http.MethodGet, "/api/me", nil, &me); status != http.StatusOK || me.User.ID != registered.User.ID || !slices.Equal(me.User.PermissionGroupIDs, []string{group.ID}) {
		t.Fatalf("redeemed session or group changed: status=%d same user=%t groups=%v", status, me.User.ID == registered.User.ID, me.User.PermissionGroupIDs)
	}
	var mailboxes struct{ Items []Mailbox }
	if status := winner.do(http.MethodGet, "/api/mail/mailboxes", nil, &mailboxes); status != http.StatusOK || len(mailboxes.Items) != 1 || mailboxes.Items[0].LocalPart != "invite-winner" {
		t.Fatalf("winner mailbox after revoke: status=%d count=%d", status, len(mailboxes.Items))
	}
}
