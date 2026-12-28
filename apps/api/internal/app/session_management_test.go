package app

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSessionListUsesUserTimeIndex(t *testing.T) {
	a := newTestApp(t)
	rows, err := a.db.Query(`EXPLAIN QUERY PLAN SELECT id,created_at,expires_at,CASE WHEN token_hash=? THEN 1 ELSE 0 END AS is_current
		FROM sessions WHERE user_id=? ORDER BY created_at DESC,id DESC`, "token-hash", "user-id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, "\n")
	if !strings.Contains(joined, "idx_sessions_user_created_id") || strings.Contains(joined, "USE TEMP B-TREE") {
		t.Fatalf("session list does not use ordered user index: %v", plan)
	}
}

func TestSessionManagementScopesAndRevocation(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/sessions"
	id := mustAdminUserID(t, a)
	seedAdminTarget(t, a, 1)
	issue := func(userID string) *testClient {
		t.Helper()
		cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, userID)
		if err != nil {
			t.Fatal(err)
		}
		return &testClient{t: t, server: client.server, cookie: cookie}
	}
	other, foreign := issue(id), issue("target")
	now := time.Now().UTC().Truncate(time.Second).Add(time.Millisecond)
	a.setNow(func() time.Time { return now })
	for _, expiry := range []string{now.Truncate(time.Second).Format(time.RFC3339Nano), messageTimestamp(now), "invalid"} {
		expired := issue(id)
		if _, err := a.db.Exec("UPDATE sessions SET expires_at=? WHERE token_hash=?", expiry, hashToken(expired.cookie.Value)); err != nil {
			t.Fatal(err)
		}
	}
	var list struct{ Items []sessionView }
	if status := client.do("GET", path, nil, &list); status != 200 || len(list.Items) != 2 || !list.Items[0].Current || list.Items[1].Current || list.Items[1].CreatedAt.IsZero() || !list.Items[1].ExpiresAt.After(now) {
		t.Fatalf("list=%+v status=%d", list, status)
	}
	req := httptest.NewRequest("GET", path, nil)
	req.AddCookie(client.cookie)
	w := httptest.NewRecorder()
	a.Router().ServeHTTP(w, req)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), other.cookie.Value) || strings.Contains(w.Body.String(), hashToken(client.cookie.Value)) {
		t.Fatal("unsafe session response")
	}
	var target struct{ Items []sessionView }
	if status := foreign.do("GET", path, nil, &target); status != 200 || len(target.Items) != 1 {
		t.Fatal(status)
	}
	anonymous := &testClient{t: t, server: client.server, bearer: "invalid"}
	if status := anonymous.do("GET", path, nil, nil); status != 401 {
		t.Fatal(status)
	}
	revoke := func(body map[string]any, want int) {
		t.Helper()
		if status := client.do("POST", path+"/revoke", body, nil); status != want {
			t.Fatalf("revoke status=%d want=%d", status, want)
		}
	}
	revoke(map[string]any{}, 400)
	revoke(map[string]any{"sessionId": nil, "allOthers": true, "currentPassword": client.password}, 400)
	revoke(map[string]any{"sessionIds": nil, "allOthers": true, "currentPassword": client.password}, 400)
	revoke(map[string]any{"sessionId": list.Items[1].ID, "allOthers": true}, 400)
	revoke(map[string]any{"sessionId": list.Items[1].ID, "currentPassword": "wrong"}, 401)
	for _, item := range []sessionView{list.Items[0], target.Items[0]} {
		revoke(map[string]any{"sessionId": item.ID, "currentPassword": a.config().AdminPassword}, 404)
	}
	if status := other.do("GET", "/api/me", nil, nil); status != 200 {
		t.Fatal(status)
	}
	revoke(map[string]any{"sessionId": list.Items[1].ID, "currentPassword": a.config().AdminPassword}, 200)
	if status := other.do("GET", "/api/me", nil, nil); status != 401 {
		t.Fatal(status)
	}
	for _, c := range []*testClient{client, foreign} {
		if status := c.do("GET", "/api/me", nil, nil); status != 200 {
			t.Fatal(status)
		}
	}
}

