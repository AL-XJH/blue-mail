package app

import (
	"errors"
	"strings"
	"testing"
)

func seedCollectionGuards(tb testing.TB, a *App, n int) string {
	tb.Helper()
	var target, address string
	if err := a.db.QueryRow("SELECT id,address FROM mailboxes ORDER BY id LIMIT 1").Scan(&target, &address); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?) INSERT INTO domains(id,name,dkim_selector,dkim_public_key,dkim_private_key,created_at,updated_at) SELECT 'guard-'||i,'guard-'||i||'.test','','','','','' FROM seq", n); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO domain_collections(domain_id,target_mailbox_id,updated_at) SELECT id,?,'' FROM domains WHERE id LIKE 'guard-%'", target); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at) SELECT 'unused',user_id,domain_id,'unused','unused@guard.test','','','','' FROM mailboxes WHERE id=?", target); err != nil {
		tb.Fatal(err)
	}
	return address
}

func BenchmarkDomainCollectionGuards(b *testing.B) {
	a, counts := countedAdminApp(b)
	address := seedCollectionGuards(b, a, 10000)
	b.Run("unreferenced-mailbox", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			if err := a.collectionTargetInUse(b.Context(), "mailbox", "unused"); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	})
	b.Run("shared-target-alias", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			if err := a.collectionAliasAllowed(b.Context(), address, "elsewhere@guard.test", true); !errors.Is(err, errCollectionAlias) {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	})
}

func TestDomainCollectionTargetIndex(t *testing.T) {
	a, _ := countedAdminApp(t)
	address := seedCollectionGuards(t, a, 128)
	ctx := t.Context()
	if _, err := a.db.Exec("DROP INDEX idx_domain_collections_target"); err != nil {
		t.Fatal(err)
	}
	if err := a.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := a.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+collectionAliasTargetSQL, address)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plans []string
	for rows.Next() {
		var id, parent, unused int
		var plan string
		if err := rows.Scan(&id, &parent, &unused, &plan); err != nil {
			t.Fatal(err)
		}
		plans = append(plans, plan)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Log(plans)
	if !strings.Contains(strings.Join(plans, " "), "idx_domain_collections_target") {
		t.Fatal("collection target lookup missing index")
	}
	if err := a.collectionAliasAllowed(ctx, address, "other@guard.test", true); !errors.Is(err, errCollectionAlias) {
		t.Fatal("allowed referenced address", err)
	}
	if err := a.collectionAliasAllowed(ctx, "unused@guard.test", address, true); err != nil {
		t.Fatal(err)
	}
	if err := a.collectionAliasAllowed(ctx, address, address, true); err != nil {
		t.Fatal(err)
	}
	if err := a.collectionAliasAllowed(ctx, address, "other@guard.test", false); err != nil {
		t.Fatal(err)
	}
}
