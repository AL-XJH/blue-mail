package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// R2-178：开了两步验证的账号签 API token 只验密码，等于留一条 90 天的
// 2FA 跳过——持有他人会话的人铸一枚 token 就再也不需要动态码。
func TestAPITokenCreationRequiresTwoFactorWhenEnabled(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.TwoFactorEnabled = true })
	clock := time.Now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return clock })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	var setup struct {
		Secret string `json:"secret"`
	}
	if code := client.do("POST", "/api/me/2fa/setup", map[string]string{"currentPassword": "ChangeMe123!"}, &setup); code != http.StatusOK || setup.Secret == "" {
		t.Fatalf("2fa setup code=%d secret=%q", code, setup.Secret)
	}
	code, err := generateTOTP(setup.Secret, a.now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	var enabled struct {
		User User `json:"user"`
	}
	if status := client.do("POST", "/api/me/2fa/enable", map[string]string{"code": code, "currentPassword": "ChangeMe123!"}, &enabled); status != http.StatusOK || !enabled.User.TwoFactorEnabled {
		t.Fatalf("2fa enable status=%d user=%+v", status, enabled.User)
	}

	payload := map[string]any{"name": "ci", "scopes": []string{"messages:read"}, "currentPassword": "ChangeMe123!"}
	var out map[string]any
	if status := client.do("POST", "/api/me/api-tokens", payload, &out); status != http.StatusUnauthorized {
		t.Fatalf("token creation without two factor code status=%d body=%v, want 401", status, out)
	}
	var rows int
	if err := a.db.QueryRow(`SELECT COUNT(1) FROM api_tokens WHERE name='ci'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("token was created without a two factor code")
	}
	// 前一步已经消耗掉当前 30 秒窗口，换一个 step 再签。
	clock = clock.Add(31 * time.Second)
	code, err = generateTOTP(setup.Secret, a.now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	payload["twoFactorCode"] = code
	var created struct {
		Token string   `json:"token"`
		Item  APIToken `json:"item"`
	}
	if status := client.do("POST", "/api/me/api-tokens", payload, &created); status != http.StatusCreated || created.Token == "" {
		t.Fatalf("token creation with two factor code status=%d body=%+v", status, created)
	}
}

// R2-180：更新路径以前按读出来的快照整行重写，改个名字就会把别人刚禁用的
// token 一起复活（disabled 取的是快照里的 0）。
func TestAPITokenRenameDoesNotResurrectDisabled(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	var created struct {
		Item APIToken `json:"item"`
	}
	if code := client.do("POST", "/api/me/api-tokens", map[string]any{
		"name": "old-name", "scopes": []string{"messages:read"}, "currentPassword": "ChangeMe123!",
	}, &created); code != http.StatusCreated {
		t.Fatalf("create code=%d", code)
	}
	tokenPath := "/api/me/api-tokens/" + created.Item.ID
	var out map[string]any
	if code := client.do("POST", tokenPath, map[string]any{"disabled": true}, &out); code != http.StatusOK {
		t.Fatalf("disable code=%d body=%v", code, out)
	}
	if code := client.do("POST", tokenPath, map[string]any{"name": "new-name"}, &out); code != http.StatusOK {
		t.Fatalf("rename code=%d body=%v", code, out)
	}
	var name string
	var disabled int
	if err := a.db.QueryRow(`SELECT name,disabled FROM api_tokens WHERE id=?`, created.Item.ID).Scan(&name, &disabled); err != nil {
		t.Fatal(err)
	}
	if name != "new-name" {
		t.Fatalf("name=%q, want new-name", name)
	}
	if disabled != 1 {
		t.Fatalf("rename re-enabled a disabled token")
	}
}
