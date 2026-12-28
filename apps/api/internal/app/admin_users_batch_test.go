package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestAttachUsersAuthorizationBatchMatchesPerUser(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	ctx := context.Background()
	_, _ = defaultAdminUserAndMailbox(t, a)

	// 第二个用户不在 users 表里时计数为 0；换成真实库里已有用户验证完整一致性
	rows, err := a.db.QueryContext(ctx, `SELECT id,email,role FROM users`)
	if err != nil {
		t.Fatal(err)
	}
	type idEmailRole struct{ id, email, role string }
	var all []idEmailRole
	for rows.Next() {
		var r idEmailRole
		if err := rows.Scan(&r.id, &r.email, &r.role); err != nil {
			t.Fatal(err)
		}
		all = append(all, r)
	}
	rows.Close()
	batchItems := make([]AdminUser, len(all))
	for i, r := range all {
		batchItems[i] = AdminUser{User: User{ID: r.id, Email: r.email, Role: r.role}}
	}
	if err := a.attachUsersAuthorizationBatch(ctx, a.db, batchItems); err != nil {
		t.Fatal(err)
	}
	for i, r := range all {
		want, err := a.authorizationForUser(ctx, r.id, r.role)
		if err != nil {
			t.Fatal(err)
		}
		got := batchItems[i]
		if len(got.Permissions) != len(want.Permissions) || len(got.PermissionGroupIDs) != len(want.GroupIDs) {
			t.Fatalf("user %s mismatch: got perms=%v groups=%v, want perms=%v groups=%v", r.id, got.Permissions, got.PermissionGroupIDs, want.Permissions, want.GroupIDs)
		}
		if got.Limits != want.Limits {
			t.Fatalf("user %s limits mismatch: got %+v want %+v", r.id, got.Limits, want.Limits)
		}
	}
}

func TestAdminListUsersEffectiveGrantsAndCounters(t *testing.T) {
	a, counts := countedAdminApp(t)
	admin := benchUser(t, a)
	seedAdminTarget(t, a, 3)
	if _, err := a.db.Exec(`UPDATE users SET mailboxes_created_total=17,mailbox_quota_bonus=3,two_factor_enabled=1;
 INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('plain','plain@example.test','Plain','user','unused','','')`); err != nil {
		t.Fatal(err)
	}
	read := func(actor *User, queries int) []AdminUser {
		t.Helper()
		w := httptest.NewRecorder()
		*counts = adminSQLCounts{}
		a.handleListUsers(w, benchHandlerReq(t, actor, "/api/admin/users"))
		var out struct{ Items []AdminUser }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Items) != 3 || counts.reads != queries {
			t.Fatalf("status=%d rows=%d SQL=%+v", w.Code, len(out.Items), *counts)
		}
		return out.Items
	}
	for _, got := range read(admin, 2) {
		want := User{ID: got.ID, Role: got.Role, Email: got.Email}
		if err := a.attachUserAuthorization(t.Context(), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Permissions, want.Permissions) || !reflect.DeepEqual(got.PermissionGroupIDs, want.PermissionGroupIDs) || !reflect.DeepEqual(got.PermissionGroups, want.PermissionGroups) || got.Limits != want.Limits || got.Protected != want.Protected || got.MailboxesCreatedTotal != want.MailboxesCreatedTotal || got.MailboxCount != want.MailboxCount || got.MailboxQuotaBonus != want.MailboxQuotaBonus || len(got.Mailboxes) != want.MailboxCount {
			t.Fatalf("inconsistent user list item %+v, want %+v", got, want)
		}
	}
	for _, got := range read(&User{Role: "user", Permissions: []string{PermissionMailboxesView}}, 1) {
		if got.MailboxesCreatedTotal != 0 || got.MailboxQuotaBonus != 0 || got.TwoFactorEnabled || len(got.Permissions) > 0 || len(got.PermissionGroups) > 0 {
			t.Fatalf("exposed privileged fields for %s", got.ID)
		}
	}
}

