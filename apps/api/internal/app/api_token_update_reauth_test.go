package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 创建 token 从 .171 起要求当前密码（被盗会话不能凭空铸 90 天全权 token）。
// 更新路径以前只看会话：同一枚已泄露的低权 token 可以被改 scopes 升成 "*"、
// 延长有效期或重新启用，等于绕过创建路径的再认证。
func TestAPITokenUpdateRequiresCurrentPasswordForEscalation(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	var created struct {
		Token string   `json:"token"`
		Item  APIToken `json:"item"`
	}
	if code := admin.do("POST", "/api/me/api-tokens", map[string]any{
		"name": "least-privilege", "scopes": []string{"messages:read"}, "currentPassword": "ChangeMe123!",
	}, &created); code != http.StatusCreated {
		t.Fatalf("create api token code=%d body=%+v", code, created)
	}
	tokenPath := "/api/me/api-tokens/" + created.Item.ID

	// 改名是纯元数据，不要求密码。
	if code := admin.do("POST", tokenPath, map[string]any{"name": "renamed"}, &map[string]any{}); code != http.StatusOK {
		t.Fatalf("rename without password code=%d", code)
	}

	// 不提供密码就扩权：401，且库里的 scopes 不能变。
	if code := admin.do("POST", tokenPath, map[string]any{"scopes": []string{"*"}}, &map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("scope escalation without password code=%d, want 401", code)
	}
	var storedScopes string
	if err := a.db.QueryRow(`SELECT scopes_json FROM api_tokens WHERE id=?`, created.Item.ID).Scan(&storedScopes); err != nil {
		t.Fatal(err)
	}
	if storedScopes != `["messages:read"]` {
		t.Fatalf("scopes changed without password: %s", storedScopes)
	}

	// 错密码同样拒绝。
	if code := admin.do("POST", tokenPath, map[string]any{"scopes": []string{"*"}, "currentPassword": "wrong-password"}, &map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("scope escalation with wrong password code=%d, want 401", code)
	}

	// 正确密码才允许扩权。
	var updated APIToken
	if code := admin.do("POST", tokenPath, map[string]any{"scopes": []string{"*"}, "currentPassword": "ChangeMe123!"}, &updated); code != http.StatusOK {
		t.Fatalf("scope escalation with password code=%d body=%+v", code, updated)
	}
	if len(updated.Scopes) != 1 || updated.Scopes[0] != "*" {
		t.Fatalf("scopes after update=%v, want [*]", updated.Scopes)
	}

	// 相同的 scopes 再次提交属于幂等保存，不能再要一次密码。
	if code := admin.do("POST", tokenPath, map[string]any{"scopes": []string{"*"}}, &map[string]any{}); code != http.StatusOK {
		t.Fatalf("idempotent scope update code=%d, want 200", code)
	}

	// 缩短有效期是收敛操作，不要求密码。
	shortExpiry := a.now().UTC().Add(30 * 24 * time.Hour).Format(time.RFC3339Nano)
	if code := admin.do("POST", tokenPath, map[string]any{"expiresAt": shortExpiry}, &map[string]any{}); code != http.StatusOK {
		t.Fatalf("expiry shortening without password code=%d, want 200", code)
	}

	// 延长有效期需要密码。
	newExpiry := a.now().UTC().Add(365 * 24 * time.Hour).Format(time.RFC3339Nano)
	if code := admin.do("POST", tokenPath, map[string]any{"expiresAt": newExpiry}, &map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("expiry extension without password code=%d, want 401", code)
	}
	if code := admin.do("POST", tokenPath, map[string]any{"expiresAt": newExpiry, "currentPassword": "ChangeMe123!"}, &map[string]any{}); code != http.StatusOK {
		t.Fatalf("expiry extension with password code=%d", code)
	}

	// 禁用是收敛操作，不需要密码；重新启用需要。
	if code := admin.do("POST", tokenPath, map[string]any{"disabled": true}, &map[string]any{}); code != http.StatusOK {
		t.Fatalf("disable without password code=%d", code)
	}
	if code := admin.do("POST", tokenPath, map[string]any{"disabled": false}, &map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("re-enable without password code=%d, want 401", code)
	}
	var disabled int
	if err := a.db.QueryRow(`SELECT disabled FROM api_tokens WHERE id=?`, created.Item.ID).Scan(&disabled); err != nil {
		t.Fatal(err)
	}
	if disabled != 1 {
		t.Fatalf("token was re-enabled without password")
	}
	if code := admin.do("POST", tokenPath, map[string]any{"disabled": false, "currentPassword": "ChangeMe123!"}, &map[string]any{}); code != http.StatusOK {
		t.Fatalf("re-enable with password code=%d", code)
	}
}
