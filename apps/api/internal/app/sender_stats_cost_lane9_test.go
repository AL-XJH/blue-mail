package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// History outlives deleted messages. Most events belong to another mailbox
// of the same owner, so an index on user_id alone can still read every row.
func lane9SpamHistory(tb testing.TB, n int) (*App, *User, string) {
	tb.Helper()
	a := benchNewApp(tb)
	stopTestWorkers(a)
	user := benchUser(tb, a)
	var box string
	if err := a.db.QueryRow("SELECT id FROM mailboxes WHERE user_id=? LIMIT 1", user.ID).Scan(&box); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,quota_mb,status,created_at,updated_at)
 SELECT 'history',user_id,domain_id,'history','history@example.test','History','unused',1024,'active',created_at,updated_at FROM mailboxes WHERE id=?`, box); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`WITH RECURSIVE events(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM events WHERE i<?)
 INSERT INTO spam_interceptions(id,user_id,mailbox_id,message_id,reason,created_at)
 SELECT 'event-'||i,?,'history','removed-'||i,'rspamd','2026-01-01T00:00:00Z' FROM events`, n, user.ID); err != nil {
		tb.Fatal(err)
	}
	return a, user, box
}

func TestLane9SenderPolicyStatsCost(t *testing.T) {
	const history = 4096
	a, user, box := lane9SpamHistory(t, history)
	inbox, err := a.ensureFolder(t.Context(), box, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	spam, err := a.ensureFolder(t.Context(), box, "Spam")
	if err != nil {
		t.Fatal(err)
	}
	// The account allows the sender, but a mailbox block must still apply to
	// unauthenticated lookalikes. Keep unrelated entries in both lookup ranges.
	const from = "reports@example.test"
	for _, list := range []struct{ table, scope string }{{"allowed_senders", ""}, {"blocked_senders", box}} {
		if _, err := a.db.Exec(`WITH RECURSIVE entries(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM entries WHERE i<1024)
 INSERT INTO `+list.table+`(id,user_id,mailbox_id,email,created_at,updated_at)
 SELECT 'sender-'||i,?,?,CASE WHEN i=0 THEN ? ELSE 'sender-'||i||'@example.test' END,'','' FROM entries`, user.ID, list.scope, from); err != nil {
			t.Fatal(err)
		}
	}
	good := insertRuleTestMessage(t, a, box, spam, from, "Reports")
	bad := insertRuleTestMessage(t, a, box, inbox, from, "Reports")
	if _, err := a.db.Exec(`UPDATE messages SET auth_spf='fail',auth_dkim=CASE WHEN id=? THEN 'pass' ELSE 'fail' END,auth_dmarc='fail' WHERE id IN (?,?)`, good, good, bad); err != nil {
		t.Fatal(err)
	}
	trace, db := lane9TraceReads(t, a)
	for _, msg := range []struct {
		id, want string
		budget   int
	}{{good, inbox, 9}, {bad, spam, 9}, {bad, spam, 6}} {
		trace.reads = nil
		start := time.Now()
		a.applyInboundControls(t.Context(), msg.id, box, from, "rule test")
		t.Logf("inbound reads=%d elapsed=%v", len(trace.reads), time.Since(start))
		if len(trace.reads) == 0 || len(trace.reads) > msg.budget {
			t.Fatalf("inbound reads=%d budget=%d", len(trace.reads), msg.budget)
		}
		plan := trace.reads[0].plan(t, db)
		if strings.Count(plan, "(user_id=? AND mailbox_id=? AND email=?)") != 2 {
			t.Fatalf("expected indexed lookups on both sender lists: %s", plan)
		}
		if got := messageFolderID(t, a, msg.id); got != msg.want {
			t.Fatalf("folder=%s want %s", got, msg.want)
		}
	}
	for _, tc := range []struct {
		scope  string
		want   int64
		budget int
	}{{"?mailboxId=" + box, 1, 6}, {"?mailboxId=history", history, 6}, {"", history + 1, 4}} {
		req := benchHandlerReq(t, user, "/api/me/stats"+tc.scope)
		rec := httptest.NewRecorder()
		trace.reads = nil
		start := time.Now()
		a.handleMailStats(rec, req)
		elapsed := time.Since(start)
		var stats MailStats
		if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil || rec.Code != http.StatusOK || stats.AutoSpamCount != tc.want {
			t.Fatalf("status=%d spam=%d want=%d decode=%v", rec.Code, stats.AutoSpamCount, tc.want, err)
		}
		var plans []string
		for _, read := range trace.reads {
			plan := read.plan(t, db)
			if strings.Contains(plan, "spam_interceptions") {
				plans = append(plans, plan)
			}
		}
		t.Logf("events=%d reads=%d elapsed=%v plan=%v", stats.AutoSpamCount, len(trace.reads), elapsed, plans)
		if len(trace.reads) > tc.budget || len(plans) != 1 || strings.Count(plans[0], "SEARCH spam_interceptions ") != 1 {
			t.Fatalf("expected one indexed history lookup within %d reads", tc.budget)
		}
		if tc.scope != "" && !strings.Contains(plans[0], "USING COVERING INDEX idx_spam_interceptions_user_mailbox_message (user_id=? AND mailbox_id=?)") {
			t.Fatalf("mailbox lookup must skip other mailboxes of the same user: %s", plans[0])
		}
		if tc.scope == "" && !strings.Contains(plans[0], "USING COVERING INDEX idx_spam_interceptions_user_message (user_id=?)") {
			t.Fatalf("account lookup must use the message index: %s", plans[0])
		}
		if strings.Contains(plans[0], "TEMP B-TREE FOR count(DISTINCT)") {
			t.Fatalf("interception lookup must deduplicate in index order: %s", plans[0])
		}
	}
}

func TestSpamInterceptionStatsIndexUpgrade(t *testing.T) {
	a, user, _ := lane9SpamHistory(t, 32)
	if _, err := a.db.Exec(`DROP INDEX idx_spam_interceptions_user_mailbox_message;
 DROP INDEX idx_spam_interceptions_user_message;
 CREATE INDEX idx_spam_interceptions_user_mailbox ON spam_interceptions(user_id, mailbox_id)`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		var count int
		err := a.db.QueryRow(`SELECT COUNT(DISTINCT message_id) FROM spam_interceptions INDEXED BY idx_spam_interceptions_user_mailbox_message
 WHERE user_id=? AND mailbox_id='history'`, user.ID).Scan(&count)
		if err != nil || count != 32 {
			t.Fatalf("indexed history after migration: count=%d err=%v", count, err)
		}
		err = a.db.QueryRow(`SELECT COUNT(DISTINCT message_id) FROM spam_interceptions INDEXED BY idx_spam_interceptions_user_message WHERE user_id=?`, user.ID).Scan(&count)
		if err != nil || count != 32 {
			t.Fatalf("indexed account history after migration: count=%d err=%v", count, err)
		}
		var oldIndexCount int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_spam_interceptions_user_mailbox'").Scan(&oldIndexCount); err != nil || oldIndexCount != 0 {
			t.Fatalf("obsolete index after migration: count=%d err=%v", oldIndexCount, err)
		}
	}
}

// A/B/A on the same isolated SQLite database. Include the whole stats handler
// and serialization, exclude fixture setup, index creation and JSON checks.
func BenchmarkLane9SparseInterceptionStats(b *testing.B) {
	a, user, box := lane9SpamHistory(b, 32768)
	if _, err := a.db.Exec(`INSERT INTO spam_interceptions(id,user_id,mailbox_id,message_id,reason,created_at)
 VALUES ('target',?,?,'removed-target','blocked_sender','2026-01-02T00:00:00Z')`, user.ID, box); err != nil {
		b.Fatal(err)
	}
	reads := countMailQueries(b, a)
	req := benchHandlerReq(b, user, "/api/me/stats?mailboxId="+box)
	run := func(name string) {
		b.Run(name, func(b *testing.B) {
			reads.Store(0)
			b.ReportAllocs()
			var rec *httptest.ResponseRecorder
			for b.Loop() {
				rec = httptest.NewRecorder()
				a.handleMailStats(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("status=%d", rec.Code)
				}
			}
			var stats MailStats
			if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil || stats.AutoSpamCount != 1 {
				b.Fatalf("unexpected count=%d decode=%v", stats.AutoSpamCount, err)
			}
			b.ReportMetric(float64(reads.Load())/float64(b.N), "queries/op")
		})
	}
	const dropIndex = "DROP INDEX idx_spam_interceptions_user_mailbox_message"
	if _, err := a.db.Exec(dropIndex); err != nil {
		b.Fatal(err)
	}
	run("baseline")
	if err := a.migrate(b.Context()); err != nil {
		b.Fatal(err)
	}
	run("owner_mailbox")
	if _, err := a.db.Exec(dropIndex); err != nil {
		b.Fatal(err)
	}
	run("baseline_again")
}
