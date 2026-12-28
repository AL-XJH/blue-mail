package app

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func seedAPITokenPage(tb testing.TB, a *App, user *User) {
	tb.Helper()
	_, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<2000)
 INSERT INTO api_tokens(id,user_id,name,token_hash,last_used_at,expires_at,disabled,scopes_json,created_at,updated_at)
 SELECT printf('id%04d',n),?,printf('Client-%04d',n*37%2000),'hash'||n,CASE WHEN n%3=0 THEN '2025-02-01T00:00:00Z' END,'2099-01-01T00:00:00Z',n%2,'["messages:read","aliases:read"]','2025-01-01T00:00:00Z','2025-01-01T00:00:00Z' FROM seq`, user.ID)
	if err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkAPITokenPage(b *testing.B) {
	a, counts := countedAdminApp(b)
	user := benchUser(b, a)
	seedAPITokenPage(b, a, user)
	for _, tc := range []struct{ name, query string }{
		{"name", "sortBy=name"}, {"createdAt", "sortBy=createdAt"},
		{"used", "usage=used"}, {"scope", "scope=aliases:read"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/me/api-tokens?"+tc.query+"&limit=20")
			want := `"total":2000`
			if tc.name == "used" {
				want = `"total":666`
			}
			*counts = adminSQLCounts{}
			for b.Loop() {
				w := httptest.NewRecorder()
				a.handleListAPITokens(w, req)
				if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
					b.Fatal(w.Code)
				}
			}
			b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
		})
	}
}

func TestAPITokenPageMatchesUnboundedInventory(t *testing.T) {
	a, counts := countedAdminApp(t)
	user := benchUser(t, a)
	seedAPITokenPage(t, a, user)
	type result struct {
		Items        []json.RawMessage
		Total        int
		HasMore      bool
		StatusCounts map[string]int
	}
	read := func(query string) result {
		t.Helper()
		w := httptest.NewRecorder()
		req := benchHandlerReq(t, user, "/api/me/api-tokens?"+query)
		*counts = adminSQLCounts{}
		a.handleListAPITokens(w, req)
		var out result
		if counts.reads != 1 || w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Items == nil || strings.Contains(w.Body.String(), "hash") {
			t.Fatalf("%s status=%d reads=%d", query, w.Code, counts.reads)
		}
		return out
	}
	for _, q := range []string{"sortBy=name", "sortBy=createdAt&sortOrder=asc&status=disabled", "sortBy=lastUsedAt&scope=aliases:read", "sortBy=expiresAt&status=active"} {
		all := read(q)
		if all.Total < 1000 || len(all.Items) != all.Total || !strings.Contains(string(all.Items[0]), `"scopes":["messages:read","aliases:read"]`) {
			t.Fatalf("unexpected inventory for %s", q)
		}
		for _, offset := range []int{0, 57, all.Total - 3, math.MaxInt} {
			page := read(q + "&limit=13&offset=" + strconv.Itoa(offset))
			first := min(offset, all.Total)
			end := min(first+13, all.Total)
			if !reflect.DeepEqual(page.Items, all.Items[first:end]) || page.Total != all.Total || page.HasMore != (end < all.Total) || !reflect.DeepEqual(page.StatusCounts, all.StatusCounts) {
				t.Fatalf("%s offset=%d total=%d more=%v", q, offset, page.Total, page.HasMore)
			}
		}
	}
}

func TestAPITokenUsageScopePages(t *testing.T) {
	a, counts := countedAdminApp(t)
	user := benchUser(t, a)
	stamp := "2025-02-01T00:00:00Z"
	const read = `["messages:read"]`
	for i, row := range []struct {
		used   any
		scopes string
	}{
		{nil, read}, {"", read}, {"bad", read}, {stamp, `["*"]`},
		{stamp, `["aliases:read"]`}, {stamp, read}, {stamp, "not-json"}, {stamp, read},
	} {
		id := strconv.Itoa(i)
		if _, err := a.db.Exec(`INSERT INTO api_tokens(id,user_id,name,token_hash,last_used_at,expires_at,disabled,scopes_json,created_at,updated_at) VALUES(?,?,?,?,?,'2099-01-01T00:00:00Z',0,?,?,?)`, id, user.ID, id, hashToken(id), row.used, row.scopes, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		query, ids string
		total      int
	}{
		{"usage=unused", "10", 2}, {"usage=used&offset=1&limit=1", "5", 3},
		{"lastUsedFrom=" + stamp, "753", 3}, {"usage=unused&lastUsedFrom=" + stamp, "", 0},
		{"sortOrder=asc&limit=1", "0", 6}, {"limit=1", "7", 6},
	} {
		*counts = adminSQLCounts{}
		w := httptest.NewRecorder()
		a.handleListAPITokens(w, benchHandlerReq(t, user, "/api/me/api-tokens?scope=messages:read&"+tc.query))
		var page struct {
			Items        []APIToken
			Total        int
			StatusCounts map[string]int
		}
		if w.Code != 200 || counts.reads != 1 || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Total != tc.total || page.StatusCounts["active"] != tc.total {
			t.Fatalf("%s status=%d reads=%d total=%d", tc.query, w.Code, counts.reads, page.Total)
		}
		ids := ""
		for _, item := range page.Items {
			ids += item.ID
			want := "messages:read"
			if item.ID == "3" {
				want = "*"
			}
			if len(item.Scopes) != 1 || item.Scopes[0] != want {
				t.Fatalf("wrong scopes for %s", item.ID)
			}
		}
		if ids != tc.ids {
			t.Errorf("%s got %q, want %q", tc.query, ids, tc.ids)
		}
	}
}
