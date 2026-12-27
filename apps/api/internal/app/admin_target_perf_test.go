package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func seedAdminTarget(tb testing.TB, a *App, n int) []string {
	tb.Helper()
	tx, err := a.db.Begin()
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
		VALUES('target','target@example.test','Target','user','unused','','')`); err != nil {
		tb.Fatal(err)
	}
	ids := make([]string, n)
	for i := range ids {
		id := fmt.Sprintf("group%03d", i)
		ids[i] = id
		perms := []string{PermissionMailAccess, PermissionMailRead}
		if i == n-1 {
			perms = append(perms, PermissionUsersView)
		}
		if _, err := tx.Exec(`INSERT INTO permission_groups(id,name,description,permissions_json,limits_json,created_at,updated_at)
			VALUES(?,?,'',?,?,'','')`, id, id, encodePermissions(perms), encodePermissionLimits(defaultPermissionLimits())); err != nil {
			tb.Fatal(err)
		}
		if _, err := tx.Exec("INSERT INTO user_permission_groups(user_id,group_id,created_at) VALUES('target',?,'')", id); err != nil {
			tb.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	return ids
}

func TestAdminTargetGuardReadsEffectivePermissionsOnce(t *testing.T) {
	a, counts := countedAdminApp(t)
	admin := benchUser(t, a)
	seedAdminTarget(t, a, 20)
	delegate := &User{ID: "actor", Role: "user", Permissions: []string{PermissionUsersView}}
	check := func(actor *User, userID string, status int) {
		t.Helper()
		w := httptest.NewRecorder()
		*counts = adminSQLCounts{}
		ok := a.adminTargetGuard(w, benchHandlerReq(t, actor, "/"), userID)
		if ok != (status == http.StatusOK) || w.Code != status || counts.reads != 1 {
			t.Fatalf("target %s: allowed=%v status=%d, want %d, SQL %+v", userID, ok, w.Code, status, *counts)
		}
	}
	check(delegate, "target", 200)
	check(delegate, admin.ID, 403)
	check(delegate, "unknown", 404)
	check(admin, "unknown", 404)
	check(admin, "target", 200)
	delegate.Permissions = nil
	check(delegate, "target", 403)
	if _, err := a.db.Exec("DELETE FROM user_permission_groups WHERE user_id='target'"); err != nil {
		t.Fatal(err)
	}
	check(delegate, "target", 200)
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", encodePermissions([]string{PermissionUsersView}), PermissionGroupRegular); err != nil {
		t.Fatal(err)
	}
	check(delegate, "target", 403)
	if _, err := a.db.Exec("INSERT INTO user_permission_groups(user_id,group_id,created_at) VALUES('target','group000','')"); err != nil {
		t.Fatal(err)
	}
	check(delegate, "target", 200)
	if _, err := a.db.Exec("INSERT INTO user_permission_groups(user_id,group_id,created_at) VALUES('target',?,'')", PermissionGroupSuperAdmin); err != nil {
		t.Fatal(err)
	}
	check(delegate, "target", 403)
}

func BenchmarkAdminTargetGuard(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedAdminTarget(b, a, 20)
	req := benchHandlerReq(b, &User{ID: "actor", Role: "user", Permissions: []string{PermissionUsersView}}, "/")
	w := httptest.NewRecorder()
	*counts = adminSQLCounts{}
	for b.Loop() {
		if !a.adminTargetGuard(w, req, "target") {
			b.Fatal(w.Body.String())
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "queries/op")
}
