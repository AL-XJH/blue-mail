package app

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestRegistrationInviteUsageFilters(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	const path = "/api/admin/registration-invites"
	group := createAssignableGroup(t, admin, "批次组", []string{PermissionMailStats})
	var invites [3]RegistrationInvite
	for i := range invites {
		payload := map[string]any{"maxUses": 2}
		if i == 0 {
			payload["permissionGroupIds"] = []string{group.ID}
		}
		req := httptest.NewRequest("POST", path, strings.NewReader(jsonEncode(payload)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(admin.cookie)
		rec := httptest.NewRecorder()
		a.Router().ServeHTTP(rec, req)
		if rec.Code != 201 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("create status=%d cache=%s", rec.Code, rec.Header().Get("Cache-Control"))
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &invites[i]); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec("UPDATE registration_invites SET used_count=?, created_at=? WHERE id=?", i, a.now().UTC().Add(time.Duration(i)*time.Hour).Format(registrationInviteTimestampLayout), invites[i].ID); err != nil {
			t.Fatal(err)
		}
	}
	if code := admin.do("DELETE", "/api/admin/permission-groups/"+group.ID, nil, nil); code != 200 {
		t.Fatal(code)
	}
	for _, tc := range []struct {
		query string
		index int
		more  bool
	}{
		{"status=remaining&limit=1", 1, true}, {"status=remaining&limit=1&offset=1", 0, false}, {"status=partial&createdBy=ADMIN%40blue-mail.local", 1, false}, {"status=exhausted", 2, false}, {"status=unused", 0, false}, {"createdBy=other%40example.test", -1, false}, {"status=remaining&offset=2", -1, false},
	} {
		var page struct {
			Items   []RegistrationInvite
			HasMore bool
		}
		if code := admin.do("GET", path+"?"+tc.query, nil, &page); code != 200 || page.HasMore != tc.more || page.Items == nil {
			t.Fatalf("%s code=%d more=%t", tc.query, code, page.HasMore)
		}
		if tc.index < 0 {
			if len(page.Items) != 0 {
				t.Fatal(tc.query)
			}
			continue
		}
		if len(page.Items) != 1 || page.Items[0].ID != invites[tc.index].ID || page.Items[0].RemainingUses != 2-tc.index {
			t.Fatal(tc.query)
		}
		missing := page.Items[0].UnavailableGroupIDs
		if tc.index == 0 && (len(missing) != 1 || missing[0] != group.ID) || tc.index != 0 && len(missing) != 0 {
			t.Fatalf("%s missing=%v", tc.query, missing)
		}
	}
	for _, query := range []string{"status=bad", "createdBy=invalid"} {
		if code := admin.do("GET", path+"?"+query, nil, nil); code != 400 {
			t.Fatalf("%s code=%d", query, code)
		}
	}
	req := httptest.NewRequest("GET", path, nil)
	req.AddCookie(admin.cookie)
	rec := httptest.NewRecorder()
	a.Router().ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list status=%d cache=%s", rec.Code, rec.Header().Get("Cache-Control"))
	}
}

