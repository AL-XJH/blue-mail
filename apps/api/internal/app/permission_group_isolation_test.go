package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func loginAs(t *testing.T, ts *httptest.Server, email, password string) *testClient {
	t.Helper()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": email, "password": password}, &login); code != http.StatusOK {
		t.Fatalf("%s login=%d body=%v", email, code, login)
	}
	return client
}

func createPermissionGroupAsAdmin(t *testing.T, admin *testClient, name string, permissions []string) string {
	t.Helper()
	var group struct {
		ID string `json:"id"`
	}
	if code := admin.do("POST", "/api/admin/permission-groups", map[string]any{
		"name": name, "permissions": permissions,
	}, &group); code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("create group %q code=%d", name, code)
	}
	return group.ID
}

func createUserWithGroups(t *testing.T, admin *testClient, email string, groupIDs []string) string {
	t.Helper()
	var user struct {
		ID string `json:"id"`
	}
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": email, "displayName": email, "password": "Password123!",
		"role": "user", "permissionGroupIds": groupIDs,
	}, &user); code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("create user %q code=%d", email, code)
	}
	return user.ID
}

func groupPermissionSet(t *testing.T, a *App, groupID string) map[string]bool {
	t.Helper()
	var raw string
	if err := a.db.QueryRow(`SELECT permissions_json FROM permission_groups WHERE id=?`, groupID).Scan(&raw); err != nil {
		t.Fatalf("load group %s: %v", groupID, err)
	}
	out := map[string]bool{}
	for _, permission := range decodeStoredPermissions(raw) {
		out[permission] = true
	}
	return out
}

// 组成员天然「持有」本组全部权限，所以「编辑组要求持有组权限」这条检查对成员恒真。
// 不能因此让成员一条请求把整组权限清空——那会把队友硬锁死（不会回落到普通用户组）。
func TestPermissionGroupMemberCannotStripTeamPermissions(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")

	teamGroup := createPermissionGroupAsAdmin(t, admin, "邮件团队", []string{PermissionMailAccess, PermissionAdminOverview})
	leadGroup := createPermissionGroupAsAdmin(t, admin, "团队管理员", []string{PermissionGroupsUpdate})
	createUserWithGroups(t, admin, "lead@blue-mail.local", []string{teamGroup, leadGroup})
	createUserWithGroups(t, admin, "member@blue-mail.local", []string{teamGroup})

	lead := loginAs(t, ts, "lead@blue-mail.local", "Password123!")

	var body map[string]any
	if code := lead.do("POST", "/api/admin/permission-groups/"+teamGroup, map[string]any{
		"name": "邮件团队", "permissions": []string{},
	}, &body); code != http.StatusForbidden {
		t.Fatalf("member-strip of team permissions code=%d body=%v, want 403", code, body)
	}
	remaining := groupPermissionSet(t, a, teamGroup)
	if !remaining[PermissionMailAccess] || !remaining[PermissionAdminOverview] {
		t.Fatalf("group permissions were mutated: %v", remaining)
	}

	// 成员仍能读写邮件：被清空的组不会回落到普通用户组，权限是真的丢了。
	member := loginAs(t, ts, "member@blue-mail.local", "Password123!")
	var me struct {
		User User `json:"user"`
	}
	if code := member.do("GET", "/api/me", nil, &me); code != http.StatusOK {
		t.Fatalf("member me code=%d", code)
	}
	if !userHasPermission(&me.User, PermissionMailAccess) {
		t.Fatal("member lost mail.access after the rejected strip")
	}

	// 只删「在别的分组里也持有」的权限是允许的（lead 通过 leadGroup 持有 mail.access）。
	leadGroupTwo := createPermissionGroupAsAdmin(t, admin, "团队管理员2", []string{PermissionGroupsUpdate, PermissionMailAccess})
	createUserWithGroups(t, admin, "lead2@blue-mail.local", []string{teamGroup, leadGroupTwo})
	lead2 := loginAs(t, ts, "lead2@blue-mail.local", "Password123!")
	if code := lead2.do("POST", "/api/admin/permission-groups/"+teamGroup, map[string]any{
		"name": "邮件团队", "permissions": []string{PermissionAdminOverview},
	}, &body); code != http.StatusOK {
		t.Fatalf("removing a permission held outside the group code=%d body=%v, want 200", code, body)
	}
	afterRemoval := groupPermissionSet(t, a, teamGroup)
	if afterRemoval[PermissionMailAccess] || !afterRemoval[PermissionAdminOverview] {
		t.Fatalf("replacement permissions not applied: %v", afterRemoval)
	}
}

