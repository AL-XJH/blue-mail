package app

import (
	"net/http"
	"testing"
)

func TestRegistrationInviteIncompleteWrites(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	const base = "/api/admin/registration-invites"
	var invite RegistrationInvite
	if got := admin.do("POST", base, map[string]int{"maxUses": 2}, &invite); got != http.StatusCreated {
		t.Fatal(got)
	}
	group := createAssignableGroup(t, admin, "Grant", []string{PermissionMailStats})
	_, _, code := loginChallengeFixture(t, a)
	// The database accepts each statement but suppresses some of its rows.
	// All failed edits must leave the same reauthentication code usable.
	exec := func(stmt string) {
		t.Helper()
		if _, err := a.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER skip_insert BEFORE INSERT ON registration_invites WHEN (SELECT COUNT(*) FROM registration_invites)>=2 BEGIN SELECT RAISE(IGNORE); END")
	exec("CREATE TRIGGER skip_edit BEFORE UPDATE ON registration_invites BEGIN SELECT RAISE(IGNORE); END")
	edit := base + "/" + invite.ID
	requests := []struct {
		path   string
		fields map[string]any
	}{
		{base + "/batch", map[string]any{"count": 3, "maxUses": 2}},
		{edit, map[string]any{"expectedMaxUses": 2, "expectedUsedCount": 0, "maxUses": 3}},
		{edit + "/groups", map[string]any{"expectedMaxUses": 2, "expectedUsedCount": 0, "expectedPermissionGroupIds": []string{}, "permissionGroupIds": []string{group.ID}}},
	}
	for _, req := range requests {
		req.fields["currentPassword"] = admin.password
		req.fields["twoFactorCode"] = code
		if got := admin.do("POST", req.path, req.fields, nil); got != 500 {
			t.Errorf("incomplete write status=%d", got)
		}
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM registration_invites").Scan(&n); err != nil || n != 1 {
		t.Errorf("count=%d err=%v", n, err)
	}
	exec("DROP TRIGGER skip_insert; DROP TRIGGER skip_edit")
	if got := admin.do("POST", edit, requests[1].fields, nil); got != 200 {
		t.Errorf("retry status=%d", got)
	}
}

func TestRegistrationInviteWritesRollBackWhenSessionExpires(t *testing.T) {
	a, counts := countedAdminApp(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	call := sessionWriteRequests(t, a, counts, user.ID)
	const base = "/api/admin/registration-invites"
	const body = `{"maxUses":2}`
	if w := call(http.MethodPost, base, body, false); w.Code != http.StatusCreated {
		t.Fatal(w.Code)
	}
	var id string
	if err := a.db.QueryRow("SELECT id FROM registration_invites").Scan(&id); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, base, body, true)
	call(http.MethodDelete, base+"/"+id, "", true)
	var total, original int
	if err := a.db.QueryRow("SELECT COUNT(*), COUNT(CASE WHEN id=? THEN 1 END) FROM registration_invites", id).Scan(&total, &original); err != nil || total != 1 || original != 1 {
		t.Fatalf("total=%d original=%d err=%v", total, original, err)
	}
}