func TestRegistrationInviteUsageSummary(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	seedAdminTarget(t, a, 0)
	group := createAssignableGroup(t, admin, "统计组", []string{PermissionMailStats})
	const path = "/api/admin/registration-invites?"
	const stamp = "2026-03-01T12:00:00Z"
	const filter = "createdBy=ADMIN%40blue-mail.local&status=remaining&limit=1"
	for i, id := range []string{"a", "b", "c", "d"} {
		owner := user.ID
		if id == "d" {
			owner = "target"
		}
		if _, err := a.db.Exec(`INSERT INTO registration_invites(id,code,max_uses,used_count,permission_group_ids_json,created_by,created_at,updated_at)
			VALUES(?,?,2,?,?,?,?,?)`, id, "CODE-"+id, i%3, jsonEncode([]string{group.ID}), owner, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	type page struct {
		Items                []RegistrationInvite
		NextCursor           string
		Total, RemainingUses *int64
		StatusCounts         map[string]int64
	}
	get := func(query string) page {
		t.Helper()
		var p page
		if got := admin.do("GET", path+query, nil, &p); got != 200 || p.Items == nil {
			t.Fatalf("%s status %d", query, got)
		}
		return p
	}
	first := get(filter)
	for _, p := range []page{first, get(filter + "&includeSummary=false")} {
		if p.Total != nil || p.RemainingUses != nil || p.StatusCounts != nil || p.NextCursor == "" {
			t.Fatal("summary must be opt-in and preserve pagination")
		}
	}
	counts := map[string]int64{"unused": 1, "partial": 1, "remaining": 2, "exhausted": 1}
	for _, tc := range []struct {
		query            string
		total, remaining int64
		ids              string
		counts           map[string]int64
	}{
		{filter + "&cursor=" + first.NextCursor, 2, 3, "a", counts},
		{filter + "&offset=99", 2, 3, "", counts},
		{"createdBy=admin%40blue-mail.local&status=partial", 1, 1, "b", counts},
		{"createdBy=admin%40blue-mail.local&status=exhausted", 1, 0, "c", counts},
		{"", 4, 5, "dcba", map[string]int64{"unused": 2, "partial": 1, "remaining": 3, "exhausted": 1}},
		{"createdBy=missing%40example.test", 0, 0, "", map[string]int64{"unused": 0, "partial": 0, "remaining": 0, "exhausted": 0}},
	} {
		p := get("includeSummary=true&" + tc.query)
		var ids string
		for _, item := range p.Items {
			ids += item.ID
			if len(item.PermissionGroups) != 1 || item.PermissionGroups[0].ID != group.ID {
				t.Fatal("group lookup missing")
			}
		}
		if ids != tc.ids || p.Total == nil || *p.Total != tc.total || p.RemainingUses == nil || *p.RemainingUses != tc.remaining || !maps.Equal(p.StatusCounts, tc.counts) {
			t.Fatalf("%s ids=%q response=%s", tc.query, ids, jsonEncode(p))
		}
	}
	for _, q := range []string{"includeSummary=", "includeSummary=yes", "includeSummary=false&includeSummary=true"} {
		if code := admin.do("GET", path+q, nil, nil); code != 400 {
			t.Fatalf("%s status %d", q, code)
		}
	}
}

func TestRegistrationInviteLimitReauthAndConcurrency(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	enableInviteRegistration(t, admin)
	const base = "/api/admin/registration-invites"
	var invite RegistrationInvite
	if code := admin.do("POST", base, map[string]int{"maxUses": 1}, &invite); code != 201 {
		t.Fatal(code)
	}
	path := base + "/" + invite.ID
	payload := map[string]any{"expectedMaxUses": 1, "maxUses": 2, "currentPassword": admin.password}
	update := func(want int) {
		t.Helper()
		if code := admin.do("POST", path, payload, nil); code != want {
			t.Fatalf("update status=%d want=%d", code, want)
		}
	}
	update(400)
	payload["expectedUsedCount"] = 0
	if code := admin.do("POST", base+"/missing", payload, nil); code != 404 {
		t.Fatal(code)
	}
	user := &testClient{t: t, server: admin.server}
	if code := user.do("POST", "/api/auth/register", map[string]string{"email": "first@example.test", "password": "Password123!", "inviteCode": invite.Code}, nil); code != 201 {
		t.Fatal(code)
	}
	if code := user.do("POST", path, payload, nil); code != 403 {
		t.Fatal(code)
	}
	update(409) // 编辑期间已核销一次。
	payload["expectedUsedCount"] = 1
	payload["maxUses"] = 1_000_001
	update(400)
	payload["maxUses"] = 2
	payload["currentPassword"] = "incorrect"
	update(401)
	payload["currentPassword"] = admin.password
	update(200)
	update(409) // 另一位管理员仍持有旧上限。
	payload["expectedMaxUses"] = 2
	update(200)
	second := &testClient{t: t, server: admin.server}
	if code := second.do("POST", "/api/auth/register", map[string]string{"email": "second@example.test", "password": "Password123!", "inviteCode": invite.Code}, nil); code != 201 {
		t.Fatal(code)
	}
	payload["expectedUsedCount"] = 2
	payload["maxUses"] = 1
	update(400)
	payload["maxUses"] = 3
	_, _, totp := loginChallengeFixture(t, a)
	update(401)
	payload["twoFactorCode"] = totp
	payload["expectedUsedCount"] = 1
	update(409)
	payload["expectedUsedCount"] = 2
	var result struct {
		OK                                bool
		MaxUses, UsedCount, RemainingUses int
	}
	if code := admin.do("POST", path, payload, &result); code != 200 || !result.OK || result.MaxUses != 3 || result.UsedCount != 2 || result.RemainingUses != 1 {
		t.Fatalf("status=%d result=%+v", code, result)
	}
	var page struct{ Items []RegistrationInvite }
	if code := admin.do("GET", base, nil, &page); code != 200 || len(page.Items) != 1 || page.Items[0].Code != invite.Code || page.Items[0].UsedCount != 2 || page.Items[0].MaxUses != 3 {
		t.Fatal("changed code or incorrect counters")
	}
}

func TestRegistrationInviteLimitRejectsMissingGrants(t *testing.T) {
	_, admin, _ := newAdminPaginationTest(t)
	group := createAssignableGroup(t, admin, "已撤销的授权组", []string{PermissionMailStats})
	const base = "/api/admin/registration-invites"
	var invite RegistrationInvite
	if code := admin.do("POST", base, map[string]any{"maxUses": 2, "permissionGroupIds": []string{group.ID}}, &invite); code != 201 {
		t.Fatal(code)
	}
	if code := admin.do("DELETE", "/api/admin/permission-groups/"+group.ID, nil, nil); code != 200 {
		t.Fatal(code)
	}
	payload := map[string]any{"expectedMaxUses": 2, "expectedUsedCount": 0, "maxUses": 3, "currentPassword": admin.password}
	if code := admin.do("POST", base+"/"+invite.ID, payload, nil); code != 409 {
		t.Fatal(code)
	}
	payload["maxUses"] = 1
	if code := admin.do("POST", base+"/"+invite.ID, payload, nil); code != 200 {
		t.Fatal(code)
	}
}

func TestRegistrationInviteWritesRecheckAdmin(t *testing.T) {
	const base = "/api/admin/registration-invites"
	for _, method := range []string{"POST", "DELETE"} {
		for _, change := range []string{"logout", "demote"} {
			t.Run(method+"/"+change, func(t *testing.T) {
				a, admin, _ := newAdminPaginationTest(t)
				id := mustAdminUserID(t, a)
				path := base
				wantCount := 0
				if method == "DELETE" {
					var invite RegistrationInvite
					if code := admin.do("POST", base, map[string]any{"maxUses": 1}, &invite); code != 201 {
						t.Fatal(code)
					}
					path += "/" + invite.ID
					wantCount = 1
				}
				req := httptest.NewRequest(method, path, strings.NewReader(`{"maxUses":1}`))
				req.Header.Set("Content-Type", "application/json")
				req.AddCookie(admin.cookie)
				// Commit the change after both route guards, before the handler runs.
				router := chi.NewRouter()
				router.Use(a.requireAuth, a.requireSuperAdmin)
				router.Use(func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						query := "DELETE FROM sessions WHERE user_id=?"
						if change == "demote" {
							query = "UPDATE users SET role='user' WHERE id=?"
						}
						result, err := a.db.Exec(query, id)
						if err != nil {
							t.Fatal(err)
						}
						if n, err := result.RowsAffected(); err != nil || n == 0 {
							t.Fatalf("admin change affected %d rows, err=%v", n, err)
						}
						next.ServeHTTP(w, r)
					})
				})
				router.Post(base, a.handleCreateRegistrationInvite)
				router.Delete(base+"/{id}", a.handleDeleteRegistrationInvite)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				var count int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM registration_invites").Scan(&count); err != nil {
					t.Fatal(err)
				}
				want := 403
				if change == "logout" {
					want = 401
					if w.Header().Get("X-BlueMail-Session") != "expired" {
						t.Error("missing expired session header")
					}
				}
				if w.Code != want || count != wantCount {
					t.Fatalf("status=%d want=%d invites=%d want=%d", w.Code, want, count, wantCount)
				}
			})
		}
	}
}

