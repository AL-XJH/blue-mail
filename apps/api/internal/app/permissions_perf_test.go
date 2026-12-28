package app

import "testing"

func BenchmarkAdminPermissionChecks(b *testing.B) {
	admin := &User{Role: "admin"}
	regular := &User{Role: "user", Permissions: regularUserDefaultPermissions()}
	delegate := &User{Role: "user", Permissions: append(regularUserDefaultPermissions(), PermissionTemplatesReset)}
	scopes := []string{"domains:read", "domains:write", "mailboxes:read", "aliases:read", "dns:read"}
	b.Run("role", func(b *testing.B) {
		for b.Loop() {
			if !userHasAdminAccess(admin) {
				b.Fatal("admin denied")
			}
		}
	})
	b.Run("regular", func(b *testing.B) {
		for b.Loop() {
			if userHasAdminAccess(regular) {
				b.Fatal("unexpected grant")
			}
		}
	})
	b.Run("delegateScopes", func(b *testing.B) {
		for b.Loop() {
			if err := authorizeAPITokenScopes(delegate, scopes); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestAdminPermissionChecks(t *testing.T) {
	if userHasAdminAccess(nil) || !userHasAdminAccess(&User{Role: "admin"}) {
		t.Fatal("incorrect role bypass")
	}
	user := &User{Role: "user", Permissions: []string{PermissionMailRead, "admin.nonexistent", "admin.*"}}
	if userHasAdminAccess(user) || authorizeAPITokenScopes(user, []string{"*"}) == nil {
		t.Fatal("unknown permission granted admin access")
	}
	user.Permissions = append(user.Permissions, PermissionAliasesView)
	if !userHasAdminAccess(user) || authorizeAPITokenScopes(user, []string{"aliases:read", "domains:read"}) != nil {
		t.Fatal("catalog permission did not grant delegated access")
	}
	if authorizeAPITokenScopes(user, []string{"aliases:read", "users:reset-password"}) == nil {
		t.Fatal("delegation must not imply password reset")
	}
	if n := testing.AllocsPerRun(100, func() {
		if !userHasAdminAccess(user) {
			t.Fatal("delegate denied")
		}
	}); n != 0 {
		t.Fatalf("admin check allocated %.1f times", n)
	}
	user.Permissions = nil
	if userHasAdminAccess(user) {
		t.Fatal("stale admin permission")
	}
}
