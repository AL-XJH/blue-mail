package app

import "testing"

func seedSubjectRule(tb testing.TB, a *App) (string, string, MailRule) {
	tb.Helper()
	box := seedInboundControls(tb, a)
	userID := benchUser(tb, a).ID
	rule := MailRule{SubjectContains: "unmatched", Actions: []MailRuleAction{{Type: "star"}}}
	if _, err := a.db.Exec(`INSERT INTO mail_rules(id,user_id,mailbox_id,name,action,subject_contains,created_at,updated_at) VALUES('subject',?,?,'subject','star',?,'','')`, userID, box, rule.SubjectContains); err != nil {
		tb.Fatal(err)
	}
	return userID, box, rule
}

func BenchmarkInboundSubjectRule(b *testing.B) {
	a, counts := countedAdminApp(b)
	_, box, _ := seedSubjectRule(b, a)
	*counts = adminSQLCounts{}
	for b.Loop() {
		a.applyInboundControls(b.Context(), "overview1", box, "sender@example.test", "subject")
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

// A nonmatching rule isolates the scan cost from Maildir flag writes.
func BenchmarkExistingSubjectRule(b *testing.B) {
	a, counts := countedAdminApp(b)
	userID, box, rule := seedSubjectRule(b, a)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(2) UNION ALL SELECT n+1 FROM seq WHERE n<401)
	INSERT INTO messages(id,mailbox_id,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,created_at,updated_at)
	SELECT 'overview'||n,?,'uid'||n,'msg'||n,'subject','sender@example.test','["Person <person@example.test>"]','','','',hex(zeroblob(8192)),'','','' FROM seq`, box); err != nil {
		b.Fatal(err)
	}
	*counts = adminSQLCounts{}
	for b.Loop() {
		applied, failed, err := a.applyRuleToExistingMessages(b.Context(), userID, box, rule)
		if err != nil || applied != 0 || failed != 0 {
			b.Fatal(applied, failed, err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestSubjectRuleReads(t *testing.T) {
	a, counts := countedAdminApp(t)
	userID, box, rule := seedSubjectRule(t, a)
	*counts = adminSQLCounts{}
	a.applyInboundControls(t.Context(), "overview1", box, "sender@example.test", "subject")
	if counts.reads != 3 || counts.writes != 0 {
		t.Fatalf("inbound: %+v", counts)
	}
	*counts = adminSQLCounts{}
	applied, failed, err := a.applyRuleToExistingMessages(t.Context(), userID, box, rule)
	if applied != 0 || failed != 0 || err != nil || counts.reads != 2 || counts.writes != 0 {
		t.Fatal(applied, failed, err, *counts)
	}
	msg, ok := a.ruleMessageByID(t.Context(), "overview1", rule)
	if !ok || msg.BodyText != "" || msg.Subject != "subject" {
		t.Fatal("wrong fields for subject-only rule")
	}
}

func TestRuleNestedMessageFields(t *testing.T) {
	a, counts := countedAdminApp(t)
	userID, box, subject := seedSubjectRule(t, a)
	ctx := t.Context()
	if _, err := a.db.Exec(`UPDATE messages SET to_addrs='["Person <person@example.test>"]',cc_addrs='["copy@example.test"]',body_text='',snippet='excerpt' WHERE id='overview1';
	INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES('a','overview1','note.pdf','application/pdf',1,'','')`); err != nil {
		t.Fatal(err)
	}
	rule := MailRule{Actions: subject.Actions, Conditions: []MailRuleCondition{{MatchMode: "all", Conditions: []MailRuleCondition{
		{Field: "to", Operator: "equals", Value: "person@example.test"},
		{Field: "cc", Operator: "contains", Value: "copy@"},
		{Field: "body", Operator: "equals", Value: "excerpt"},
		{Field: "attachment", Operator: "equals", Value: "application/pdf"},
	}}}}
	*counts = adminSQLCounts{}
	msg, ok := a.ruleMessageByID(ctx, "overview1", subject, rule)
	if !ok || !ruleMatches(rule, msg) || counts.reads != 2 {
		t.Fatal("inbound rule missed nested fields", *counts)
	}
	batch, err := a.matchingRuleMessagesByIDs(ctx, []string{"overview1"}, rule)
	if err != nil || len(batch) != 1 || batch[0].ID != "overview1" || counts.reads != 4 {
		t.Fatal("batch missed nested fields", err, *counts)
	}
	// A missing attachment lookup must never turn a negative condition true.
	if _, err := a.db.Exec("DROP TABLE attachments"); err != nil {
		t.Fatal(err)
	}
	rule.Conditions[0].Conditions[3].Operator = "not-equals"
	if _, ok := a.ruleMessageByID(ctx, "overview1", subject, rule); ok {
		t.Fatal("missing attachment lookup ignored")
	}
	if n, _, err := a.applyRuleToExistingMessages(ctx, userID, box, rule); err == nil || n != 0 {
		t.Fatal(n, err)
	}
}

func seedExistingLabelRule(tb testing.TB, a *App) (string, string, MailRule) {
	tb.Helper()
	box := seedInboundControls(tb, a)
	userID := benchUser(tb, a).ID
	label, err := a.ensureLabel(tb.Context(), box, "Archive receipts", "")
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(2) UNION ALL SELECT n+1 FROM seq WHERE n<=?)
 INSERT INTO messages(id,mailbox_id,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,created_at,updated_at)
 SELECT 'overview'||n,?,'uid'||n,'msg'||n,'subject','sender@example.test','[]','','','','','','','' FROM seq`, ruleApplyScanBatch, box); err != nil {
		tb.Fatal(err)
	}
	return userID, box, MailRule{Conditions: []MailRuleCondition{{Field: "subject", Operator: "equals", Value: "subject"}}, Actions: []MailRuleAction{{Type: "label", LabelID: label.ID}}}
}