func TestRegistrationInviteRepairGroups(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	enableInviteRegistration(t, admin)
	first := createAssignableGroup(t, admin, "原授权组", []string{PermissionMailStats})
	replacement := createAssignableGroup(t, admin, "替代授权组", []string{PermissionMailStats})
	const base = "/api/admin/registration-invites"
	var invite RegistrationInvite
	if got := admin.do("POST", base, map[string]any{"maxUses": 3}, &invite); got != 201 {
		t.Fatal(got)
	}
	path := base + "/" + invite.ID + "/groups"
	register := func(email string, want int) *testClient {
		t.Helper()
		user := &testClient{t: t, server: admin.server}
		if got := user.do("POST", "/api/auth/register", map[string]string{"email": email, "password": "Password123!", "inviteCode": invite.Code}, nil); got != want {
			t.Fatalf("register %d want %d", got, want)
		}
		return user
	}
	earlier := register("earlier@example.test", 201)
	bind := map[string]any{"expectedMaxUses": 3, "expectedUsedCount": 1, "expectedPermissionGroupIds": []string{}, "permissionGroupIds": []string{first.ID}, "currentPassword": admin.password}
	if got := admin.do("POST", path, bind, nil); got != 200 {
		t.Fatal(got)
	}
	if got := admin.do("DELETE", "/api/admin/permission-groups/"+first.ID, nil, nil); got != 200 {
		t.Fatal(got)
	}
	register("later@example.test", 409)
	payload := map[string]any{"expectedMaxUses": 3, "expectedUsedCount": 1, "expectedPermissionGroupIds": []string{first.ID}, "currentPassword": admin.password}
	edit := func(want int) {
		t.Helper()
		var out struct {
			OK               bool
			PermissionGroups []PermissionGroupSummary
		}
		if got := admin.do("POST", path, payload, &out); got != want {
			t.Fatalf("edit %d want %d", got, want)
		}
		if want == 200 && (!out.OK || out.PermissionGroups == nil || len(out.PermissionGroups) != len(payload["permissionGroupIds"].([]string))) {
			t.Fatal(out)
		}
	}
	edit(400)
	for _, bad := range [][]string{nil, {" "}, {replacement.ID, replacement.ID}, {PermissionGroupSuperAdmin}, {PermissionGroupRegular}, {first.ID}} {
		payload["permissionGroupIds"] = bad
		edit(400)
	}
	payload["permissionGroupIds"] = []string{replacement.ID}
	if got := earlier.do("POST", path, payload, nil); got != 403 {
		t.Fatal(got)
	}
	payload["currentPassword"] = "invalid"
	edit(401)
	payload["currentPassword"] = admin.password
	_, _, totp := loginChallengeFixture(t, a)
	edit(401)
	payload["twoFactorCode"] = totp
	payload["expectedUsedCount"] = 0
	edit(409)
	payload["expectedUsedCount"] = 1
	payload["expectedPermissionGroupIds"] = []string{}
	edit(409)
	payload["expectedPermissionGroupIds"] = []string{first.ID}
	edit(200)
	edit(401)
	later := register("later@example.test", 201)
	for user, want := range map[*testClient]bool{earlier: false, later: true} {
		var me struct{ User User }
		if got := user.do("GET", "/api/me", nil, &me); got != 200 || containsString(me.User.PermissionGroupIDs, replacement.ID) != want {
			t.Fatalf("membership %d %v want replacement=%t", got, me.User.PermissionGroupIDs, want)
		}
	}
	var page struct{ Items []RegistrationInvite }
	if got := admin.do("GET", base, nil, &page); got != 200 || len(page.Items) != 1 {
		t.Fatal(got)
	}
	if item := page.Items[0]; item.Code != invite.Code || item.UsedCount != 2 || item.RemainingUses != 1 || len(item.PermissionGroups) != 1 || item.PermissionGroups[0].Name != replacement.Name || len(item.UnavailableGroupIDs) != 0 {
		t.Error("repair changed counters, code or group metadata")
	}
}

