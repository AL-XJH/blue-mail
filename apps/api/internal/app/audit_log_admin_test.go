package app

import (
	"slices"
	"testing"
)

func auditRequest(t *testing.T, c *testClient, method, path string, payload any, want int) {
	t.Helper()
	if code := c.do(method, path, payload, nil); code != want {
		t.Fatalf("%s %s status=%d want %d", method, path, code, want)
	}
}

func auditActions(t *testing.T, c *testClient, query string, want ...string) []adminAuditEntry {
	t.Helper()
	page := readAuditPage(t, c, query)
	var got []string
	for _, item := range page.Items {
		got = append(got, item.Action)
	}
	if !slices.Equal(got, want) || page.NextCursor != "" {
		t.Fatalf("query %q actions=%v want=%v next=%q", query, got, want, page.NextCursor)
	}
	return page.Items
}

func TestAdminAuditUserAndGroupLifecycle(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	id := mustAdminUserID(t, a)
	group := createPermissionGroupAsAdmin(t, admin, "private group", []string{PermissionUsersView})
	groupPath := "/api/admin/permission-groups/" + group
	auditRequest(t, admin, "POST", groupPath, map[string]any{
		"name": "private group", "description": "internal-only", "permissions": []string{PermissionUsersView, PermissionAliasesView},
	}, 200)
	user := createUserWithGroups(t, admin, "private-user@example.test", nil)
	path := "/api/admin/users/" + user
	auditRequest(t, admin, "POST", path, map[string]any{"displayName": "hidden name", "permissionGroupIds": []string{group}}, 200)
	auditRequest(t, admin, "DELETE", groupPath, nil, 400)
	auditRequest(t, admin, "POST", path, map[string]any{"role": "admin", "currentPassword": "WrongPassword!"}, 401)
	auditRequest(t, admin, "POST", path, map[string]any{"role": "admin", "currentPassword": admin.password}, 200)
	auditRequest(t, admin, "POST", path, map[string]any{"disabled": true}, 200)
	auditRequest(t, admin, "POST", path+"/password", map[string]string{"password": "NewPassword123!"}, 200)
	auditRequest(t, admin, "POST", path+"/two-factor/reset", nil, 200)
	auditRequest(t, admin, "DELETE", path, map[string]string{"currentPassword": admin.password}, 200)
	auditRequest(t, admin, "DELETE", groupPath, nil, 200)
	users := auditActions(t, admin, "actorId="+id+"&targetId="+user,
		"user.delete", "user.two_factor.reset", "user.password.reset", "user.update", "user.update", "user.update", "user.create")
	if !slices.Equal(users[3].Fields, []string{"disabled"}) || !slices.Equal(users[4].Fields, []string{"permissionGroupIds", "role"}) || !slices.Equal(users[5].Fields, []string{"displayName", "permissionGroupIds"}) {
		t.Fatalf("user update metadata: %+v", users)
	}
	groups := auditActions(t, admin, "targetId="+group, "permission_group.delete", "permission_group.update", "permission_group.create")
	if !slices.Equal(groups[1].Fields, []string{"description", "permissions"}) {
		t.Fatalf("group metadata: %+v", groups)
	}
	assertAuditOmits(t, a, admin.password, "Password123!", "WrongPassword!", "private group", "internal-only", "private-user@example.test", "hidden name")
}

func TestAdminAuditRollbackAndDelegation(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	group := createPermissionGroupAsAdmin(t, admin, "team", []string{PermissionUsersUpdate, PermissionUsersView})
	email := "delegate@example.test"
	operator := createUserWithGroups(t, admin, email, []string{group})
	target := createUserWithGroups(t, admin, "target@example.test", []string{group})
	delegate := loginAs(t, admin.server, email, "Password123!")
	path := "/api/admin/users/" + target
	// Failing assignment happens after UPDATE users in the same transaction.
	auditRequest(t, admin, "POST", path, map[string]any{"displayName": "rolled back", "permissionGroupIds": []string{"missing-group"}}, 400)
	auditRequest(t, delegate, "POST", path, map[string]string{"displayName": "delegate edit"}, 200)
	events := auditActions(t, admin, "targetId="+target, "user.update", "user.create")
	if events[0].ActorID != operator || events[0].ActorRole != "user" || events[0].Source != "session" {
		t.Fatalf("delegated actor: %+v", events[0])
	}
	assertAuditOmits(t, a, "rolled back", "delegate edit", email)
}
