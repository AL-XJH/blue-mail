package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// API token 跳过 2FA、默认有效期 90 天，只凭会话就能签发等于给他人持有的会话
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

func TestAPITokenWriteRollsBackVerificationCode(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	now := time.Now().UTC()
	a.setNow(func() time.Time { return now })
	seed, err := newTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := a.encryptTOTPSecret(seed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret=? WHERE email=?", encrypted, a.config().AdminEmail); err != nil {
		t.Fatal(err)
	}
	path := "/api/me/api-tokens"
	payload := map[string]any{"name": "automation", "scopes": []string{"messages:read"}, "currentPassword": a.config().AdminPassword}
	for _, operation := range []string{"INSERT", "UPDATE"} {
		code, err := generateTOTP(seed, now)
		if err != nil {
			t.Fatal(err)
		}
		payload["twoFactorCode"] = code
		if _, err := a.db.Exec("CREATE TRIGGER fail_token BEFORE " + operation + " ON api_tokens BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"); err != nil {
			t.Fatal(err)
		}
		if status := client.do("POST", path, payload, nil); status != 500 {
			t.Fatalf("%s failure=%d", operation, status)
		}
		if _, err := a.db.Exec("DROP TRIGGER fail_token"); err != nil {
			t.Fatal(err)
		}
		if operation == "INSERT" {
			var out struct{ Item APIToken }
			if status := client.do("POST", path, payload, &out); status != 201 || out.Item.ID == "" {
				t.Fatalf("retry create status=%d", status)
			}
			if status := client.do("POST", path, payload, nil); status != 401 {
				t.Fatalf("replayed code status=%d", status)
			}
			path += "/" + out.Item.ID
			now = now.Add(30 * time.Second)
			payload["scopes"] = []string{"*"}
		} else {
			var out APIToken
			if status := client.do("POST", path, payload, &out); status != 200 || len(out.Scopes) != 1 || out.Scopes[0] != "*" {
				t.Fatalf("retry update status=%d scopes=%v", status, out.Scopes)
			}
		}
	}
}

func TestAPITokenRechecksAccountBeforeIssue(t *testing.T) {
	for _, tc := range []struct {
		change string
		want   int
	}{{"password_hash='changed'", 409}, {"disabled=1", 409}, {"role='user'", 403}} {
		t.Run(tc.change, func(t *testing.T) {
			a := newTestApp(t)
			user, _ := defaultAdminUserAndMailbox(t, a)
			instance := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec("UPDATE users SET "+tc.change+" WHERE id=?", user.ID); err != nil {
					t.Fatal(err)
				}
			})
			w := httptest.NewRecorder()
			body := jsonEncode(map[string]any{"name": "test", "currentPassword": a.config().AdminPassword, "scopes": []string{"*"}})
			req := adminMutationRequest(user, "/api/me/api-tokens", body)
			cookie, err := a.insertSession(req, a.db, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			instance.handleCreateAPIToken(w, req)
			var n int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM api_tokens WHERE user_id=?", user.ID).Scan(&n); err != nil || w.Code != tc.want || n != 0 {
				t.Fatalf("status=%d tokens=%d err=%v", w.Code, n, err)
			}
		})
	}
}

func TestAPITokenRechecksSessionBeforeIssue(t *testing.T) {
	for _, change := range []string{"DELETE FROM sessions", "UPDATE sessions SET expires_at='2000-01-01T00:00:00Z'"} {
		a, client, _ := newAdminPaginationTest(t)
		instance := interleaveBeforeTransaction(t, a, func() {
			if _, err := a.db.Exec(change); err != nil {
				t.Fatal(err)
			}
		})
		req := httptest.NewRequest("POST", "/api/me/api-tokens", strings.NewReader(jsonEncode(map[string]any{"name": "session check", "currentPassword": a.config().AdminPassword, "scopes": []string{"messages:read"}})))
		req.AddCookie(client.cookie)
		w := httptest.NewRecorder()
		instance.requireAuth(http.HandlerFunc(instance.handleCreateAPIToken)).ServeHTTP(w, req)
		var count int
		if err := a.db.QueryRow("SELECT count(*) FROM api_tokens").Scan(&count); err != nil || count != 0 || w.Code != 401 || w.Header().Get("X-BlueMail-Session") != "expired" {
			t.Fatalf("%s status=%d count=%d err=%v", change, w.Code, count, err)
		}
	}
}
