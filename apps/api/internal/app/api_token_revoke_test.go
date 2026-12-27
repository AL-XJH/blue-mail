package app

import (
	"testing"
	"time"
)

func TestAPITokenRevokeOneAndAll(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/api-tokens"
	const revoke = path + "/revoke"
	first := createTestAPIToken(t, client, "first")
	second := createTestAPIToken(t, client, "second")
	var firstID, secondID string
	for token, id := range map[string]*string{first: &firstID, second: &secondID} {
		if err := a.db.QueryRow("SELECT id FROM api_tokens WHERE token_hash=?", hashToken(token)).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	bearer := &testClient{t: t, server: client.server, bearer: first}
	if status := bearer.do("GET", "/api/open/domains", nil, nil); status != 200 {
		t.Fatal(status)
	}
	if status := client.do("POST", path+"/"+secondID, map[string]bool{"disabled": true}, nil); status != 200 {
		t.Fatal(status)
	}
	for _, req := range []map[string]any{{}, {"tokenId": " "}, {"tokenId": firstID, "all": true}, {"all": false}} {
		if status := client.do("POST", revoke, req, nil); status != 400 {
			t.Fatal(req, status)
		}
	}
	req := map[string]any{"tokenId": firstID}
	if status := client.do("POST", revoke, req, nil); status != 401 {
		t.Fatal(status)
	}
	req["currentPassword"] = client.password
	for _, want := range []int{1, 0} {
		var out struct {
			OK      bool
			Revoked int
		}
		if status := client.do("POST", revoke, req, &out); status != 200 || !out.OK || out.Revoked != want {
			t.Fatal(status, out)
		}
	}
	if status := bearer.do("GET", "/api/open/domains", nil, nil); status != 401 {
		t.Fatal(status)
	}
	if status := client.do("POST", path+"/"+firstID, map[string]any{"disabled": false, "currentPassword": client.password}, nil); status != 409 {
		t.Fatal(status)
	}
	user, _ := defaultAdminUserAndMailbox(t, a)
	item, err := a.apiTokenByID(t.Context(), user.ID, firstID)
	if err != nil || !item.Revoked || !item.Disabled || item.Name != "first" || item.LastUsedAt == nil {
		t.Fatal(item, err)
	}
	item, err = a.apiTokenByID(t.Context(), user.ID, secondID)
	if err != nil || item.Revoked || !item.Disabled {
		t.Fatal(item, err)
	}
	if status := client.do("POST", "/api/admin/users", map[string]string{"email": "other@blue-mail.local", "displayName": "other", "password": "Password123!", "role": "user"}, nil); status != 201 {
		t.Fatal(status)
	}
	other := &testClient{t: t, server: client.server}
	if status := other.do("POST", "/api/auth/login", map[string]string{"email": "other@blue-mail.local", "password": "Password123!"}, nil); status != 200 {
		t.Fatal(status)
	}
	otherToken := createTestAPIToken(t, other, "other")
	var foreignID string
	if err := a.db.QueryRow("SELECT id FROM api_tokens WHERE token_hash=?", hashToken(otherToken)).Scan(&foreignID); err != nil {
		t.Fatal(err)
	}
	req["tokenId"] = foreignID
	if status := client.do("POST", revoke, req, nil); status != 404 {
		t.Fatal(status)
	}
	createTestAPIToken(t, client, "third")
	for _, want := range []int{2, 0} {
		var out struct{ Revoked int }
		if status := client.do("POST", revoke, map[string]any{"all": true, "currentPassword": client.password}, &out); status != 200 || out.Revoked != want {
			t.Fatal(status, out)
		}
	}
	var list struct{ Items []APIToken }
	if status := other.do("GET", path, nil, &list); status != 200 || len(list.Items) != 1 || list.Items[0].Revoked || list.Items[0].Disabled {
		t.Fatal(status, list)
	}
	var stillValid int
	if err := a.db.QueryRow("SELECT count(*) FROM api_tokens WHERE user_id=? AND (disabled<>1 OR token_hash NOT LIKE 'revoked:%')", user.ID).Scan(&stillValid); err != nil || stillValid != 0 {
		t.Fatal(stillValid, err)
	}
}

func TestAPITokenRevokeRollsBackTOTP(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	createTestAPIToken(t, client, "automation")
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
	if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret=? WHERE email=?", stored, a.config().AdminEmail); err != nil {
		t.Fatal(err)
	}
	const path = "/api/me/api-tokens/revoke"
	req := map[string]any{"currentPassword": client.password, "all": true}
	if status := client.do("POST", path, req, nil); status != 401 {
		t.Fatal(status)
	}
	code, err := generateTOTP(seed, now)
	if err != nil {
		t.Fatal(err)
	}
	req["twoFactorCode"] = code
	if _, err := a.db.Exec("CREATE TRIGGER block_revoke BEFORE UPDATE ON api_tokens BEGIN SELECT RAISE(ABORT,'blocked'); END"); err != nil {
		t.Fatal(err)
	}
	if status := client.do("POST", path, req, nil); status != 500 {
		t.Fatal(status)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_revoke"); err != nil {
		t.Fatal(err)
	}
	var out struct{ Revoked int }
	if status := client.do("POST", path, req, &out); status != 200 || out.Revoked != 1 {
		t.Fatal(status, out)
	}
	if status := client.do("POST", path, req, nil); status != 401 {
		t.Fatal(status)
	}
}