func BenchmarkExistingLabelRule(b *testing.B) {
	a, counts := countedAdminApp(b)
	userID, box, rule := seedExistingLabelRule(b, a)
	var reads, writes int
	for b.Loop() {
		b.StopTimer()
		if _, err := a.db.Exec("DELETE FROM message_labels"); err != nil {
			b.Fatal(err)
		}
		*counts = adminSQLCounts{}
		b.StartTimer()
		n, failed, err := a.applyRuleToExistingMessages(b.Context(), userID, box, rule)
		if err != nil || failed != 0 || n != ruleApplyScanBatch+1 {
			b.Fatal(n, failed, err)
		}
		reads += counts.reads
		writes += counts.writes
	}
	b.ReportMetric(float64(reads)/float64(b.N), "reads/op")
	b.ReportMetric(float64(writes)/float64(b.N), "writes/op")
}

func TestExistingLabelRuleBatches(t *testing.T) {
	a, counts := countedAdminApp(t)
	userID, box, rule := seedExistingLabelRule(t, a)
	labelID := rule.Actions[0].LabelID
	ctx := t.Context()
	// A second application must not duplicate links or undercount matches.
	for range 2 {
		*counts = adminSQLCounts{}
		n, failed, err := a.applyRuleToExistingMessages(ctx, userID, box, rule)
		// ID selection, two detail batches, and one locked location read per write.
		if err != nil || failed != 0 || n != ruleApplyScanBatch+1 || counts.reads != 5 || counts.writes != 2 {
			t.Fatal(n, failed, err, *counts)
		}
		var links int64
		if err := a.db.QueryRow("SELECT COUNT(*) FROM message_labels WHERE label_id=?", labelID).Scan(&links); err != nil || links != n {
			t.Fatal(links, err)
		}
	}
	if _, err := a.db.Exec(`DELETE FROM message_labels;
 CREATE TRIGGER reject_one BEFORE INSERT ON message_labels WHEN NEW.message_id='overview2' BEGIN SELECT RAISE(ABORT,'rejected'); END`); err != nil {
		t.Fatal(err)
	}
	n, failed, err := a.applyRuleToExistingMessages(ctx, userID, box, rule)
	if err == nil || failed != 1 || n != ruleApplyScanBatch {
		t.Fatal(n, failed, err)
	}
	var links int64
	if err := a.db.QueryRow("SELECT COUNT(*) FROM message_labels WHERE label_id=? AND message_id<>'overview2'", labelID).Scan(&links); err != nil || links != n {
		t.Fatal(links, err)
	}
}

func TestExistingLabelRuleScope(t *testing.T) {
	a, _ := countedAdminApp(t)
	userID, box, rule := seedExistingLabelRule(t, a)
	labelID := rule.Actions[0].LabelID
	account, inbox, _ := seedMirrorAccount(t, a, userID, box)
	external := insertExternalMappedMessage(t, a, box, inbox, account, "INBOX", "subject")
	ctx := t.Context()
	ids := []string{"overview1", external}
	check := func(owner, mailbox, label string, want int) {
		t.Helper()
		if err := a.insertExistingRuleLabels(ctx, owner, mailbox, label, ids); err != nil {
			t.Fatal(err)
		}
		var total, local int
		if err := a.db.QueryRow("SELECT COUNT(*),COUNT(CASE WHEN message_id='overview1' THEN 1 END) FROM message_labels").Scan(&total, &local); err != nil || total != want || local != want {
			t.Fatal(total, local, err)
		}
	}
	check("other", box, labelID, 0)
	check(userID, "other", labelID, 0)
	check(userID, box, "missing", 0)
	check(userID, box, labelID, 1)
	if _, err := a.db.Exec("DELETE FROM mail_labels WHERE id=?", labelID); err != nil {
		t.Fatal(err)
	}
	check(userID, box, labelID, 0)
}