// 删除组会撤销它带的全部权限；只持 admin.permission_groups.delete 的委派账号
// 不能删掉带高权权限的组（旧实现没有这条校验，200 直接删掉）。
func TestDeletePermissionGroupRequiresHoldingItsPermissions(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")

	highGroup := createPermissionGroupAsAdmin(t, admin, "域名管理员组", []string{PermissionDomainsUpdate})
	deskGroup := createPermissionGroupAsAdmin(t, admin, "组管理台", []string{PermissionGroupsDelete})
	createUserWithGroups(t, admin, "group-desk@blue-mail.local", []string{deskGroup})

	desk := loginAs(t, ts, "group-desk@blue-mail.local", "Password123!")
	var body map[string]any
	if code := desk.do("DELETE", "/api/admin/permission-groups/"+highGroup, nil, &body); code != http.StatusForbidden {
		t.Fatalf("delegated delete of high-privilege group code=%d body=%v, want 403", code, body)
	}
	if perms := groupPermissionSet(t, a, highGroup); !perms[PermissionDomainsUpdate] {
		t.Fatalf("high-privilege group was deleted or emptied: %v", perms)
	}

	// 已分配成员的组不能被删（数与删现在是一条语句，不会把并发分配级联掉）。
	deskGroup2 := createPermissionGroupAsAdmin(t, admin, "组管理台2", []string{PermissionGroupsDelete})
	createUserWithGroups(t, admin, "group-desk2@blue-mail.local", []string{deskGroup2})
	if code := admin.do("DELETE", "/api/admin/permission-groups/"+deskGroup2, nil, &body); code != http.StatusBadRequest {
		t.Fatalf("delete of assigned group code=%d body=%v, want 400", code, body)
	}

	// 超管删空组照旧可用。
	emptyGroup := createPermissionGroupAsAdmin(t, admin, "空组", []string{PermissionAdminOverview})
	if code := admin.do("DELETE", "/api/admin/permission-groups/"+emptyGroup, nil, &body); code != http.StatusOK {
		t.Fatalf("admin delete of empty group code=%d body=%v", code, body)
	}
}

// 只有 admin.mailboxes.view 的委派账号也要能拉用户列表（邮箱归属下拉），
// 但不该顺带拿到全站账号的权限矩阵 / 限额 / 2FA 状态。
func TestMailboxViewerCannotEnumerateUserPermissions(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")

	viewerGroup := createPermissionGroupAsAdmin(t, admin, "邮箱管理员", []string{PermissionMailboxesView})
	createUserWithGroups(t, admin, "mailbox-viewer@blue-mail.local", []string{viewerGroup})
	viewer := loginAs(t, ts, "mailbox-viewer@blue-mail.local", "Password123!")

	var listing struct {
		Items []AdminUser `json:"items"`
	}
	if code := viewer.do("GET", "/api/admin/users", nil, &listing); code != http.StatusOK {
		t.Fatalf("list users code=%d", code)
	}
	if len(listing.Items) == 0 {
		t.Fatal("expected the seeded admin user in the list")
	}
	for _, item := range listing.Items {
		if len(item.Permissions) != 0 || len(item.PermissionGroupIDs) != 0 || len(item.PermissionGroups) != 0 {
			t.Fatalf("mailboxes.view leaked authorization metadata for %s: %v / %v", item.Email, item.Permissions, item.PermissionGroupIDs)
		}
		if item.TwoFactorEnabled {
			t.Fatalf("mailboxes.view leaked two-factor state for %s", item.Email)
		}
		if item.Limits.SMTPDailyLimit != 0 || item.Limits.MaxMailboxes != 0 {
			t.Fatalf("mailboxes.view leaked limits for %s: %+v", item.Email, item.Limits)
		}
	}

	// 有 admin.users.view 的账号仍然拿到完整明细。
	usersViewerGroup := createPermissionGroupAsAdmin(t, admin, "用户查看", []string{PermissionUsersView})
	createUserWithGroups(t, admin, "users-viewer@blue-mail.local", []string{usersViewerGroup})
	usersViewer := loginAs(t, ts, "users-viewer@blue-mail.local", "Password123!")
	var full struct {
		Items []AdminUser `json:"items"`
	}
	if code := usersViewer.do("GET", "/api/admin/users", nil, &full); code != http.StatusOK {
		t.Fatalf("users.view list code=%d", code)
	}
	found := false
	for _, item := range full.Items {
		if item.Email == "admin@blue-mail.local" {
			found = true
			if len(item.Permissions) == 0 {
				t.Fatal("users.view actor did not receive permissions")
			}
		}
	}
	if !found {
		t.Fatal("admin user missing from users.view listing")
	}
}

// 只有 admin.users.view/update 的委派账号不能重命名权限高于自己的账号。
func TestDelegatedUserManagerCannotRenameHigherPrivilegeUser(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")

	managerGroup := createPermissionGroupAsAdmin(t, admin, "用户维护", []string{PermissionUsersView, PermissionUsersUpdate})
	highGroup := createPermissionGroupAsAdmin(t, admin, "域名高级", []string{PermissionDomainsUpdate})
	createUserWithGroups(t, admin, "user-manager@blue-mail.local", []string{managerGroup})
	targetID := createUserWithGroups(t, admin, "high-target@blue-mail.local", []string{highGroup})
	plainID := createUserWithGroups(t, admin, "plain-target@blue-mail.local", nil)

	manager := loginAs(t, ts, "user-manager@blue-mail.local", "Password123!")
	var body map[string]any
	if code := manager.do("POST", "/api/admin/users/"+targetID, map[string]any{
		"displayName": "hijacked", "role": "user",
	}, &body); code != http.StatusForbidden {
		t.Fatalf("rename of higher-privilege user code=%d body=%v, want 403", code, body)
	}
	// 权限不高于自己的账号照常可改。
	if code := manager.do("POST", "/api/admin/users/"+plainID, map[string]any{
		"displayName": "renamed", "role": "user",
	}, &body); code != http.StatusOK {
		t.Fatalf("rename of equal-privilege user code=%d body=%v, want 200", code, body)
	}
}
