package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 管理端创建用户、重置口令、重置 2FA 都是「会话被他人控制即可持久化」的动作，
// 必须再验证操作者当前密码；API token 创建/备份恢复早已如此。
func TestAdminSensitiveActionsRequireCurrentPassword(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")

	// 无 currentPassword 的原始客户端（不经过测试辅助自动填入）。
	raw := &testClient{t: t, server: ts, cookie: admin.cookie}
	var before int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if code := raw.do("POST", "/api/admin/users", map[string]any{
		"email": "no-reauth@example.test", "displayName": "No Reauth", "role": "user", "password": "Password123!",
	}, &body); code != http.StatusUnauthorized {
		t.Fatalf("create without currentPassword code=%d body=%v, want 401", code, body)
	}
	if code := raw.do("POST", "/api/admin/users", map[string]any{
		"email": "wrong-reauth@example.test", "displayName": "Wrong Reauth", "role": "user", "password": "Password123!",
		"currentPassword": "wrong-password",
	}, &body); code != http.StatusUnauthorized {
		t.Fatalf("create with wrong currentPassword code=%d body=%v, want 401", code, body)
	}
	var after int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("failed reauth created users: %d -> %d", before, after)
	}

	var created AdminUser
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "reauth-target@example.test", "displayName": "Reauth Target", "role": "user", "password": "Password123!",
	}, &created); code != http.StatusCreated {
		t.Fatalf("create with currentPassword code=%d body=%+v", code, created)
	}
	var ok map[string]any
	if code := raw.do("POST", "/api/admin/users/"+created.ID+"/password", map[string]string{"password": "NewPassword123!"}, &ok); code != http.StatusUnauthorized {
		t.Fatalf("reset password without currentPassword code=%d body=%v, want 401", code, ok)
	}
	if code := raw.do("POST", "/api/admin/users/"+created.ID+"/two-factor/reset", map[string]any{}, &ok); code != http.StatusUnauthorized {
		t.Fatalf("reset 2fa without currentPassword code=%d body=%v, want 401", code, ok)
	}
	if code := admin.do("POST", "/api/admin/users/"+created.ID+"/password", map[string]string{"password": "NewPassword123!"}, &ok); code != http.StatusOK {
		t.Fatalf("reset password with currentPassword code=%d body=%v", code, ok)
	}
	if code := admin.do("POST", "/api/admin/users/"+created.ID+"/two-factor/reset", nil, &ok); code != http.StatusOK {
		t.Fatalf("reset 2fa with currentPassword code=%d body=%v", code, ok)
	}
}
