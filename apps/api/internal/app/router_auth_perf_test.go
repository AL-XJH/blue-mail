package app

import (
	"net/http/httptest"
	"testing"
	"time"
)

func requestAuthFixture(tb testing.TB, a *App, userID string, bearer bool) func() (*User, error) {
	tb.Helper()
	req := httptest.NewRequest("GET", "/", nil)
	if !bearer {
		cookie, err := a.insertSession(req, a.db, userID)
		if err != nil {
			tb.Fatal(err)
		}
		req.AddCookie(cookie)
		return func() (*User, error) { return a.authenticateRequest(req) }
	}
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	token := randomToken()
	stamp := messageTimestamp(now)
	_, err := a.db.Exec(`INSERT INTO api_tokens(id,user_id,name,token_hash,last_used_at,expires_at,scopes_json,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?)`, newID("tok"), userID, "test", hashToken(token), stamp, messageTimestamp(now.Add(time.Hour)), `["messages:read"]`, stamp, stamp)
	if err != nil {
		tb.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return func() (*User, error) {
		u, scopes, err := a.authenticateAPIToken(req)
		if err == nil && (len(scopes) != 1 || !scopes["messages:read"]) {
			tb.Fatalf("unexpected scopes %v", scopes)
		}
		return u, err
	}
}

func BenchmarkRequestAuth(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedAdminTarget(b, a, 2)
	for _, tc := range []struct {
		name, userID string
		bearer       bool
	}{
		{"adminSession", benchUser(b, a).ID, false}, {"userSession", "target", false}, {"userToken", "target", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			auth := requestAuthFixture(b, a, tc.userID, tc.bearer)
			*counts = adminSQLCounts{}
			for b.Loop() {
				if _, err := auth(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
		})
	}
}

func BenchmarkRequestAuthManyGroups(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedAdminTarget(b, a, 20)
	auth := requestAuthFixture(b, a, "target", false)
	*counts = adminSQLCounts{}
	for b.Loop() {
		u, err := auth()
		if err != nil || len(u.PermissionGroups) != 20 || !userHasPermission(u, PermissionUsersView) {
			b.Fatal(u, err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestRequestAuthGroupChangesApplyImmediately(t *testing.T) {
	a, counts := countedAdminApp(t)
	seedAdminTarget(t, a, 20)
	session := requestAuthFixture(t, a, "target", false)
	token := requestAuthFixture(t, a, "target", true)
	check := func(wantView bool, limit int) {
		t.Helper()
		for _, auth := range []func() (*User, error){session, token} {
			*counts = adminSQLCounts{}
			u, err := auth()
			if err != nil {
				t.Fatal(err)
			}
			if counts.reads != 2 || len(u.PermissionGroups) != 20 || !userHasPermission(u, PermissionMailRead) || userHasPermission(u, PermissionUsersView) != wantView || u.Limits.MaxMailboxes != limit {
				t.Fatalf("user=%+v SQL=%+v", u, *counts)
			}
		}
	}
	check(true, defaultPermissionLimits().MaxMailboxes)
	// A partially decoded malformed list must not contribute even its valid first entry.
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=?,limits_json=? WHERE id='group019'",
		"[\""+PermissionUsersView+"\",false]", "{\"maxMailboxes\":0}"); err != nil {
		t.Fatal(err)
	}
	check(false, 0)
	if _, err := a.db.Exec("UPDATE permission_groups SET limits_json='' WHERE id='group019'"); err != nil {
		t.Fatal(err)
	}
	check(false, defaultPermissionLimits().MaxMailboxes)
}