func TestRegistrationInviteBatchAtomic(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	enableInviteRegistration(t, admin)
	const base = "/api/admin/registration-invites"
	const path = base + "/batch"
	group := createAssignableGroup(t, admin, "批量邀请码用户组", []string{PermissionMailStats})
	seedAdminTarget(t, a, 1)
	cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, "target")
	if err != nil {
		t.Fatal(err)
	}
	ordinary := &testClient{t: t, server: admin.server, cookie: cookie}
	req := map[string]any{"count": 3, "maxUses": 1, "permissionGroupIds": []string{group.ID}, "currentPassword": admin.password}
	if got := ordinary.do("POST", path, req, nil); got != 403 {
		t.Fatal(got)
	}
	for _, bad := range []int{0, 101} {
		req["count"] = bad
		if got := admin.do("POST", path, req, nil); got != 400 {
			t.Fatal(got)
		}
	}
	req["count"] = 3
	_, _, totp := loginChallengeFixture(t, a)
	if got := admin.do("POST", path, req, nil); got != 401 {
		t.Fatal(got)
	}
	req["twoFactorCode"] = totp
	req["permissionGroupIds"] = []string{group.ID, "missing-group"}
	if got := admin.do("POST", path, req, nil); got != 400 {
		t.Fatal(got)
	}
	req["permissionGroupIds"] = []string{group.ID}
	// FAIL leaves the earlier rows of the same statement in the transaction.
	// Verify the handler rolls back those rows and its TOTP consumption.
	if _, err := a.db.Exec("CREATE TRIGGER fail_second_invite BEFORE INSERT ON registration_invites WHEN (SELECT COUNT(*) FROM registration_invites)>0 BEGIN SELECT RAISE(FAIL,'synthetic'); END"); err != nil {
		t.Fatal(err)
	}
	if got := admin.do("POST", path, req, nil); got != 500 {
		t.Fatal(got)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM registration_invites").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER fail_second_invite"); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", path, strings.NewReader(jsonEncode(req)))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(admin.cookie)
	w := httptest.NewRecorder()
	a.Router().ServeHTTP(w, r)
	var out struct{ Items []RegistrationInvite }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 201 || len(out.Items) != 3 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, err)
	}
	codes := map[string]bool{}
	for _, item := range out.Items {
		if codes[item.Code] || item.ID == "" || !strings.HasPrefix(item.Code, "INV-") || item.RemainingUses != 1 || item.UsedCount != 0 || len(item.PermissionGroupIDs) != 1 || item.PermissionGroupIDs[0] != group.ID {
			t.Fatal("invalid batch result")
		}
		codes[item.Code] = true
	}
	guest := &testClient{t: t, server: admin.server}
	if got := guest.do("POST", "/api/auth/register", map[string]string{"email": "batch@example.test", "password": "Password123!", "inviteCode": out.Items[1].Code}, nil); got != 201 {
		t.Fatal(got)
	}
	var list struct{ Items []RegistrationInvite }
	if got := admin.do("GET", base+"?status=unused", nil, &list); got != 200 || len(list.Items) != 2 {
		t.Fatal(got, len(list.Items))
	}
	if got := admin.do("POST", path, req, nil); got != 401 {
		t.Fatal(got)
	}
}