func TestRevokeOtherSessionsRollsBackWithChallengeAndTOTP(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	other := &testClient{t: t, server: client.server}
	if code := other.do("POST", "/api/auth/login", map[string]string{"email": a.config().AdminEmail, "password": a.config().AdminPassword}, nil); code != 200 {
		t.Fatal(code)
	}
	_, challenge, code := loginChallengeFixture(t, a)
	payload := map[string]any{"allOthers": true, "currentPassword": a.config().AdminPassword}
	revoke := func(want int) {
		t.Helper()
		if status := client.do("POST", "/api/me/sessions/revoke", payload, nil); status != want {
			t.Fatalf("status=%d want=%d", status, want)
		}
	}
	revoke(401)
	payload["twoFactorCode"] = code
	// Each failed attempt must restore both logins, the pending challenge
	// and the TOTP counter, so the same code can be retried below.
	for _, failure := range []string{
		"BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT,'synthetic'); END",
		"BEFORE DELETE ON sessions BEGIN SELECT RAISE(IGNORE); END",
		"BEFORE DELETE ON login_challenges BEGIN SELECT RAISE(IGNORE); END",
		"AFTER DELETE ON sessions BEGIN DELETE FROM sessions WHERE user_id=OLD.user_id; END",
	} {
		if _, err := a.db.Exec("CREATE TRIGGER fail_revoke " + failure); err != nil {
			t.Fatal(err)
		}
		revoke(500)
		if _, err := a.loginChallengeByToken(t.Context(), challenge); err != nil {
			t.Fatal(err)
		}
		for _, session := range []*testClient{client, other} {
			if status := session.do("GET", "/api/me", nil, nil); status != 200 {
				t.Fatalf("session changed on rollback: %d", status)
			}
		}
		if _, err := a.db.Exec("DROP TRIGGER fail_revoke"); err != nil {
			t.Fatal(err)
		}
	}
	var result struct {
		OK                                 bool
		DeletedSessions, DeletedChallenges int
	}
	if status := client.do("POST", "/api/me/sessions/revoke", payload, &result); status != 200 || !result.OK || result.DeletedSessions != 1 || result.DeletedChallenges != 1 {
		t.Fatal(status, result)
	}
	if _, err := a.loginChallengeByToken(t.Context(), challenge); err != errLoginChallengeInvalid {
		t.Fatal("pending challenge survived", err)
	}
	if status := other.do("GET", "/api/me", nil, nil); status != 401 {
		t.Fatal(status)
	}
	if status := client.do("GET", "/api/me", nil, nil); status != 200 {
		t.Fatal(status)
	}
	revoke(401)
}

func TestSessionManagementSelectedRevocationIsAtomic(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	owner := mustAdminUserID(t, a)
	seedAdminTarget(t, a, 1)
	issue := func(user string) (*testClient, string) {
		t.Helper()
		cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, user)
		if err != nil {
			t.Fatal(err)
		}
		var id string
		if err := a.db.QueryRow("SELECT id FROM sessions WHERE token_hash=?", hashToken(cookie.Value)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return &testClient{t: t, server: admin.server, cookie: cookie}, id
	}
	one, first := issue(owner)
	two, second := issue(owner)
	other, _ := issue(owner)
	foreign, foreignID := issue("target")
	var list struct{ Items []sessionView }
	if got := admin.do("GET", "/api/me/sessions", nil, &list); got != 200 || len(list.Items) != 4 || !list.Items[0].Current {
		t.Fatal(got)
	}
	_, challenge, totp := loginChallengeFixture(t, a)
	req := map[string]any{"currentPassword": admin.password}
	revoke := func(ids []string, want int) {
		t.Helper()
		req["sessionIds"] = ids
		if got := admin.do("POST", "/api/me/sessions/revoke", req, nil); got != want {
			t.Fatalf("selected revocation %d want %d", got, want)
		}
	}
	selected := []string{first, second}
	for _, ids := range [][]string{{}, {first, ""}, {first, first}, make([]string, 101)} {
		revoke(ids, 400)
	}
	req["sessionId"] = first
	revoke(selected, 400)
	delete(req, "sessionId")
	req["allOthers"] = true
	revoke(selected, 400)
	revoke(nil, 400)
	delete(req, "allOthers")
	revoke(selected, 401)
	req["twoFactorCode"] = totp
	for _, bad := range []string{foreignID, list.Items[0].ID, "missing"} {
		revoke([]string{first, bad}, 404)
	}
	if got := one.do("GET", "/api/me", nil, nil); got != 200 {
		t.Fatal("partial revocation", got)
	}
	req["sessionIds"] = selected
	var result struct {
		OK                                 bool
		DeletedSessions, DeletedChallenges int
	}
	if status := admin.do("POST", "/api/me/sessions/revoke", req, &result); status != 200 || !result.OK || result.DeletedSessions != 2 || result.DeletedChallenges != 0 {
		t.Fatal(status, result)
	}
	for c, want := range map[*testClient]int{admin: 200, one: 401, two: 401, other: 200, foreign: 200} {
		if got := c.do("GET", "/api/me", nil, nil); got != want {
			t.Fatalf("session %d want %d", got, want)
		}
	}
	if _, err := a.loginChallengeByToken(t.Context(), challenge); err != nil {
		t.Fatal("targeted revocation cancelled an unrelated challenge", err)
	}
}

