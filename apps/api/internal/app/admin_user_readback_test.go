package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAdminUserReadbackRollback(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	group := seedAdminTarget(t, a, 1)[0]
	if _, err := a.insertSession(httptest.NewRequest(http.MethodGet, "/", nil), a.db, "target"); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	stamp, expires := messageTimestamp(now), messageTimestamp(now.Add(time.Hour))
	if _, err := a.db.Exec("INSERT INTO login_challenges(id,user_id,token_hash,expires_at,created_at) VALUES('pending','target',?,?,?)", hashToken(randomToken()), expires, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO api_tokens(id,user_id,name,token_hash,expires_at,created_at,updated_at) VALUES('integration','target','fixture',?,?,?,?)", hashToken(randomToken()), expires, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	const base = "/api/admin/users"
	// Only the readback encounters a non-integer quota. Even the earlier
	// membership changes must be rolled back if that query fails.
	for name, op := range map[string]string{"create": "INSERT", "edit": "UPDATE OF display_name"} {
		if _, err := a.db.Exec("CREATE TRIGGER fail_user_" + name + " AFTER " + op + " ON users WHEN NEW.display_name='Edited' BEGIN UPDATE users SET mailbox_quota_bonus='bad' WHERE id=NEW.id; END"); err != nil {
			t.Fatal(err)
		}
	}
	create := map[string]any{"email": "created@example.test", "displayName": "Edited", "password": randomToken() + "Az7!", "permissionGroupIds": []string{group}}
	update := map[string]any{"displayName": "Edited", "disabled": true, "permissionGroupIds": []string{}}
	for _, tc := range []struct {
		path string
		body map[string]any
	}{{base, create}, {base + "/target", update}} {
		if code := admin.do(http.MethodPost, tc.path, tc.body, nil); code != 500 {
			t.Errorf("%s returned %d", tc.path, code)
		}
	}
	checkState := func(wantActive int) {
		t.Helper()
		var active, members, sessions, pending, tokens int
		err := a.db.QueryRow(`SELECT 1-disabled,
 (SELECT COUNT(*) FROM user_permission_groups WHERE user_id='target' AND group_id=?),
 (SELECT COUNT(*) FROM sessions WHERE user_id='target'),
 (SELECT COUNT(*) FROM login_challenges WHERE user_id='target'),
 (SELECT COUNT(*) FROM api_tokens WHERE user_id='target' AND disabled=0)
 FROM users WHERE id='target'`, group).Scan(&active, &members, &sessions, &pending, &tokens)
		if err != nil || active != wantActive || members != wantActive || sessions != wantActive || pending != wantActive || tokens != wantActive {
			t.Fatalf("want %d for each, got active=%d members=%d sessions=%d pending=%d tokens=%d err=%v", wantActive, active, members, sessions, pending, tokens, err)
		}
	}
	var users int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM users WHERE display_name='Edited' OR email='created@example.test'").Scan(&users); err != nil || users != 0 {
		t.Fatalf("changed users=%d err=%v", users, err)
	}
	checkState(1)
	if _, err := a.db.Exec("DROP TRIGGER fail_user_edit"); err != nil {
		t.Fatal(err)
	}
	// A storage layer that silently skips revocation must also roll back
	// the account update, even without a SQL error.
	for _, table := range []string{"sessions", "login_challenges"} {
		if _, err := a.db.Exec("CREATE TRIGGER skip_revoke BEFORE DELETE ON " + table + " WHEN OLD.user_id='target' BEGIN SELECT RAISE(IGNORE); END"); err != nil {
			t.Fatal(err)
		}
		if code := admin.do(http.MethodPost, base+"/target", update, nil); code != 500 {
			t.Fatalf("skipped %s deletion returned %d", table, code)
		}
		checkState(1)
		if _, err := a.db.Exec("DROP TRIGGER skip_revoke"); err != nil {
			t.Fatal(err)
		}
	}
	var saved AdminUser
	if code := admin.do(http.MethodPost, base+"/target", update, &saved); code != http.StatusOK || !saved.Disabled || saved.DisplayName != "Edited" || len(saved.PermissionGroupIDs) != 1 || saved.PermissionGroupIDs[0] != PermissionGroupRegular {
		t.Fatalf("inconsistent disable response, status=%d", code)
	}
	checkState(0)
}

func TestAdminUserLookupDistinguishesReadFailure(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	seedAdminTarget(t, a, 1)
	if _, err := a.db.Exec("UPDATE users SET mailbox_quota_bonus='bad' WHERE id='target'"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{"target": 500, "missing": 404} {
		if code := admin.do(http.MethodPost, "/api/admin/users/"+id, map[string]string{"displayName": "Edited"}, nil); code != want {
			t.Errorf("id=%s status=%d want=%d", id, code, want)
		}
	}
}

func TestAdminUserRejectsIncompleteGroupReplacement(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	groups := seedAdminTarget(t, a, 2)
	if _, err := a.db.Exec(`CREATE TRIGGER keep_group BEFORE DELETE ON user_permission_groups WHEN OLD.user_id='target' AND OLD.group_id='group001' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	const path = "/api/admin/users/target"
	update := map[string]any{"displayName": "Edited", "permissionGroupIds": []string{}}
	if code := admin.do("POST", path, update, nil); code != 500 {
		t.Errorf("skipped membership deletion status=%d", code)
	}
	got, err := a.userByID(t.Context(), "target")
	if err != nil || got.DisplayName != "Target" || len(got.PermissionGroupIDs) != len(groups) {
		t.Fatalf("group replacement partially persisted, err=%v", err)
	}
	if _, err := a.db.Exec("DROP TRIGGER keep_group"); err != nil {
		t.Fatal(err)
	}
	var saved AdminUser
	if code := admin.do("POST", path, update, &saved); code != 200 || len(saved.PermissionGroupIDs) != 1 || saved.PermissionGroupIDs[0] != PermissionGroupRegular {
		t.Fatalf("retry status=%d or unexpected fallback", code)
	}
}