func TestRegistrationInviteBatchRevokeSnapshot(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	const base = "/api/admin/registration-invites"
	const path = base + "/revoke"
	var created struct{ Items []RegistrationInvite }
	if got := admin.do("POST", base+"/batch", map[string]any{"count": 3, "maxUses": 2, "currentPassword": admin.password}, &created); got != 201 || len(created.Items) != 3 {
		t.Fatal(got)
	}
	type selection struct {
		ID       string `json:"id"`
		Revision string `json:"revision"`
	}
	pick := func(i RegistrationInvite) selection { return selection{i.ID, i.Revision} }
	first, second := pick(created.Items[0]), pick(created.Items[1])
	if first.Revision == "" || second.Revision == first.Revision {
		t.Fatal("missing or shared revision")
	}
	seedAdminTarget(t, a, 1)
	cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, "target")
	if err != nil {
		t.Fatal(err)
	}
	ordinary := &testClient{t: t, server: admin.server, cookie: cookie}
	payload := map[string]any{"currentPassword": admin.password, "items": []selection{first, second}}
	if got := ordinary.do("POST", path, payload, nil); got != 403 {
		t.Fatal(got)
	}
	revoke := func(items []selection, want int) {
		t.Helper()
		payload["items"] = items
		var out struct {
			OK      bool
			Revoked int
		}
		if got := admin.do("POST", path, payload, &out); got != want || want == 200 && (!out.OK || out.Revoked != len(items)) {
			t.Fatal(got, want, out)
		}
	}
	for _, bad := range [][]selection{nil, {}, {first, first}, {{ID: first.ID}}, make([]selection, 101)} {
		revoke(bad, 400)
	}
	_, _, code := loginChallengeFixture(t, a)
	selected := []selection{first, second}
	revoke(selected, 401)
	payload["twoFactorCode"] = code
	revoke([]selection{first, {"missing", second.Revision}}, 409)
	refresh := func(id string) selection {
		t.Helper()
		var page struct{ Items []RegistrationInvite }
		if got := admin.do("GET", base, nil, &page); got != 200 || len(page.Items) != 3 {
			t.Fatalf("partial delete: %d %d", got, len(page.Items))
		}
		for _, item := range page.Items {
			if item.ID == id {
				return pick(item)
			}
		}
		t.Fatal("missing selected invite")
		return selection{}
	}
	if refresh(first.ID) != first {
		t.Fatal("create and list revisions differ")
	}
	for _, change := range []string{"used_count=used_count+1", "max_uses=max_uses+1", `permission_group_ids_json='["removed"]'`} {
		if _, err := a.db.Exec("UPDATE registration_invites SET "+change+" WHERE id=?", second.ID); err != nil {
			t.Fatal(err)
		}
		revoke(selected, 409)
		selected[1] = refresh(second.ID)
	}
	if _, err := a.db.Exec("CREATE TRIGGER fail_invite_delete BEFORE DELETE ON registration_invites WHEN (SELECT COUNT(*) FROM registration_invites)<3 BEGIN SELECT RAISE(FAIL,'synthetic'); END"); err != nil {
		t.Fatal(err)
	}
	revoke(selected, 500)
	refresh(first.ID)
	if _, err := a.db.Exec("DROP TRIGGER fail_invite_delete"); err != nil {
		t.Fatal(err)
	}
	revoke(selected, 200)
	var page struct{ Items []RegistrationInvite }
	if got := admin.do("GET", base, nil, &page); got != 200 || len(page.Items) != 1 || page.Items[0].ID != created.Items[2].ID {
		t.Fatal(got, len(page.Items))
	}
	revoke([]selection{pick(page.Items[0])}, 401)
}

