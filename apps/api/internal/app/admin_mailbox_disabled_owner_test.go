package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 账号主人被停用后仍要能改这个邮箱的显示名/配额/状态；只有「换归属」才需要
// 新主人处于启用状态。旧实现无条件检查当前主人的 disabled，改名都返回 400。
func TestAdminUpdateMailboxWhenOwnerDisabled(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, adminMailbox := defaultAdminUserAndMailbox(t, a)
	domainName := adminMailbox.Address[strings.Index(adminMailbox.Address, "@")+1:]
	mailbox := createTestMailbox(t, admin, adminMailbox.DomainID, "disabledowner", "停用主人", "Passtest123!", map[string]any{
		"ownerEmail": "disabled-owner@" + domainName,
	})
	var ownerID string
	if err := a.db.QueryRow(`SELECT user_id FROM mailboxes WHERE id=?`, mailbox.ID).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE users SET disabled=1 WHERE id=?`, ownerID); err != nil {
		t.Fatal(err)
	}
	var updated Mailbox
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{"displayName": "停用后改名"}, &updated); code != http.StatusOK {
		t.Fatalf("update mailbox with disabled owner code=%d, want 200", code)
	}
	if updated.DisplayName != "停用后改名" {
		t.Fatalf("displayName=%q", updated.DisplayName)
	}

	// 换归属给另一个停用用户仍然要拒绝。
	var other AdminUser
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "disabled-target@" + domainName, "displayName": "停用目标", "password": "Passtest123!",
	}, &other); code != http.StatusCreated {
		t.Fatalf("create target user code=%d", code)
	}
	if _, err := a.db.Exec(`UPDATE users SET disabled=1 WHERE id=?`, other.ID); err != nil {
		t.Fatal(err)
	}
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{"userId": other.ID}, nil); code != http.StatusBadRequest {
		t.Fatalf("reassign to disabled owner code=%d, want 400", code)
	}
}
