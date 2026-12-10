package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// API token 绕过 2FA、默认有效期 90 天，只凭会话就能签发等于给被盗会话
// 留一条比改密更长寿的后门。签发必须再认证，并沿用改密/2FA 的同一套限速。
func TestAPITokenCreationRequiresCurrentPassword(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()

	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	countTokens := func() int {
		t.Helper()
		var n int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM api_tokens`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := countTokens()

	if code := admin.do("POST", "/api/me/api-tokens", map[string]any{
		"name": "no-password", "scopes": []string{"*"},
	}, &map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("create without currentPassword code=%d, want 401", code)
	}
	if code := admin.do("POST", "/api/me/api-tokens", map[string]any{
		"name": "wrong-password", "scopes": []string{"*"}, "currentPassword": "not-the-password",
	}, &map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("create with wrong currentPassword code=%d, want 401", code)
	}
	if got := countTokens(); got != before {
		t.Fatalf("tokens=%d after rejected attempts, want %d", got, before)
	}

	var created struct {
		Token string   `json:"token"`
		Item  APIToken `json:"item"`
	}
	if code := admin.do("POST", "/api/me/api-tokens", map[string]any{
		"name": "with-password", "scopes": []string{"*"}, "currentPassword": "ChangeMe123!",
	}, &created); code != http.StatusCreated {
		t.Fatalf("create with currentPassword code=%d", code)
	}
	if created.Token == "" || created.Item.ID == "" {
		t.Fatalf("created token=%+v", created)
	}
	// 成功后再认证失败计数被清零，不会因为一次输错就把自己锁住。
	if retryAfter, err := a.checkLoginRateLimit(t.Context(), "admin@blue-mail.local", "127.0.0.1"); err != nil || retryAfter > 0 {
		t.Fatalf("rate limit after success retryAfter=%v err=%v", retryAfter, err)
	}

	// 连续错口令必须触发再认证限速，不能变成不限速的口令预言机。
	for i := 0; i < loginRateLimitAccountFailures; i++ {
		code := admin.do("POST", "/api/me/api-tokens", map[string]any{
			"name": "brute", "scopes": []string{"*"}, "currentPassword": "wrong-again",
		}, &map[string]any{})
		if code != http.StatusUnauthorized && code != http.StatusTooManyRequests {
			t.Fatalf("attempt %d code=%d", i, code)
		}
	}
	if code := admin.do("POST", "/api/me/api-tokens", map[string]any{
		"name": "brute-final", "scopes": []string{"*"}, "currentPassword": "ChangeMe123!",
	}, &map[string]any{}); code != http.StatusTooManyRequests {
		t.Fatalf("create after lockout code=%d, want 429", code)
	}
}

// 认证端点以前用 64MB 的通用 JSON 上限：匿名请求发个超大 body 就能让进程
// 分配大量内存。登录/注册/改密/2FA/token 签发都只该收短字段。
func TestAuthEndpointsRejectOversizedBody(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()

	client := &testClient{t: t, server: ts}
	// 正常大小的错口令走完整登录逻辑，返回 401（不是 400）。
	if code := client.do("POST", "/api/auth/login", map[string]any{"email": "admin@blue-mail.local", "password": "wrong"}, &map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("normal-size login code=%d, want 401", code)
	}
	huge := strings.Repeat("a", int(maxAuthRequestBodyBytes)+1024)
	// 超过上限的 body 在解码阶段就被拒（400）；注册接口在关闭开放注册时
	// 会先返回 403，所以只对登录做这条断言。
	if code := client.do("POST", "/api/auth/login", map[string]any{"email": huge, "password": huge}, &map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("oversized login body code=%d, want 400", code)
	}
}
