package app

import (
	"errors"
	"slices"
	"strconv"
	"testing"
)

func TestPermissionGroupAssignmentBatches(t *testing.T) {
	a, counts := countedAdminApp(t)
	ids := seedAdminTarget(t, a, 301)
	ctx := t.Context()
	admin := benchUser(t, a)
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	limits := defaultPermissionLimits()
	limits.MaxMailboxes = 0
	if _, err := tx.Exec("UPDATE permission_groups SET limits_json=? WHERE id=?", encodePermissionLimits(limits), ids[300]); err != nil {
		t.Fatal(err)
	}
	*counts = adminSQLCounts{}
	if err := a.validateAssignableGroupIDsTx(ctx, tx, ids); err != nil || counts.reads > 2 {
		t.Fatalf("invite validation used %+v: %v", *counts, err)
	}
	*counts = adminSQLCounts{}
	if err := a.setUserPermissionGroups(ctx, tx, "target", append(ids, " group000 ", ""), admin); err != nil {
		t.Fatal(err)
	}
	if counts.reads > 2 || counts.writes > 3 {
		t.Errorf("301 groups used %+v", *counts)
	}
	combined, err := a.effectivePermissionsForUserGroups(ctx, tx, ids)
	if err != nil || !slices.Equal(combined, []string{PermissionMailAccess, PermissionMailRead, PermissionUsersView}) {
		t.Fatalf("merged grant %v: %v", combined, err)
	}
	got, err := a.permissionLimitsForGroupsTx(ctx, tx, ids)
	if err != nil || got != limits {
		t.Fatalf("merged limits %+v: %v", got, err)
	}
	*counts = adminSQLCounts{}
	for _, invalid := range []string{"unknown", PermissionGroupRegular, PermissionGroupSuperAdmin} {
		input := append(slices.Clone(ids[:1]), invalid)
		if err := a.validateAssignableGroupIDsTx(ctx, tx, input); !errors.Is(err, errPermissionGroupNotAssignable) {
			t.Fatalf("invite accepted %s or returned wrong error: %v", invalid, err)
		}
		if err := a.setUserPermissionGroups(ctx, tx, "target", input, admin); err == nil {
			t.Fatalf("assigned %s", invalid)
		}
	}
	if err := a.setUserPermissionGroups(ctx, tx, "target", ids, &User{Permissions: combined, Limits: defaultPermissionLimits()}); err == nil {
		t.Fatal("delegated unlimited quota")
	}
	if err := a.setUserPermissionGroups(ctx, tx, "target", ids, &User{Permissions: combined[:2]}); err == nil {
		t.Fatal("delegated missing permission")
	}
	if counts.writes != 0 {
		t.Fatalf("rejected changes issued %d writes", counts.writes)
	}
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM user_permission_groups WHERE user_id='target'").Scan(&n); err != nil || n != len(ids) {
		t.Fatalf("membership count %d: %v", n, err)
	}
}

func BenchmarkPermissionGroupAssignment(b *testing.B) {
	a, counts := countedAdminApp(b)
	ids := seedAdminTarget(b, a, 50)
	admin := benchUser(b, a)
	ctx := b.Context()
	*counts = adminSQLCounts{}
	for b.Loop() {
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			b.Fatal(err)
		}
		if err := a.setUserPermissionGroups(ctx, tx, "target", ids, admin); err != nil {
			b.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "queries/op")
	b.ReportMetric(float64(counts.writes)/float64(b.N), "execs/op")
}

