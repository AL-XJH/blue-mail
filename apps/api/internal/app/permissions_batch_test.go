package app

import (
	"errors"
	"slices"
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