func TestSessionListPinsCurrentAndKeepsOtherLoginsNewestFirst(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	userID := mustAdminUserID(t, a)
	base := a.now().UTC().Truncate(time.Second)
	if _, err := a.db.Exec("UPDATE sessions SET created_at=? WHERE user_id=?", messageTimestamp(base.Add(-time.Hour)), userID); err != nil {
		t.Fatal(err)
	}
	for id, created := range map[string]string{
		"older":   base.Format(time.RFC3339Nano),
		"middle":  base.Add(100 * time.Millisecond).Format(time.RFC3339Nano),
		"newer-a": messageTimestamp(base.Add(120 * time.Millisecond)),
		"newer-b": base.Add(120 * time.Millisecond).Format(time.RFC3339Nano),
		"latest":  base.Add(time.Minute).In(time.FixedZone("west", -8*3600)).Format(time.RFC3339Nano),
	} {
		if _, err := a.db.Exec("INSERT INTO sessions(id,user_id,token_hash,expires_at,created_at) VALUES(?,?,?,?,?)", id, userID, hashToken(id), messageTimestamp(base.Add(time.Hour)), created); err != nil {
			t.Fatal(err)
		}
	}
	var page struct{ Items []sessionView }
	if code := client.do("GET", "/api/me/sessions", nil, &page); code != 200 || len(page.Items) != 6 || !page.Items[0].Current {
		t.Fatalf("status=%d sessions=%+v", code, page.Items)
	}
	for i, want := range []string{"latest", "newer-b", "newer-a", "middle", "older"} {
		if got := page.Items[i+1].ID; got != want {
			t.Fatalf("session %d got %s want %s", i+1, got, want)
		}
	}
}

func TestSessionListPagesAndOthersOnly(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	owner := mustAdminUserID(t, a)
	const path = "/api/me/sessions"
	check := func(query string, total int, more bool, ids ...string) {
		t.Helper()
		var page struct {
			Items   []sessionView
			Total   int
			HasMore bool
		}
		if code := client.do("GET", path+query, nil, &page); code != 200 || page.Items == nil || len(page.Items) != len(ids) || page.Total != total || page.HasMore != more {
			t.Fatalf("%s code=%d page=%+v", query, code, page)
		}
		for i, id := range ids {
			if item := page.Items[i]; item.Current != (id == "current") || !item.Current && item.ID != id {
				t.Fatalf("%s item=%+v want=%s", query, item, id)
			}
		}
	}
	check("?othersOnly=true", 0, false)
	seedAdminTarget(t, a, 1)
	if _, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, "target"); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	for _, id := range []string{"a", "b", "c", "expired"} {
		expires := now.Add(time.Hour)
		if id == "expired" {
			expires = now.Add(-time.Hour)
		}
		if _, err := a.db.Exec("INSERT INTO sessions(id,user_id,token_hash,expires_at,created_at) VALUES(?,?,?,?,?)", id, owner, hashToken(id), messageTimestamp(expires), messageTimestamp(now)); err != nil {
			t.Fatal(err)
		}
	}
	check("", 4, false, "current", "c", "b", "a")
	check("?limit=2&othersOnly=false", 4, true, "current", "c")
	check("?limit=2&offset=2", 4, false, "b", "a")
	check("?othersOnly=true&limit=2", 3, true, "c", "b")
	check("?othersOnly=true&limit=2&offset=2", 3, false, "a")
	check("?offset=1", 4, false, "c", "b", "a")
	check("?limit=100&offset=2147483647", 4, false)
	for _, q := range []string{"limit=", "limit=0", "limit=101", "limit=2&limit=2", "offset=-1", "offset=3.5", "offset=1&offset=2", "offset=999999999999999999999999", "othersOnly=yes", "othersOnly=true&othersOnly=false", "othersOnly=%zz"} {
		if code := client.do("GET", path+"?"+q, nil, nil); code != 400 {
			t.Fatalf("%s code=%d", q, code)
		}
	}
}

