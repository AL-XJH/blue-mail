package app

import (
	"net/http"
	"testing"
)

func TestPermissionGroupReadbackRollback(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	group := seedAdminTarget(t, a, 1)[0]
	const base = "/api/admin/permission-groups"
	// The write succeeds, but the system flag cannot be scanned into the response.
	for _, op := range []string{"INSERT", "UPDATE"} {
		if _, err := a.db.Exec("CREATE TRIGGER fail_group_" + op + " AFTER " + op + " ON permission_groups WHEN NEW.name LIKE 'Edited%' AND NEW.system=0 BEGIN UPDATE permission_groups SET system='bad' WHERE id=NEW.id; END"); err != nil {
			t.Fatal(err)
		}
	}
	for name, path := range map[string]string{"Edited new": base, "Edited existing": base + "/" + group} {
		if code := admin.do(http.MethodPost, path, map[string]any{"name": name, "permissions": []string{}}, nil); code != 500 {
			t.Errorf("%s returned %d", path, code)
		}
	}
	var changed int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM permission_groups WHERE name LIKE 'Edited%'").Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("changed groups=%d err=%v", changed, err)
	}
}

func TestPermissionGroupUpdateReturnsEffectiveMemberCount(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	seedAdminTarget(t, a, 2)
	const base = "/api/admin/permission-groups"
	// Two implicit members, including one with a legacy system membership.
	// The explicitly assigned user and the administrator are excluded.
	if _, err := a.db.Exec("INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES ('plain','plain@example.test','','user','unused','',''),('legacy','legacy@example.test','','user','unused','','')"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO user_permission_groups(user_id,group_id,created_at) VALUES('legacy',?,'')", PermissionGroupRegular); err != nil {
		t.Fatal(err)
	}
	var updated PermissionGroup
	if code := admin.do(http.MethodPost, base+"/"+PermissionGroupRegular, map[string]any{"name": "Regular renamed", "permissions": []string{PermissionMailAccess}}, &updated); code != 200 {
		t.Fatal(code)
	}
	var page struct{ Items []PermissionGroup }
	if code := admin.do(http.MethodGet, base, nil, &page); code != 200 {
		t.Fatal(code)
	}
	for _, item := range page.Items {
		if item.ID == PermissionGroupRegular {
			if updated.ID != item.ID || updated.Name != item.Name || updated.UserCount != item.UserCount || item.UserCount != 2 {
				t.Errorf("update count=%d list count=%d", updated.UserCount, item.UserCount)
			}
			return
		}
	}
	t.Fatal("regular group missing")
}
