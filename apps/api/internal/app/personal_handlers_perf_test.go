package app

import "testing"

func seedInboundControls(tb testing.TB, a *App) string {
	tb.Helper()
	var box string
	if err := a.db.QueryRow("SELECT id FROM mailboxes WHERE user_id=? LIMIT 1", benchUser(tb, a).ID).Scan(&box); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO messages(id,mailbox_id,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,created_at,updated_at)
		VALUES('overview1',?,'uid1','msg1','subject','sender@example.test','[]','','','',hex(zeroblob(65536)),'','','')`, box); err != nil {
		tb.Fatal(err)
	}
	return box
}

func BenchmarkInboundControlsNoRules(b *testing.B) {
	a, counts := countedAdminApp(b)
	box := seedInboundControls(b, a)
	ctx := b.Context()
	*counts = adminSQLCounts{}
	for b.Loop() {
		a.applyInboundControls(ctx, "overview1", box, "sender@example.test", "subject")
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestInboundControlsNoApplicableRules(t *testing.T) {
	a, counts := countedAdminApp(t)
	box := seedInboundControls(t, a)
	if _, err := a.db.Exec(`INSERT INTO mail_rules(id,user_id,mailbox_id,name,action,enabled,created_at,updated_at) VALUES ('disabled',?,'','off','star',0,'',''),('other',?,'another','other','star',1,'','')`, benchUser(t, a).ID, benchUser(t, a).ID); err != nil {
		t.Fatal(err)
	}
	*counts = adminSQLCounts{}
	a.applyInboundControls(t.Context(), "overview1", box, "sender@example.test", "subject")
	if counts.reads != 2 || counts.writes != 0 {
		t.Fatalf("no applicable rules: %+v", counts)
	}
}

func TestInboundSenderPolicyScopesAndFallback(t *testing.T) {
	a, counts := countedAdminApp(t)
	box := seedInboundControls(t, a)
	user := benchUser(t, a)
	for _, entry := range []struct{ table, scope string }{{"allowed_senders", ""}, {"blocked_senders", box}} {
		if _, err := a.db.Exec("INSERT INTO "+entry.table+"(id,user_id,mailbox_id,email,created_at,updated_at) VALUES ('rule',?,?,'sender@example.test','','')", user.ID, entry.scope); err != nil {
			t.Fatal(err)
		}
	}
	check := func(wantAllowed, wantBlocked bool, reads int) {
		t.Helper()
		*counts = adminSQLCounts{}
		id, allowed, blocked := a.inboundSenderPolicy(t.Context(), box, " Sender@Example.Test ")
		if id != user.ID || allowed != wantAllowed || blocked != wantBlocked || counts.reads != reads {
			t.Fatalf("owner=%s allowed=%v blocked=%v counts=%+v", id, allowed, blocked, counts)
		}
	}
	check(true, true, 1)
	if _, err := a.db.Exec("UPDATE blocked_senders SET mailbox_id='other'"); err != nil {
		t.Fatal(err)
	}
	check(true, false, 1)
	if _, err := a.db.Exec("UPDATE blocked_senders SET mailbox_id=''; DROP TABLE allowed_senders"); err != nil {
		t.Fatal(err)
	}
	check(false, true, 4)
}
