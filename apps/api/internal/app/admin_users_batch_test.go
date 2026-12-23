package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAttachUsersAuthorizationBatchMatchesPerUser(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	ctx := context.Background()
	_, _ = defaultAdminUserAndMailbox(t, a)

	// 第二个用户不在 users 表里时计数为 0；换成真实库里已有用户验证完整一致性
	rows, err := a.db.QueryContext(ctx, `SELECT id,email,role FROM users`)
	if err != nil {
		t.Fatal(err)
	}
	type idEmailRole struct{ id, email, role string }
	var all []idEmailRole
	for rows.Next() {
		var r idEmailRole
		if err := rows.Scan(&r.id, &r.email, &r.role); err != nil {
			t.Fatal(err)
		}
		all = append(all, r)
	}
	rows.Close()
	batchItems := make([]AdminUser, len(all))
	for i, r := range all {
		batchItems[i] = AdminUser{User: User{ID: r.id, Email: r.email, Role: r.role}}
	}
	if err := a.attachUsersAuthorizationBatch(ctx, batchItems); err != nil {
		t.Fatal(err)
	}
	for i, r := range all {
		want, err := a.authorizationForUser(ctx, r.id, r.role)
		if err != nil {
			t.Fatal(err)
		}
		got := batchItems[i]
		if len(got.Permissions) != len(want.Permissions) || len(got.PermissionGroupIDs) != len(want.GroupIDs) {
			t.Fatalf("user %s mismatch: got perms=%v groups=%v, want perms=%v groups=%v", r.id, got.Permissions, got.PermissionGroupIDs, want.Permissions, want.GroupIDs)
		}
		if got.Limits != want.Limits {
			t.Fatalf("user %s limits mismatch: got %+v want %+v", r.id, got.Limits, want.Limits)
		}
	}
}
