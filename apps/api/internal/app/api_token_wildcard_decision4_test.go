package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 决策4：普通用户请求 "*" scope（创建或更新）一律 403；管理员仍可签发。
func TestAPITokenWildcardScopeRequiresAdmin(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("admin login code=%d", code)
	}
	if code := admin.do("POST", "/api/me/api-tokens", map[string]any{"name": "admin-star", "scopes": []string{"*"}, "currentPassword": "ChangeMe123!"}, &map[string]any{}); code != http.StatusCreated {
		t.Fatalf("admin * token code=%d, want 201", code)
	}
	if code := admin.do("POST", "/api/admin/users", map[string]any{"email": "plain@blue-mail.local", "displayName": "Plain", "password": "Password123!", "role": "user"}, &map[string]any{}); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create user code=%d", code)
	}
	user := &testClient{t: t, server: ts}
	if code := user.do("POST", "/api/auth/login", map[string]string{"email": "plain@blue-mail.local", "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("user login code=%d", code)
	}
	if code := user.do("POST", "/api/me/api-tokens", map[string]any{"name": "star", "scopes": []string{"*"}, "currentPassword": "Password123!"}, &map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("non-admin * create code=%d, want 403", code)
	}
	var created struct {
		Item APIToken `json:"item"`
	}
	if code := user.do("POST", "/api/me/api-tokens", map[string]any{"name": "msg", "scopes": []string{"messages:read"}, "currentPassword": "Password123!"}, &created); code != http.StatusCreated || created.Item.ID == "" {
		t.Fatalf("non-admin messages token code=%d item=%+v", code, created.Item)
	}
	if code := user.do("POST", "/api/me/api-tokens/"+created.Item.ID, map[string]any{"scopes": []string{"*"}, "currentPassword": "Password123!"}, &map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("non-admin * update code=%d, want 403", code)
	}
}
