package app

import "testing"

func TestAdminRemainsChecksProposedState(t *testing.T) {
	a, _ := countedAdminApp(t)
	ctx := t.Context()
	admin := benchUser(t, a)
	seedAdminTarget(t, a, 0)
	if _, err := a.db.Exec("UPDATE users SET role='admin',disabled=1 WHERE id='target'"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, role     string
		disabled, ok bool
	}{
		{admin.ID, "admin", false, true}, {admin.ID, "user", false, false}, {admin.ID, "admin", true, false},
		{"target", "user", true, true},
	} {
		if err := a.ensureAdminRemains(ctx, tc.id, tc.role, tc.disabled); (err == nil) != tc.ok {
			t.Fatalf("state %+v: %v", tc, err)
		}
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE users SET disabled=1"); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureAdminRemainsWith(ctx, tx, "missing", "admin", false); err == nil {
		t.Fatal("missing target counted as active admin")
	}
	if err := a.ensureAdminRemainsWith(ctx, tx, "target", "admin", false); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureAdminRemainsWith(ctx, tx, "target", "user", false); err == nil {
		t.Fatal("ignored disabled admin in transaction")
	}
}

func BenchmarkAdminRemains(b *testing.B) {
	a, counts := countedAdminApp(b)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<10000)
		INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
		SELECT 'user'||i,'user'||i||'@example.test','','user','unused','','' FROM seq`); err != nil {
		b.Fatal(err)
	}
	*counts = adminSQLCounts{}
	for b.Loop() {
		if err := a.ensureAdminRemains(b.Context(), "user9999", "user", false); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "queries/op")
}