func TestRegistrationInviteCursorAcrossChanges(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	const path = "/api/admin/registration-invites?"
	const filters = "status=remaining&createdBy=admin%40blue-mail.local&"
	const stamp = "2026-03-01T12:00:00.000000000Z"
	insert := func(id, created string, used int) {
		t.Helper()
		if _, err := a.db.Exec(`INSERT INTO registration_invites(id,code,max_uses,used_count,created_by,created_at,updated_at) VALUES(?,?,2,?,?,?,?)`, id, "PRIVATE-CODE-"+id, used, user.ID, created, created); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"b", "c", "d", "e"} {
		insert(id, stamp, 0)
	}
	insert("a", "2026-02-01T10:00:00Z", 0)
	insert("cc", stamp, 2)
	page := func(query, want string, more bool) string {
		t.Helper()
		var out struct {
			Items      []RegistrationInvite
			HasMore    bool
			NextCursor string
		}
		if code := admin.do("GET", path+query, nil, &out); code != 200 {
			t.Fatalf("list status %d", code)
		}
		var ids []string
		for _, item := range out.Items {
			ids = append(ids, item.ID)
		}
		if strings.Join(ids, ",") != want || out.HasMore != more || (out.NextCursor != "") != more {
			t.Fatalf("ids=%v hasMore=%v cursor present=%v", ids, out.HasMore, out.NextCursor != "")
		}
		if more {
			data, err := base64.RawURLEncoding.DecodeString(out.NextCursor)
			if err != nil || strings.Contains(string(data), "PRIVATE-CODE") || strings.Contains(string(data), user.Email) {
				t.Fatal("cursor should contain only the boundary and filter digest")
			}
		}
		return out.NextCursor
	}
	first := page("status=remaining&createdBy=ADMIN%40blue-mail.local&limit=2", "e,d", true)
	// New entries above the boundary would repeat a row with offset pagination.
	insert("z", "2026-04-01T12:00:00Z", 0)
	second := page(filters+"limit=1&cursor="+first, "c", true)
	// Revoking the boundary itself must not skip the next invite.
	if _, err := a.db.Exec("DELETE FROM registration_invites WHERE id IN ('e','d','c')"); err != nil {
		t.Fatal(err)
	}
	page(filters+"limit=2&cursor="+second, "b,a", false)
	for _, q := range []string{
		filters + "cursor=bad!", filters + "cursor=" + strings.Repeat("x", 513), filters + "cursor=" + first + "&cursor=" + second,
		filters + "offset=1&cursor=" + first, "status=unused&createdBy=admin%40blue-mail.local&cursor=" + first,
		"status=remaining&cursor=" + first,
	} {
		if code := admin.do("GET", path+q, nil, nil); code != 400 {
			t.Fatalf("invalid cursor returned %d", code)
		}
	}
}

