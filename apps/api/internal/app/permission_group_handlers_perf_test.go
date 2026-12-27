package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestPermissionGroupListCounts(t *testing.T) {
	a, counts := countedAdminApp(t)
	admin := benchUser(t, a)
	groups := seedAdminTarget(t, a, 3)
	if _, err := a.db.Exec(`UPDATE users SET disabled=1 WHERE id=?`, admin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES
		('unassigned','unassigned@example.test','','user','unused','',''),
		('system-only','system-only@example.test','','user','unused','','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO user_permission_groups(user_id,group_id,created_at) VALUES
		('system-only',?,''), ('system-only',?,''), ('target',?,''), (?,?,'')`,
		PermissionGroupSuperAdmin, PermissionGroupRegular, PermissionGroupRegular, admin.ID, groups[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`DELETE FROM user_permission_groups WHERE group_id=?`, groups[2]); err != nil {
		t.Fatal(err)
	}

	*counts = adminSQLCounts{}
	w := httptest.NewRecorder()
	a.handleListPermissionGroups(w, benchHandlerReq(t, admin, "/api/admin/permission-groups"))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if counts.reads != 1 || counts.writes != 0 {
		t.Fatalf("SQL calls = %+v, want one read", *counts)
	}
	var payload struct {
		Items []PermissionGroup
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	var order []string
	var gotCounts []int
	for _, group := range payload.Items {
		order = append(order, group.ID)
		gotCounts = append(gotCounts, group.UserCount)
	}
	wantOrder := append([]string{PermissionGroupSuperAdmin, PermissionGroupRegular}, groups...)
	if !slices.Equal(order, wantOrder) || !slices.Equal(gotCounts, []int{1, 2, 2, 1, 0}) {
		t.Fatalf("groups %v with counts %v, want %v with counts [1 2 2 1 0]", order, gotCounts, wantOrder)
	}
}

func BenchmarkPermissionGroupList(b *testing.B) {
	a, counts := countedAdminApp(b)
	req := benchHandlerReq(b, benchUser(b, a), "/api/admin/permission-groups")
	seedAdminTarget(b, a, 10)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<10000)
 INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
 SELECT 'user'||i,'user'||i||'@example.test','','user','unused','','' FROM seq;
 INSERT INTO user_permission_groups(user_id,group_id,created_at) SELECT id,'group000','' FROM users WHERE id LIKE 'user%' AND rowid%10=0`); err != nil {
		b.Fatal(err)
	}
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleListPermissionGroups(w, req)
		if w.Code != http.StatusOK {
			b.Fatal(w.Body.String())
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "queries/op")
}
