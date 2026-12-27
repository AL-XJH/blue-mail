package app

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func seedSessionPage(tb testing.TB, a *App) *http.Request {
	tb.Helper()
	user := benchUser(tb, a)
	_, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<5000)
 INSERT INTO sessions(id,user_id,token_hash,created_at,expires_at)
 SELECT printf('ses_%04d',n),?,CASE WHEN n=1 THEN ? ELSE 'hash'||n END,
 CASE WHEN n%9=0 THEN '2025-01-01T00:45:00+01:00' ELSE printf('2025-01-01T00:%02d:00.%dZ',n%60,n%7) END,
 CASE WHEN n%5=0 THEN '2020-01-01T00:00:00Z' ELSE '2099-01-01T00:00:00Z' END FROM seq`, user.ID, hashToken("current"))
	if err != nil {
		tb.Fatal(err)
	}
	req := benchHandlerReq(tb, user, "/api/me/sessions?limit=20")
	req.AddCookie(&http.Cookie{Name: a.config().CookieName, Value: "current"})
	return req
}

func BenchmarkSessionPage(b *testing.B) {
	a, counts := countedAdminApp(b)
	req := seedSessionPage(b, a)
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleListSessions(w, req)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"total":4000`) {
			b.Fatal(w.Code)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestSessionPageMatchesFullList(t *testing.T) {
	a, counts := countedAdminApp(t)
	req := seedSessionPage(t, a)
	type result struct {
		Items   []sessionView
		Total   int
		HasMore bool
	}
	read := func(query string) result {
		t.Helper()
		req.URL.RawQuery = query
		*counts = adminSQLCounts{}
		w := httptest.NewRecorder()
		a.handleListSessions(w, req)
		var out result
		if w.Code != 200 || counts.reads != 1 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Items == nil {
			t.Fatalf("%s status=%d reads=%d", query, w.Code, counts.reads)
		}
		return out
	}
	all := read("").Items
	if len(all) != 4000 || !all[0].Current {
		t.Fatal(len(all))
	}
	for _, others := range []bool{false, true} {
		want := all[boolInt(others):]
		for _, off := range []int{0, 1, 73, len(want) - 3, math.MaxInt} {
			query := "limit=13&othersOnly=" + strconv.FormatBool(others) + "&offset=" + strconv.Itoa(off)
			got := read(query)
			first := min(off, len(want))
			end := min(first+13, len(want))
			if !reflect.DeepEqual(got.Items, want[first:end]) || got.Total != len(want) || got.HasMore != (end < len(want)) {
				t.Fatal(query, got.Total, got.HasMore)
			}
		}
	}
	if _, err := a.db.Exec("DELETE FROM sessions WHERE id='ses_0001'"); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.handleListSessions(w, req)
	if w.Code != 401 || w.Header().Get("X-BlueMail-Session") != "expired" {
		t.Fatal(w.Code)
	}
}

func seedLoginChallengeRevocation(tb testing.TB, a *App, n int) {
	tb.Helper()
	seedAdminTarget(tb, a, 0)
	_, err := a.db.Exec("WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<?) "+
		"INSERT INTO login_challenges(id,user_id,token_hash,expires_at,created_at) SELECT 'id'||n,CASE WHEN n<=3 THEN 'target' ELSE ? END,'hash'||n,'2099-01-01T00:00:00Z','' FROM seq", n, benchUser(tb, a).ID)
	if err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkSessionChallengeRevocation(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedLoginChallengeRevocation(b, a, 20000)
	*counts = adminSQLCounts{}
	for b.Loop() {
		tx, err := a.db.BeginTx(b.Context(), nil)
		if err != nil {
			b.Fatal(err)
		}
		_, canceled, err := deleteUserSessionRowsTx(b.Context(), tx, "target", "")
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			b.Fatal(rollbackErr)
		}
		if err != nil || canceled != 3 {
			b.Fatal(err, canceled)
		}
	}
	b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
}

func TestSessionChallengeRevocationIndex(t *testing.T) {
	a, _ := countedAdminApp(t)
	seedLoginChallengeRevocation(t, a, 100)
	if _, err := a.db.Exec("DROP INDEX idx_login_challenges_user"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := a.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var id, parent, unused int
	var plan string
	if err := tx.QueryRowContext(ctx, "EXPLAIN QUERY PLAN DELETE FROM login_challenges WHERE user_id=?", "target").Scan(&id, &parent, &unused, &plan); err != nil || !strings.Contains(plan, "SEARCH login_challenges") || !strings.Contains(plan, "idx_login_challenges_user") {
		t.Fatal(plan, err)
	}
	_, canceled, err := deleteUserSessionRowsTx(ctx, tx, "target", "")
	if err != nil || canceled != 3 {
		t.Fatal(canceled, err)
	}
	var total, remaining int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*),COUNT(CASE WHEN user_id='target' THEN 1 END) FROM login_challenges").Scan(&total, &remaining); err != nil || total != 97 || remaining != 0 {
		t.Fatal(total, remaining, err)
	}
}

func seedResetOAuthStates(tb testing.TB, a *App) {
	tb.Helper()
	seedAdminTarget(tb, a, 0)
	_, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<30000)
 INSERT INTO oauth_login_states(token_hash,purpose,user_id,expires_at,created_at)
 SELECT 'state'||n,CASE WHEN n<=4 THEN 'link' ELSE 'login' END,
 CASE WHEN n<=3 THEN 'target' WHEN n=4 THEN ? ELSE NULL END,'2099-01-01T00:00:00Z','' FROM seq`, benchUser(tb, a).ID)
	if err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkAdminResetOAuthStates(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedResetOAuthStates(b, a)
	stamp := messageTimestamp(a.now())
	*counts = adminSQLCounts{}
	for b.Loop() {
		tx, err := a.db.BeginTx(b.Context(), nil)
		if err != nil {
			b.Fatal(err)
		}
		err = a.containUserAfterAdminResetTx(b.Context(), tx, "target", stamp)
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			b.Fatal(rollbackErr)
		}
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
}

func TestAdminResetOAuthStateIndex(t *testing.T) {
	a, _ := countedAdminApp(t)
	seedResetOAuthStates(t, a)
	if _, err := a.db.Exec("DROP INDEX idx_oauth_login_states_user"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for range 2 {
		if err := a.migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var id, parent, unused int
	var plan string
	if err := tx.QueryRowContext(ctx, "EXPLAIN QUERY PLAN DELETE FROM oauth_login_states WHERE user_id=?", "target").Scan(&id, &parent, &unused, &plan); err != nil || !strings.Contains(plan, "SEARCH oauth_login_states") || !strings.Contains(plan, "idx_oauth_login_states_user") {
		t.Fatal(plan, err)
	}
	t.Log(plan)
	if err := a.containUserAfterAdminResetTx(ctx, tx, "target", messageTimestamp(a.now())); err != nil {
		t.Fatal(err)
	}
	var anonymous, other, target int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*)-COUNT(user_id),COUNT(user_id),COUNT(CASE WHEN user_id='target' THEN 1 END) FROM oauth_login_states").Scan(&anonymous, &other, &target); err != nil || anonymous != 29996 || other != 1 || target != 0 {
		t.Fatal(anonymous, other, target, err)
	}
}