func TestRegistrationInviteInvalidGroupSelectionNeverFallsBack(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	enableInviteRegistration(t, admin)
	const path = "/api/admin/registration-invites"
	group := createAssignableGroup(t, admin, "受限注册", []string{PermissionMailStats})
	for _, groups := range [][]any{{nil}, {" "}, {group.ID, nil}, {group.ID, group.ID}, {" " + group.ID}} {
		if got := admin.do("POST", path, map[string]any{"maxUses": 1, "permissionGroupIds": groups}, nil); got != http.StatusBadRequest {
			t.Fatalf("groups=%v status=%d", groups, got)
		}
	}
	var invite RegistrationInvite
	if got := admin.do("POST", path, map[string]any{"maxUses": 1, "permissionGroupIds": []string{}}, &invite); got != http.StatusCreated {
		t.Fatal(got)
	}
	if _, err := a.db.Exec("UPDATE registration_invites SET permission_group_ids_json='[null]' WHERE id=?", invite.ID); err != nil {
		t.Fatal(err)
	}
	if got := admin.do("POST", path+"/"+invite.ID, map[string]any{"expectedMaxUses": 1, "expectedUsedCount": 0, "maxUses": 2, "currentPassword": admin.password}, nil); got != http.StatusConflict {
		t.Fatalf("increase status=%d", got)
	}
	guest := &testClient{t: t, server: admin.server}
	if got := guest.do("POST", "/api/auth/register", map[string]string{"email": "bad-grant@example.test", "password": "Password123!", "inviteCode": invite.Code}, nil); got != http.StatusConflict || guest.cookie != nil {
		t.Fatalf("registration status=%d", got)
	}
	var total, used, limit int
	if err := a.db.QueryRow("SELECT COUNT(*),SUM(used_count),SUM(max_uses) FROM registration_invites").Scan(&total, &used, &limit); err != nil || total != 1 || used != 0 || limit != 1 {
		t.Fatalf("invites=%d used=%d limit=%d err=%v", total, used, limit, err)
	}
}