func TestSessionListTimeFiltersAndSort(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	owner := mustAdminUserID(t, a)
	base := a.now().UTC().Truncate(time.Second)
	stamp := func(d time.Duration) string { return base.Add(d).Format(time.RFC3339Nano) }
	if _, err := a.db.Exec("UPDATE sessions SET created_at=?,expires_at=? WHERE user_id=?", stamp(0), stamp(8*time.Hour), owner); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, created, expires string }{
		{"a", stamp(-time.Hour), stamp(2 * time.Hour)},
		{"b", stamp(-2 * time.Hour), base.Add(2 * time.Hour).In(time.FixedZone("west", -8*3600)).Format(time.RFC3339Nano)},
		{"c", stamp(-3 * time.Hour), stamp(time.Hour)},
		{"expired", stamp(-4 * time.Hour), stamp(-time.Second)},
	} {
		if _, err := a.db.Exec("INSERT INTO sessions(id,user_id,token_hash,expires_at,created_at) VALUES(?,?,?,?,?)", row.id, owner, hashToken(row.id), row.expires, row.created); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/me/sessions?"
	check := func(q string, total int, more bool, ids ...string) {
		t.Helper()
		var page struct {
			Items   []sessionView
			Total   int
			HasMore bool
		}
		if status := client.do("GET", path+q, nil, &page); status != 200 || page.Total != total || page.HasMore != more || page.Items == nil || len(page.Items) != len(ids) {
			t.Fatalf("%s status=%d page=%+v", q, status, page)
		}
		for i, item := range page.Items {
			if item.Current != (ids[i] == "current") || !item.Current && item.ID != ids[i] {
				t.Fatalf("%s item %d got %+v want %s", q, i, item, ids[i])
			}
		}
	}
	const byExpiry = "sortBy=expiresAt&sortOrder=asc"
	check(byExpiry, 4, false, "current", "c", "a", "b")
	check("sortBy=expiresAt&othersOnly=true", 3, false, "b", "a", "c")
	check("sortBy=createdAt&sortOrder=asc", 4, false, "current", "c", "b", "a")
	check("createdBefore="+stamp(-time.Hour), 2, false, "b", "c")
	check("expiresBefore="+stamp(2*time.Hour), 1, false, "c")
	check("expiresBefore="+stamp(time.Hour), 0, false)
	cutoff := base.Add(3 * time.Hour).In(time.FixedZone("east", 3600)).Format(time.RFC3339Nano)
	query := byExpiry + "&createdBefore=" + stamp(0) + "&expiresBefore=" + strings.ReplaceAll(cutoff, "+", "%2B") + "&limit=2"
	check(query, 3, true, "c", "a")
	check(query+"&offset=2", 3, false, "b")
	for _, bad := range []string{"sortBy=invalid", "sortBy=createdAt&sortBy=expiresAt", "sortOrder=up", "sortOrder=asc&sortOrder=asc", "createdBefore=", "createdBefore=2026-01-01", "expiresBefore=bad", "expiresBefore=" + stamp(0) + "&expiresBefore=" + stamp(0)} {
		if status := client.do("GET", path+bad, nil, nil); status != 400 {
			t.Fatal(bad, status)
		}
	}
}

