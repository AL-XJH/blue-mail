package app

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func seedAdminAliasPage(tb testing.TB, a *App) {
	tb.Helper()
	if _, err := a.db.Exec(`INSERT INTO domains(id,name,dkim_selector,dkim_public_key,dkim_private_key,created_at,updated_at) VALUES('rare','rare.test','','','','',''),('busy','busy.test','','','','','');
 WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<30000)
 INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at)
 SELECT 'a'||n,CASE WHEN n>29970 THEN 'rare' ELSE 'busy' END,printf('%05d@',n)||CASE WHEN n>29970 THEN 'rare.test' ELSE 'busy.test' END,'user@example.test',n%2,'','' FROM seq`); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkAdminAliasDomainPage(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedAdminAliasPage(b, a)
	req := benchHandlerReq(b, benchUser(b, a), "/api/admin/aliases?domainId=rare&limit=20")
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleListAliases(w, req)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "29971@rare.test") {
			b.Fatal(w.Code)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestAdminAliasDomainPageIndexUpgrade(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	seedAdminAliasPage(t, a)
	ctx := t.Context()
	const drop = "DROP INDEX idx_aliases_domain_page"
	if _, err := a.db.Exec(drop); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := a.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	check := func() {
		t.Helper()
		rows, err := conn.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT id,domain_id,source,destination,enabled,created_at FROM aliases WHERE domain_id=? AND enabled=? ORDER BY source,id LIMIT ? OFFSET ?`, "rare", 1, 11, 2)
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
		joined := strings.Join(plan, " ")
		if !strings.Contains(joined, "SEARCH aliases USING INDEX idx_aliases_domain_page") || strings.Contains(joined, "TEMP B-TREE") {
			t.Fatal(joined)
		}
		t.Log(joined)
	}
	check()
	if _, err := conn.ExecContext(ctx, drop); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ensureAdminPageIndexes(ctx, conn, databaseDriverPostgres); err != nil {
			t.Fatal(err)
		}
	}
	check()
}
