package app

import (
	"slices"
	"testing"
)

const auditTokenPath = "/api/me/api-tokens"

type auditTokenResult struct {
	Item  APIToken
	Token string
}

func createAuditToken(t *testing.T, client *testClient) auditTokenResult {
	t.Helper()
	var result auditTokenResult
	if code := client.do("POST", auditTokenPath, map[string]any{
		"name": "private token label", "currentPassword": client.password, "scopes": []string{"messages:read", "messages:send"},
	}, &result); code != 201 || result.Item.ID == "" || result.Token == "" {
		t.Fatalf("create token status=%d", code)
	}
	return result
}

func TestAdminAuditTokenLifecycle(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	first := createAuditToken(t, admin)
	path := auditTokenPath + "/" + first.Item.ID
	auditRequest(t, admin, "POST", path, map[string]any{}, 200)
	auditRequest(t, admin, "POST", path, map[string]any{"name": "new private label", "scopes": []string{"messages:read"}}, 200)
	auditRequest(t, admin, "POST", path, map[string]any{"scopes": []string{"*"}}, 401)
	auditRequest(t, admin, "POST", path+"/rotate", map[string]string{"currentPassword": "wrong-password"}, 401)
	var rotated auditTokenResult
	if code := admin.do("POST", path+"/rotate", map[string]string{"currentPassword": admin.password}, &rotated); code != 200 || rotated.Token == "" || rotated.Token == first.Token {
		t.Fatalf("rotate status=%d", code)
	}
	bearer := &testClient{t: t, server: admin.server, bearer: rotated.Token}
	auditRequest(t, bearer, "GET", auditLogsURL, nil, 401)
	for range 2 {
		auditRequest(t, admin, "POST", auditTokenPath+"/revoke", map[string]string{"tokenId": first.Item.ID, "currentPassword": admin.password}, 200)
	}
	auditRequest(t, admin, "DELETE", path, nil, 200)
	auditRequest(t, admin, "DELETE", path, nil, 404)
	events := auditActions(t, admin, "targetId="+first.Item.ID, "api_token.delete", "api_token.revoke", "api_token.rotate", "api_token.update", "api_token.create")
	if !slices.Equal(events[3].Fields, []string{"name", "scopes"}) {
		t.Fatalf("updated fields=%v", events[3].Fields)
	}
	assertAuditOmits(t, a, first.Token, hashToken(first.Token), rotated.Token, hashToken(rotated.Token), admin.password,
		"private token label", "new private label", "messages:read", "messages:send")
}

func TestAdminAuditBulkTokenRevocation(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	first, second := createAuditToken(t, admin), createAuditToken(t, admin)
	createAuditToken(t, admin)
	batch := map[string]any{"currentPassword": admin.password, "tokenIds": []string{first.Item.ID, "missing"}}
	auditRequest(t, admin, "POST", auditTokenPath+"/revoke", batch, 404)
	batch["tokenIds"] = []string{first.Item.ID}
	auditRequest(t, admin, "POST", auditTokenPath+"/revoke", batch, 200)
	batch["tokenIds"] = []string{first.Item.ID, second.Item.ID}
	auditRequest(t, admin, "POST", auditTokenPath+"/revoke", batch, 200)
	for range 2 {
		auditRequest(t, admin, "POST", auditTokenPath+"/revoke", map[string]any{"all": true, "currentPassword": admin.password}, 200)
	}
	auditActions(t, admin, "targetId="+mustAdminUserID(t, a), "api_token.revoke_all", "api_token.revoke_batch")
}

func TestAdminAuditWriteFailureDoesNotLoseToken(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	if _, err := a.db.Exec(`CREATE TRIGGER fail_audit BEFORE INSERT ON admin_audit_logs
		BEGIN SELECT RAISE(ABORT,'journal unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	created := createAuditToken(t, admin)
	var stored string
	if err := a.db.QueryRow("SELECT token_hash FROM api_tokens WHERE id=?", created.Item.ID).Scan(&stored); err != nil || stored != hashToken(created.Token) {
		t.Fatalf("missing committed credential: %v", err)
	}
	auditActions(t, admin, "action=api_token.create")
}