func TestBatchGrantsIsolateSingleGroupsAndSkipAdminReads(t *testing.T) {
	a, counts := countedAdminApp(t)
	admin := benchUser(t, a)
	group := seedAdminTarget(t, a, 1)[0]
	if _, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES
 ('peer','peer@example.test','','user','unused','',''),('plain','plain@example.test','','user','unused','','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO user_permission_groups(user_id,group_id,created_at) VALUES('peer',?,'')", group); err != nil {
		t.Fatal(err)
	}
	check := func(items []AdminUser, reads int) {
		t.Helper()
		*counts = adminSQLCounts{}
		if err := a.attachUsersAuthorizationBatch(t.Context(), a.db, items); err != nil || counts.reads != reads {
			t.Fatalf("reads=%d want=%d err=%v", counts.reads, reads, err)
		}
		for _, got := range items {
			want, err := a.authorizationForUser(t.Context(), got.ID, got.Role)
			if err != nil || !slices.Equal(got.Permissions, want.Permissions) || !slices.Equal(got.PermissionGroupIDs, want.GroupIDs) || !slices.Equal(got.PermissionGroups, want.Groups) || got.Limits != want.Limits || got.Protected != a.isDefaultAdminUser(&got.User) {
				t.Fatalf("inconsistent grants for %s: %v", got.ID, err)
			}
		}
	}
	items := []AdminUser{{User: *admin}, {User: User{ID: "target", Role: "user"}}, {User: User{ID: "peer", Role: "user"}}, {User: User{ID: "plain", Role: "user"}}}
	check(items[:1], 0)
	check(items, 1)
	items[1].Permissions[0] = "changed"
	items[1].PermissionGroupIDs[0] = "changed"
	items[1].PermissionGroups[0].Name = "changed"
	if items[2].Permissions[0] == "changed" || items[2].PermissionGroupIDs[0] == "changed" || items[2].PermissionGroups[0].Name == "changed" {
		t.Fatal("users share mutable grant slices")
	}
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json='[]',limits_json=? WHERE id=?", encodePermissionLimits(PermissionLimits{}), group); err != nil {
		t.Fatal(err)
	}
	check(items, 1)
	if len(items[1].Permissions) != 0 || items[1].Limits.MaxMailboxes != 0 {
		t.Fatal("stale permissions or quota")
	}
}

func BenchmarkBatchRegularGrants(b *testing.B) {
	a, counts := countedAdminApp(b)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<500)
 INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
 SELECT 'u'||i,'u'||i||'@example.test','','user','unused','','' FROM seq`); err != nil {
		b.Fatal(err)
	}
	items := make([]AdminUser, 500)
	for i := range items {
		items[i].ID = "u" + strconv.Itoa(i+1)
		items[i].Email = items[i].ID + "@example.test"
		items[i].Role = "user"
	}
	*counts = adminSQLCounts{}
	for b.Loop() {
		if err := a.attachUsersAuthorizationBatch(b.Context(), a.db, items); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestPermissionGroupReplacementRollsBackIncompleteBatch(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	ids := seedAdminTarget(t, a, permissionGroupBatchSize+1)
	if _, err := a.db.Exec("DELETE FROM user_permission_groups WHERE user_id='target' AND group_id<>?", ids[0]); err != nil {
		t.Fatal(err)
	}
	const path = "/api/admin/users/target"
	update := func(groups []string) int {
		return admin.do("POST", path, map[string]any{"displayName": "Changed", "permissionGroupIds": groups}, nil)
	}
	if code := update([]string{"missing"}); code != 400 {
		t.Fatal(code)
	}
	checkOriginal := func(t *testing.T) {
		t.Helper()
		var name, group string
		var count int
		if err := a.db.QueryRow("SELECT u.display_name, COUNT(g.group_id), COALESCE(MIN(g.group_id),'') FROM users u LEFT JOIN user_permission_groups g ON g.user_id=u.id WHERE u.id='target' GROUP BY u.display_name").Scan(&name, &count, &group); err != nil || name != "Target" || count != 1 || group != ids[0] {
			t.Errorf("name=%s groups=%d first=%s err=%v", name, count, group, err)
		}
	}
	for _, failure := range []string{"ABORT,'synthetic'", "IGNORE"} {
		t.Run(failure, func(t *testing.T) {
			if _, err := a.db.Exec("CREATE TRIGGER skip_last BEFORE INSERT ON user_permission_groups WHEN NEW.group_id='" + ids[len(ids)-1] + "' BEGIN SELECT RAISE(" + failure + "); END"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := a.db.Exec("DROP TRIGGER skip_last"); err != nil {
					t.Error(err)
				}
			})
			if err := a.writeUserPermissionGroups(t.Context(), nil, "target", ids); err == nil {
				t.Error("partial standalone write succeeded")
			}
			checkOriginal(t)
			if code := update(ids); code != 500 {
				t.Errorf("status=%d want 500", code)
			}
			checkOriginal(t)
		})
	}
	if code := update(ids); code != 200 {
		t.Fatalf("retry returned %d", code)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM user_permission_groups WHERE user_id='target'").Scan(&n); err != nil || n != len(ids) {
		t.Fatalf("retry count=%d err=%v", n, err)
	}
}
