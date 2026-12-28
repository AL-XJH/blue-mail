package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func seedApplyDomains(tb testing.TB, a *App, n int) []string {
	tb.Helper()
	if _, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<?)
 INSERT INTO domains(id,name,status,dkim_selector,dkim_public_key,dkim_private_key,created_at,updated_at)
 SELECT 'apply'||n, 'apply'||n||'.example.test', 'active','mail','','','','' FROM seq`, n); err != nil {
		tb.Fatal(err)
	}
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("apply%d", n-i)
	}
	a.updateConfig(func(c *Config) { c.UserMailboxApplyEnabled = true; c.UserMailboxDomainIDs = strings.Join(ids, ",") })
	return ids
}

func BenchmarkMailboxApplyOptions(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedApplyDomains(b, a, 100)
	r := httptest.NewRequest("GET", "/", nil)
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleMailboxApplyOptions(w, r)
		if w.Code != 200 {
			b.Fatal(w.Code)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestMailboxApplyOptionsBatches(t *testing.T) {
	a, counts := countedAdminApp(t)
	ids := seedApplyDomains(t, a, 501)
	if _, err := a.db.Exec("UPDATE domains SET status='disabled' WHERE id='apply2'"); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(c *Config) { c.UserMailboxDomainIDs = " , missing, " + c.UserMailboxDomainIDs + ", apply501 " })
	check := func(enabled bool, wantReads int, want []string) {
		t.Helper()
		*counts = adminSQLCounts{}
		w := httptest.NewRecorder()
		a.handleMailboxApplyOptions(w, httptest.NewRequest("GET", "/", nil))
		var got MailboxApplyOptions
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Enabled != enabled || got.Domains == nil || len(got.Domains) != len(want) || counts.reads != wantReads {
			t.Fatalf("status=%d enabled=%t domains=%d SQL=%+v", w.Code, got.Enabled, len(got.Domains), *counts)
		}
		for i, id := range want {
			d := got.Domains[i]
			if d.ID != id || d.Name != id+".example.test" || d.Status != "active" || d.DKIMSelector != "mail" {
				t.Fatalf("unexpected domain at position %d: %q", i, d.ID)
			}
		}
	}
	check(true, 2, append(ids[:499:499], "apply1"))
	a.updateConfig(func(c *Config) { c.UserMailboxApplyEnabled = false })
	check(false, 0, nil)
	a.updateConfig(func(c *Config) { c.UserMailboxApplyEnabled = true; c.UserMailboxDomainIDs = " , " })
	check(true, 0, nil)
}