func TestSessionListTimeRangesAndOtherCount(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	owner := mustAdminUserID(t, a)
	base := a.now().UTC().Truncate(time.Second)
	stamp := func(d time.Duration) string { return base.Add(d).Format(time.RFC3339Nano) }
	if _, err := a.db.Exec("UPDATE sessions SET created_at=?,expires_at=? WHERE user_id=?", stamp(0), stamp(24*time.Hour), owner); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, created, expires string }{
		{"a", stamp(-time.Hour), stamp(2 * time.Hour)},
		{"b", stamp(-2 * time.Hour), stamp(time.Hour)},
		{"c", stamp(-2*time.Hour - time.Nanosecond), stamp(time.Hour - time.Nanosecond)},
		{"unknown", "unavailable", stamp(time.Hour)},
		{"expired", stamp(-time.Hour), stamp(-time.Second)},
	} {
		if _, err := a.db.Exec("INSERT INTO sessions(id,user_id,token_hash,created_at,expires_at) VALUES(?,?,?,?,?)", row.id, owner, hashToken(row.id), row.created, row.expires); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/me/sessions?"
	east := strings.ReplaceAll(base.Add(-2*time.Hour).In(time.FixedZone("east", 8*3600)).Format(time.RFC3339Nano), "+", "%2B")
	check := func(query string, total int, more bool, ids ...string) {
		t.Helper()
		var result struct {
			Items                    []sessionView
			Total, OtherSessionCount int
			HasMore                  bool
		}
		if code := client.do("GET", path+query, nil, &result); code != 200 || result.Total != total || result.OtherSessionCount != 4 || result.HasMore != more || len(result.Items) != len(ids) {
			t.Fatalf("%s status=%d result=%+v", query, code, result)
		}
		for i, item := range result.Items {
			if item.Current != (ids[i] == "current") || !item.Current && item.ID != ids[i] {
				t.Fatalf("%s item=%v want=%s", query, item, ids[i])
			}
		}
	}
	check("createdFrom="+east+"&createdBefore="+stamp(-time.Hour), 1, false, "b")
	check("expiresFrom="+stamp(time.Hour)+"&expiresBefore="+stamp(2*time.Hour), 2, false, "b", "unknown")
	check("createdFrom="+east+"&expiresFrom="+stamp(time.Hour)+"&limit=1", 3, true, "current")
	check("createdFrom="+east+"&expiresFrom="+stamp(time.Hour)+"&othersOnly=true&limit=1&offset=1", 2, false, "b")
	check("expiresFrom="+stamp(25*time.Hour), 0, false)
	for _, q := range []string{"createdFrom=", "expiresFrom=bad", "createdFrom=" + east + "&createdFrom=" + east, "expiresFrom=" + stamp(time.Hour) + "&expiresBefore=" + stamp(time.Hour), "createdFrom=" + stamp(0) + "&createdBefore=" + east} {
		if code := client.do("GET", path+q, nil, nil); code != 400 {
			t.Fatal(q, code)
		}
	}
}