func BenchmarkAdminListUsers(b *testing.B) {
	a, counts := countedAdminApp(b)
	req := benchHandlerReq(b, benchUser(b, a), "/api/admin/users")
	seedAdminTarget(b, a, 3)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<1000)
 INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
 SELECT 'user'||i,'user'||i||'@example.test','','user','unused','','' FROM seq;
 INSERT INTO user_permission_groups(user_id,group_id,created_at) SELECT id,'group000','' FROM users WHERE id LIKE 'user%'`); err != nil {
		b.Fatal(err)
	}
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleListUsers(w, req)
		if w.Code != 200 {
			b.Fatal(w.Body.String())
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "queries/op")
}

func TestAdminListUsersFilteredPage(t *testing.T) {
	a, admin, mailbox := newAdminPaginationTest(t)
	groups := seedAdminTarget(t, a, 2)
	if _, err := a.db.Exec(`UPDATE users SET disabled=1,two_factor_enabled=1 WHERE id='target';
    INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES
    ('plain','plain@example.test','A!%_','user','unused','',''),
    ('other','other@example.test','A!12','user','unused','','');
    UPDATE mailboxes SET address='special@blue-mail.local' WHERE id=?`, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	const path = "/api/admin/users?"
	read := func(query string, want int, more bool) []AdminUser {
		t.Helper()
		var out struct {
			Items   []AdminUser
			HasMore bool
		}
		if code := admin.do("GET", path+query, nil, &out); code != 200 || len(out.Items) != want || out.HasMore != more || out.Items == nil {
			t.Fatalf("%s status=%d count=%d more=%t", query, code, len(out.Items), out.HasMore)
		}
		return out.Items
	}
	read("", 4, false)
	if item := read("role=user&limit=1", 1, true)[0]; item.ID != "target" || !reflect.DeepEqual(item.PermissionGroupIDs, groups) {
		t.Fatalf("page grants %v", item.PermissionGroupIDs)
	}
	if read("role=user&limit=1&offset=1", 1, true)[0].ID != "plain" || read("role=user&limit=1&offset=2", 1, false)[0].ID != "other" {
		t.Fatal("unstable pagination")
	}
	read("limit=2&offset=4", 0, false)
	read("groupId="+PermissionGroupRegular+"&hasMailbox=false&status=active", 2, false)
	read("role=user&groupId="+PermissionGroupSuperAdmin, 0, false)
	read("groupId="+groups[0]+"&twoFactor=true&status=disabled", 1, false)
	if read("q=A%21%25_", 1, false)[0].ID != "plain" {
		t.Fatal("wildcards matched")
	}
	if item := read("q=SPECIAL&limit=1&hasMailbox=true&groupId="+PermissionGroupSuperAdmin, 1, false)[0]; item.MailboxCount != 1 || len(item.Mailboxes) != 1 || item.Mailboxes[0] != "special@blue-mail.local" {
		t.Fatal("address lookup")
	}
	for _, q := range []string{"role=bad", "hasMailbox=no", "twoFactor=bad", "status=no", "offset=1", "limit=0", "limit=501", "limit=1&offset=-1", "limit=2&limit=3", "groupId=a&groupId=b", "includeSummary=1", "includeSummary=true&includeSummary=false"} {
		if got := admin.do("GET", path+q, nil, nil); got != 400 {
			t.Fatalf("%s got %d", q, got)
		}
	}
	group := createPermissionGroupAsAdmin(t, admin, "仅分配邮箱", []string{PermissionMailboxesView})
	createUserWithGroups(t, admin, "owner-selector@blue-mail.local", []string{group})
	viewer := loginAs(t, admin.server, "owner-selector@blue-mail.local", "Password123!")
	for _, q := range []string{"twoFactor=true", "groupId=" + groups[0], "includeSummary=true"} {
		if got := viewer.do("GET", path+q, nil, nil); got != 403 {
			t.Fatalf("viewer %s got %d", q, got)
		}
	}
	var out struct{ Items []AdminUser }
	if got := viewer.do("GET", path+"q=target&limit=1", nil, &out); got != 200 || len(out.Items) != 1 || out.Items[0].TwoFactorEnabled || len(out.Items[0].PermissionGroups) > 0 {
		t.Fatal("owner selector leaked details", got)
	}
}

func TestAdminUsersLegacyOrphanGroupFallsBack(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	groups := seedAdminTarget(t, a, 1)
	// Simulate an imported membership whose group definition disappeared.
	// Use one connection to restore foreign key enforcement before any request.
	conn, err := a.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(t.Context(), "PRAGMA foreign_keys=OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), "DELETE FROM permission_groups WHERE id=?", groups[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), "PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := conn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM user_permission_groups WHERE user_id='target'").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	for group, n := range map[string]int{PermissionGroupRegular: 1, groups[0]: 0} {
		var out struct{ Items []AdminUser }
		if code := admin.do("GET", "/api/admin/users?groupId="+group, nil, &out); code != 200 || len(out.Items) != n {
			t.Fatalf("group %s status=%d count=%d", group, code, len(out.Items))
		}
		if n == 1 && (out.Items[0].ID != "target" || !reflect.DeepEqual(out.Items[0].PermissionGroupIDs, []string{PermissionGroupRegular})) {
			t.Fatal("wrong default group", out.Items[0].PermissionGroupIDs)
		}
	}
	var out struct{ Items []PermissionGroup }
	if code := admin.do("GET", "/api/admin/permission-groups", nil, &out); code != 200 {
		t.Fatal(code)
	}
	for _, item := range out.Items {
		if item.ID == PermissionGroupRegular {
			if item.UserCount != 1 {
				t.Fatalf("default group count=%d", item.UserCount)
			}
			return
		}
	}
	t.Fatal("missing default group")
}

func TestAdminListUsersFilteredSummary(t *testing.T) {
	a, counts := countedAdminApp(t)
	actor := benchUser(t, a)
	groups := seedAdminTarget(t, a, 2)
	if _, err := a.db.Exec("INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at,disabled,two_factor_enabled) VALUES ('off','off@example.test','Off','admin','unused','','',1,0),('protected','protected@example.test','Protected','user','unused','','',0,1)"); err != nil {
		t.Fatal(err)
	}
	all := adminUserSummary{Total: 4, Active: 3, Disabled: 1, ActiveWithoutTwoFactor: 2, ActiveAdminsWithoutTwoFactor: 1, WithoutMailbox: 3}
	for _, tc := range []struct {
		query    string
		summary  adminUserSummary
		n, reads int
		more     bool
	}{
		{"limit=1", all, 1, 2, true},
		{"limit=1&offset=4", all, 0, 2, false},
		{"groupId=" + groups[1], adminUserSummary{Total: 1, Active: 1, ActiveWithoutTwoFactor: 1, WithoutMailbox: 1}, 1, 3, false},
		{"status=disabled&role=admin", adminUserSummary{Total: 1, Disabled: 1, WithoutMailbox: 1}, 1, 2, false},
		{"hasMailbox=false&twoFactor=true", adminUserSummary{Total: 1, Active: 1, WithoutMailbox: 1}, 1, 3, false},
		{"q=admin%40blue-mail.local", adminUserSummary{Total: 1, Active: 1, ActiveWithoutTwoFactor: 1, ActiveAdminsWithoutTwoFactor: 1}, 1, 2, false},
		{"q=no-match", adminUserSummary{}, 0, 2, false},
	} {
		w := httptest.NewRecorder()
		*counts = adminSQLCounts{}
		a.handleListUsers(w, benchHandlerReq(t, actor, "/api/admin/users?includeSummary=true&"+tc.query))
		var out struct {
			Items   []AdminUser
			HasMore bool
			Summary *adminUserSummary
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || out.Summary == nil || *out.Summary != tc.summary || out.Items == nil || len(out.Items) != tc.n || out.HasMore != tc.more || counts.reads != tc.reads || counts.writes != 0 {
			t.Fatalf("%s status=%d response=%s counts=%+v", tc.query, w.Code, w.Body.String(), *counts)
		}
	}
}
