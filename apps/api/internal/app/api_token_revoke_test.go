package app

import (
	"testing"
	"time"
)

func TestAPITokenRevokeOneAndAll(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/api-tokens"
	const revoke = path + "/revoke"
	first := createTestAPIToken(t, client, "first")
	second := createTestAPIToken(t, client, "second")
	var firstID, secondID string
	for token, id := range map[string]*string{first: &firstID, second: &secondID} {
		if err := a.db.QueryRow("SELECT id FROM api_tokens WHERE token_hash=?", hashToken(token)).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	bearer := &testClient{t: t, server: client.server, bearer: first}
	if status := bearer.do("GET", "/api/open/domains", nil, nil); status != 200 {
		t.Fatal(status)
	}
	if status := client.do("POST", path+"/"+secondID, map[string]bool{"disabled": true}, nil); status != 200 {
		t.Fatal(status)
	}
	for _, req := range []map[string]any{{}, {"tokenId": " "}, {"tokenId": firstID, "all": true}, {"all": false}} {
		if status := client.do("POST", revoke, req, nil); status != 400 {
			t.Fatal(req, status)
		}
	}
	req := map[string]any{"tokenId": firstID}
	if status := client.do("POST", revoke, req, nil); status != 401 {
		t.Fatal(status)
	}
	req["currentPassword"] = client.password
	for _, want := range []int{1, 0} {
		var out struct {
			OK      bool
			Revoked int
		}
		if status := client.do("POST", revoke, req, &out); status != 200 || !out.OK || out.Revoked != want {
			t.Fatal(status, out)
		}
	}
	if status := bearer.do("GET", "/api/open/domains", nil, nil); status != 401 {
		t.Fatal(status)
	}
	if status := client.do("POST", path+"/"+firstID, map[string]any{"disabled": false, "currentPassword": client.password}, nil); status != 409 {
		t.Fatal(status)
	}
	user, _ := defaultAdminUserAndMailbox(t, a)
	item, err := a.apiTokenByID(t.Context(), user.ID, firstID)
	if err != nil || !item.Revoked || !item.Disabled || item.Name != "first" || item.LastUsedAt == nil {
		t.Fatal(item, err)
	}
	item, err = a.apiTokenByID(t.Context(), user.ID, secondID)
	if err != nil || item.Revoked || !item.Disabled {
		t.Fatal(item, err)
	}
	if status := client.do("POST", "/api/admin/users", map[string]string{"email": "other@blue-mail.local", "displayName": "other", "password": "Password123!", "role": "user"}, nil); status != 201 {
		t.Fatal(status)
	}
	other := &testClient{t: t, server: client.server}
	if status := other.do("POST", "/api/auth/login", map[string]string{"email": "other@blue-mail.local", "password": "Password123!"}, nil); status != 200 {
		t.Fatal(status)
	}
	otherToken := createTestAPIToken(t, other, "other")
	var foreignID string
	if err := a.db.QueryRow("SELECT id FROM api_tokens WHERE token_hash=?", hashToken(otherToken)).Scan(&foreignID); err != nil {
		t.Fatal(err)
	}
	req["tokenId"] = foreignID
	if status := client.do("POST", revoke, req, nil); status != 404 {
		t.Fatal(status)
	}
	createTestAPIToken(t, client, "third")
	for _, want := range []int{2, 0} {
		var out struct{ Revoked int }
		if status := client.do("POST", revoke, map[string]any{"all": true, "currentPassword": client.password}, &out); status != 200 || out.Revoked != want {
			t.Fatal(status, out)
		}
	}
	var list struct{ Items []APIToken }
	if status := other.do("GET", path, nil, &list); status != 200 || len(list.Items) != 1 || list.Items[0].Revoked || list.Items[0].Disabled {
		t.Fatal(status, list)
	}
	var stillValid int
	if err := a.db.QueryRow("SELECT count(*) FROM api_tokens WHERE user_id=? AND (disabled<>1 OR token_hash NOT LIKE 'revoked:%')", user.ID).Scan(&stillValid); err != nil || stillValid != 0 {
		t.Fatal(stillValid, err)
	}
}

func TestAPITokenRevokeRollsBackTOTP(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	createTestAPIToken(t, client, "automation")
	now := time.Now().UTC()
	a.setNow(func() time.Time { return now })
	seed, err := newTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := a.encryptTOTPSecret(seed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret=? WHERE email=?", stored, a.config().AdminEmail); err != nil {
		t.Fatal(err)
	}
	const path = "/api/me/api-tokens/revoke"
	req := map[string]any{"currentPassword": client.password, "all": true}
	if status := client.do("POST", path, req, nil); status != 401 {
		t.Fatal(status)
	}
	code, err := generateTOTP(seed, now)
	if err != nil {
		t.Fatal(err)
	}
	req["twoFactorCode"] = code
	if _, err := a.db.Exec("CREATE TRIGGER block_revoke BEFORE UPDATE ON api_tokens BEGIN SELECT RAISE(ABORT,'blocked'); END"); err != nil {
		t.Fatal(err)
	}
	if status := client.do("POST", path, req, nil); status != 500 {
		t.Fatal(status)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_revoke"); err != nil {
		t.Fatal(err)
	}
	var out struct{ Revoked int }
	if status := client.do("POST", path, req, &out); status != 200 || out.Revoked != 1 {
		t.Fatal(status, out)
	}
	if status := client.do("POST", path, req, nil); status != 401 {
		t.Fatal(status)
	}
}

func TestAPITokenRevokeSelectionIsAtomic(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/api-tokens/revoke"
	for _, name := range []string{"first", "second", "spare"} {
		createTestAPIToken(t, client, name)
	}
	idFor := func(name string) string {
		t.Helper()
		var id string
		if err := a.db.QueryRow("SELECT id FROM api_tokens WHERE name=?", name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	first, second := idFor("first"), idFor("second")
	selected := []string{first, second}
	run := func(payload map[string]any, want, count int) {
		t.Helper()
		payload["currentPassword"] = client.password
		var out struct{ Revoked int }
		if status := client.do("POST", path, payload, &out); status != want || out.Revoked != count {
			t.Fatalf("status=%d revoked=%d want=%d/%d", status, out.Revoked, want, count)
		}
	}
	verify := func(active int) {
		t.Helper()
		var n int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM api_tokens WHERE disabled=0 AND token_hash NOT LIKE 'revoked:%'").Scan(&n); err != nil || n != active {
			t.Fatalf("active=%d want=%d err=%v", n, active, err)
		}
	}
	for _, payload := range []map[string]any{
		{"tokenIds": nil}, {"tokenIds": []string{}}, {"tokenIds": []string{first, first}}, {"tokenIds": []string{first, " "}},
		{"tokenIds": selected, "all": true}, {"tokenIds": selected, "tokenId": first}, {"tokenIds": selected, "tokenId": nil},
		{"tokenId": "", "all": true}, {"tokenId": nil, "all": true},
	} {
		run(payload, 400, 0)
	}
	verify(3)
	run(map[string]any{"tokenIds": []string{first, "missing"}}, 404, 0)
	verify(3)
	if _, err := a.db.Exec("CREATE TRIGGER skip_revoke BEFORE UPDATE ON api_tokens WHEN OLD.name='second' BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []map[string]any{{"tokenIds": selected}, {"all": true}, {"tokenId": second}} {
		run(payload, 500, 0)
		verify(3)
	}
	if _, err := a.db.Exec("DROP TRIGGER skip_revoke"); err != nil {
		t.Fatal(err)
	}
	run(map[string]any{"tokenId": first}, 200, 1)
	run(map[string]any{"tokenIds": selected}, 200, 1)
	run(map[string]any{"tokenIds": selected}, 200, 0)
	verify(1)
	var name string
	if err := a.db.QueryRow("SELECT name FROM api_tokens WHERE disabled=0").Scan(&name); err != nil || name != "spare" {
		t.Fatal("unselected token changed", err)
	}
}

func TestAPITokenRevokeIdleSelection(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	now := a.now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	const path = "/api/me/api-tokens"
	const revoke = path + "/revoke"
	var ids []string
	var bearer *testClient
	for _, name := range []string{"idle", "recent", "rotated", "unreadable", "idle2"} {
		token := createTestAPIToken(t, client, name)
		if name == "recent" {
			bearer = &testClient{t: t, server: client.server, bearer: token}
		}
		var id string
		if err := a.db.QueryRow("SELECT id FROM api_tokens WHERE token_hash=?", hashToken(token)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	a.setNow(func() time.Time { return now.Add(2 * time.Hour) })
	before := now.Add(time.Hour).Format(time.RFC3339Nano)
	var inventory struct{ Total int }
	if code := client.do("GET", path+"?inactiveBefore="+before, nil, &inventory); code != 200 || inventory.Total != 5 {
		t.Fatal(code, inventory)
	}
	if code := bearer.do("GET", "/api/open/domains", nil, nil); code != 200 {
		t.Fatal(code)
	}
	if code := client.do("POST", path+"/"+ids[2]+"/rotate", map[string]string{"currentPassword": client.password}, nil); code != 200 {
		t.Fatal(code)
	}
	if _, err := a.db.Exec("UPDATE api_tokens SET last_used_at='broken' WHERE id=?", ids[3]); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		other string
		want  int
	}{{ids[1], 409}, {ids[2], 409}, {ids[3], 409}, {"missing", 404}} {
		req := map[string]any{"currentPassword": client.password, "tokenIds": []string{ids[0], tc.other}, "inactiveBefore": before}
		if code := client.do("POST", revoke, req, nil); code != tc.want {
			t.Fatal(code, tc.want)
		}
	}
	for _, id := range ids {
		item, err := a.apiTokenByID(t.Context(), box.UserID, id)
		if err != nil || item.Revoked {
			t.Fatal("partial revoke", err, item)
		}
	}
	req := map[string]any{"currentPassword": client.password, "tokenIds": []string{ids[0], ids[4]}, "inactiveBefore": before}
	for _, want := range []int{2, 0} {
		var out struct{ Revoked int }
		if code := client.do("POST", revoke, req, &out); code != 200 || out.Revoked != want {
			t.Fatal(code, out)
		}
	}
	if code := bearer.do("GET", "/api/open/domains", nil, nil); code != 200 {
		t.Fatal(code)
	}
}

func TestAPITokenRevokeStrictSelectionAndIdleBoundary(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	token := createTestAPIToken(t, client, "keep")
	var id, updated string
	if err := a.db.QueryRow("SELECT id,updated_at FROM api_tokens WHERE token_hash=?", hashToken(token)).Scan(&id, &updated); err != nil {
		t.Fatal(err)
	}
	const revoke = "/api/me/api-tokens/revoke"
	for _, req := range []map[string]any{
		{"tokenId": nil, "all": true}, {"tokenId": "", "all": true}, {"tokenId": nil, "tokenIds": []string{id}}, {"all": true, "inactiveBefore": updated},
		{"tokenId": id, "inactiveBefore": nil}, {"tokenId": id, "inactiveBefore": ""}, {"tokenId": id, "inactiveBefore": "bad"}, {"tokenId": id, "inactiveBefore": "2099-01-01T00:00:00Z"},
	} {
		req["currentPassword"] = client.password
		if code := client.do("POST", revoke, req, nil); code != 400 {
			t.Fatal(code)
		}
	}
	req := map[string]any{"tokenId": id, "inactiveBefore": updated, "currentPassword": client.password}
	if code := client.do("POST", revoke, req, nil); code != 409 {
		t.Fatal("inclusive cutoff", code)
	}
	if item, err := a.apiTokenByID(t.Context(), box.UserID, id); err != nil || item.Revoked {
		t.Fatal(item, err)
	}
	req["inactiveBefore"] = parseTime(updated).Add(time.Nanosecond).Format(time.RFC3339Nano)
	if code := client.do("POST", revoke, req, nil); code != 200 {
		t.Fatal(code)
	}
}

func TestAPITokenRevokeExpirySelection(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	const path = "/api/me/api-tokens"
	cutoff := a.now().UTC().Add(time.Hour).Truncate(time.Second)
	soon := cutoff.Add(-time.Nanosecond).Format(time.RFC3339Nano)
	for _, id := range []string{"soon", "changed"} {
		stamp := messageTimestamp(a.now())
		if _, err := a.db.Exec("INSERT INTO api_tokens(id,user_id,name,token_hash,created_at,updated_at,expires_at,scopes_json) VALUES(?,?,?,?,?,?,?,?)", id, box.UserID, id, hashToken(id), stamp, stamp, soon, jsonEncode([]string{"messages:read"})); err != nil {
			t.Fatal(err)
		}
	}
	var page struct{ Total int }
	if got := client.do("GET", path+"?expiresBefore="+cutoff.Format(time.RFC3339Nano), nil, &page); got != 200 || page.Total != 2 {
		t.Fatal(got, page)
	}
	_, _, code := loginChallengeFixture(t, a)
	req := map[string]any{"currentPassword": client.password, "twoFactorCode": code, "tokenIds": []string{"soon", "changed"}}
	revoke := func(want int) {
		t.Helper()
		var out struct{ Revoked int }
		if got := client.do("POST", path+"/revoke", req, &out); got != want || want == 200 && out.Revoked != 2 {
			t.Fatal(got, want, out)
		}
	}
	for _, bad := range []any{nil, "", false, "broken", "0001-01-01T00:00:00Z"} {
		req["expiresBefore"] = bad
		revoke(400)
	}
	req["expiresBefore"] = cutoff
	delete(req, "tokenIds")
	req["all"] = true
	revoke(400)
	delete(req, "all")
	req["tokenIds"] = []string{"soon", "changed"}
	for _, stamp := range []string{cutoff.In(time.FixedZone("east", 8*3600)).Format(time.RFC3339Nano), cutoff.Add(time.Hour).Format(time.RFC3339Nano), "invalid", soon} {
		if _, err := a.db.Exec("UPDATE api_tokens SET expires_at=? WHERE id='changed'", stamp); err != nil {
			t.Fatal(err)
		}
		if stamp == soon {
			req["inactiveBefore"] = a.now().Add(-time.Hour)
		}
		revoke(409)
		if item, err := a.apiTokenByID(t.Context(), box.UserID, "soon"); err != nil || item.Revoked {
			t.Fatal("partial revoke", err)
		}
	}
	delete(req, "inactiveBefore")
	revoke(200)
	revoke(401)
}