func TestSessionSummaryPendingChallenges(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	owner, challenge, _ := loginChallengeFixture(t, a)
	seedAdminTarget(t, a, 1)
	now := a.now()
	if _, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, owner); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id, user, expiry string
		attempts         int
	}{
		{"pending-id", owner, now.Add(time.Minute).In(time.FixedZone("west", -8*3600)).Format(time.RFC3339Nano), loginChallengeMaxAttempts - 1},
		{"expired-id", owner, messageTimestamp(now), 0},
		{"malformed-id", owner, "invalid", 0},
		{"spent-id", owner, messageTimestamp(now.Add(time.Hour)), loginChallengeMaxAttempts},
		{"foreign-id", "target", messageTimestamp(now.Add(time.Hour)), 0},
	} {
		if _, err := a.db.Exec("INSERT INTO login_challenges(id,user_id,token_hash,created_at,expires_at,attempts) VALUES(?,?,?,?,?,?)", row.id, row.user, hashToken(row.id), messageTimestamp(now.Add(-time.Minute)), row.expiry, row.attempts); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/me/sessions?"
	var page struct {
		Items   []sessionView
		Total   int
		Summary *sessionSummary
	}
	if code := client.do("GET", path+"includeSummary=true&othersOnly=true&offset=1&limit=1", nil, &page); code != 200 || len(page.Items) != 0 || page.Total != 1 || page.Summary == nil {
		t.Fatal(code, page)
	}
	s := page.Summary
	if s.ActiveSessions != 2 || s.OtherSessions != 1 || !s.CurrentExpiresAt.After(now) || s.PendingChallenges != 2 || !s.LatestChallengeAt.Equal(now) || !s.NextChallengeExpiresAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("summary=%+v", s)
	}
	for _, q := range []string{"includeSummary=", "includeSummary=yes", "includeSummary=true&includeSummary=false"} {
		if code := client.do("GET", path+q, nil, nil); code != 400 {
			t.Fatal(q, code)
		}
	}
	for _, q := range []string{"includeSummary=true", "includeSummary=false", ""} {
		req := httptest.NewRequest("GET", path+q, nil)
		req.AddCookie(client.cookie)
		w := httptest.NewRecorder()
		a.Router().ServeHTTP(w, req)
		body := w.Body.String()
		if w.Code != 200 || strings.Contains(body, "summary") != (q == "includeSummary=true") || strings.Contains(body, challenge) || strings.Contains(body, hashToken(challenge)) || strings.Contains(body, "pending-id") || strings.Contains(body, "attempts") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("unexpected session response", q, w.Code)
		}
	}
}

func TestRevokePendingChallengesOnly(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	owner, challenge, code := loginChallengeFixture(t, a)
	seedAdminTarget(t, a, 1)
	foreign, err := a.createLoginChallenge(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	extra, err := a.createLoginChallenge(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	otherCookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, owner)
	if err != nil {
		t.Fatal(err)
	}
	other := &testClient{t: t, server: admin.server, cookie: otherCookie}
	payload := map[string]any{"challengesOnly": true, "currentPassword": admin.password}
	cancel := func(want int) {
		t.Helper()
		var out struct {
			OK                                 bool
			DeletedSessions, DeletedChallenges int
		}
		if got := admin.do("POST", "/api/me/sessions/revoke", payload, &out); got != want || want == 200 && (!out.OK || out.DeletedSessions != 0 || out.DeletedChallenges != 2) {
			t.Fatalf("got=%d want=%d out=%+v", got, want, out)
		}
	}
	for k, v := range map[string]any{"sessionId": "one", "sessionIds": []string{"two"}, "allOthers": true} {
		payload[k] = v
		cancel(400)
		delete(payload, k)
	}
	cancel(401)
	payload["twoFactorCode"] = code
	payload["currentPassword"] = "incorrect"
	cancel(401)
	payload["currentPassword"] = admin.password
	if _, err := a.db.Exec("CREATE TRIGGER block_pending BEFORE DELETE ON login_challenges BEGIN SELECT RAISE(ABORT,'test rollback'); END"); err != nil {
		t.Fatal(err)
	}
	cancel(500)
	if _, err := a.loginChallengeByToken(t.Context(), challenge); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_pending"); err != nil {
		t.Fatal(err)
	}
	cancel(200)
	for _, token := range []string{challenge, extra} {
		if _, err := a.loginChallengeByToken(t.Context(), token); err != errLoginChallengeInvalid {
			t.Fatal("pending challenge remained", err)
		}
	}
	if _, err := a.loginChallengeByToken(t.Context(), foreign); err != nil {
		t.Fatal("foreign challenge removed", err)
	}
	for _, client := range []*testClient{admin, other} {
		var out struct{ Summary sessionSummary }
		if result := client.do("GET", "/api/me/sessions?includeSummary=true", nil, &out); result != 200 || out.Summary.ActiveSessions != 2 || out.Summary.PendingChallenges != 0 || !out.Summary.LatestChallengeAt.IsZero() {
			t.Fatal(result, out)
		}
	}
	cancel(401)
}
