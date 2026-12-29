package app

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	smtpserver "github.com/emersion/go-smtp"
)

func seedSubmissionAuditHistory(tb testing.TB, a *App, n int) string {
	tb.Helper()
	seedDueSendQueue(tb, a, 1)
	var mb string
	if err := a.db.QueryRow(`UPDATE send_queue SET sent_message_id='original',message_id='<prior@example.test>' WHERE id='due-000001' RETURNING mailbox_id`).Scan(&mb); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO send_audit_events(id,queue_id,sent_message_id,source,event,status,recipients_json,created_at)
 SELECT 'audit-'||i,'other-'||i,'original','submission',?,'queued','["unrelated@example.test"]','2026' FROM seq`, n, sendAuditAccepted); err != nil {
		tb.Fatal(err)
	}
	return mb
}

func BenchmarkSubmissionReplayEnvelope(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	mb := seedSubmissionAuditHistory(b, a, 20000)
	for _, name := range []string{"fallback", "accepted"} {
		b.Run(name, func(b *testing.B) {
			if name == "accepted" {
				if _, err := a.db.Exec(`INSERT INTO send_audit_events(id,queue_id,sent_message_id,source,event,status,recipients_json,created_at) VALUES('match','due-000001','original','submission',?,'queued','["alias@example.test"]','2025')`, sendAuditAccepted); err != nil {
					b.Fatal(err)
				}
			}
			calls.Store(0)
			for b.Loop() {
				set, found, err := a.priorSubmissionRecipients(b.Context(), mb, "<prior@example.test>")
				if err != nil || !found || set["alias@example.test"] != (name == "accepted") || set["unrelated@example.test"] {
					b.Fatalf("recipients=%v found=%t err=%v", set, found, err)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func BenchmarkSubmissionNewEnvelope(b *testing.B) {
	b.Run("without-webhook", func(b *testing.B) { benchmarkSubmissionNewEnvelope(b, false) })
	b.Run("with-webhook", func(b *testing.B) { benchmarkSubmissionNewEnvelope(b, true) })
}

func benchmarkSubmissionNewEnvelope(b *testing.B, webhook bool) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	a.updateConfig(func(c *Config) {
		c.SMTPHost = "smtp.example.test"
		if webhook {
			c.StatusWebhookURL = "https://example.test/status"
		}
	})
	user, mb, err := a.authenticateSubmission(b.Context(), "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		b.Fatal(err)
	}
	const recipient = "recipient@example.test"
	calls.Store(0)
	for b.Loop() {
		raw := submissionRaw(mb.Address, recipient, "<"+newID("mid")+"@example.test>")
		if err := a.submitSMTPBytes(b.Context(), user, mb, mb.Address, []string{recipient}, []byte(raw)); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestSubmissionBatchesAuditAndIsolatesFailures(t *testing.T) {
	for _, tc := range []struct {
		name, trigger         string
		wantAudits, wantHooks int
		wantSQL               int64
	}{
		{name: "batched", wantAudits: 2, wantHooks: 2, wantSQL: 15},
		{name: "accepted audit fails", trigger: `CREATE TRIGGER deny_accepted BEFORE INSERT ON send_audit_events
 WHEN NEW.event='accepted' BEGIN SELECT RAISE(ABORT,'audit unavailable'); END `, wantAudits: 1, wantHooks: 1},
		{name: "queued webhook fails", trigger: `CREATE TRIGGER deny_queued_hook BEFORE INSERT ON status_webhook_outbox
 WHEN NEW.event_type='send.queued' BEGIN SELECT RAISE(ABORT,'outbox unavailable'); END `, wantAudits: 2, wantHooks: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			calls := countDeliverySQL(t, a)
			a.updateConfig(func(c *Config) {
				c.SMTPHost = "smtp.example.test"
				c.StatusWebhookURL = "https://example.test/status"
			})
			s := submissionEnvelopeSession(t, a)
			const alias, recipient = "alias@blue-mail.local", "recipient@example.test"
			stamp := queueTimestamp(a.now())
			if _, err := a.db.Exec(`INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at) VALUES(?,?,?,?,1,?,?)`, newID("als"), s.mailbox.DomainID, alias, recipient, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if tc.trigger != "" {
				if _, err := a.db.Exec(tc.trigger); err != nil {
					t.Fatal(err)
				}
			}
			submit := func(to string) error {
				raw := submissionRaw(s.mailbox.Address, alias, "<batch-audit@example.test>")
				return a.submitSMTPBytes(t.Context(), s.user, s.mailbox, s.mailbox.Address, []string{to}, []byte(raw))
			}
			calls.Store(0)
			if err := submit(alias); err != nil {
				t.Fatal(err)
			}
			if tc.wantSQL != 0 && calls.Load() != tc.wantSQL {
				t.Errorf("first submission used %d SQL calls, want %d", calls.Load(), tc.wantSQL)
			}
			rows, err := a.db.Query(`SELECT a.event,json_extract(a.recipients_json,'$[0]'),COALESCE(w.event_type,'')
 FROM send_audit_events a JOIN send_queue q ON q.id=a.queue_id
 LEFT JOIN status_webhook_outbox w ON w.event_key='audit:'||a.id
 AND json_extract(w.payload_json,'$.data.id')=a.id
 AND json_extract(w.payload_json,'$.data.recipients[0]')=json_extract(a.recipients_json,'$[0]')
 ORDER BY a.created_at,a.id`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var events []string
			hooks := 0
			for rows.Next() {
				var event, rcpt, hook string
				if err := rows.Scan(&event, &rcpt, &hook); err != nil {
					t.Fatal(err)
				}
				wantRecipient := recipient
				if event == sendAuditAccepted {
					wantRecipient = alias
				}
				if rcpt != wantRecipient || (hook != "" && hook != "send."+event) {
					t.Fatalf("event=%s recipient=%q hook=%q", event, rcpt, hook)
				}
				events = append(events, event)
				hooks += boolInt(hook != "")
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if want := []string{sendAuditQueued, sendAuditAccepted}[:tc.wantAudits]; !slices.Equal(events, want) || hooks != tc.wantHooks {
				t.Fatalf("audits=%v hooks=%d, want %v and %d hooks", events, hooks, want, tc.wantHooks)
			}
			calls.Store(0)
			if err := submit(alias); err != nil || calls.Load() != 1 {
				t.Fatalf("same envelope replay used %d SQL calls, err=%v", calls.Load(), err)
			}
			var smtpErr *smtpserver.SMTPError
			if err := submit(recipient); !errors.As(err, &smtpErr) || smtpErr.Code != 554 {
				t.Fatalf("expanded address was accepted as an original RCPT, err=%v", err)
			}
		})
	}
}

func TestSubmissionReplayHistoryAndLegacyEnvelope(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	mb := seedSubmissionAuditHistory(t, a, 50)
	folder, err := a.ensureFolder(t.Context(), mb, "Sent")
	if err != nil {
		t.Fatal(err)
	}
	const mid = "<prior@example.test>"
	if _, err := a.db.Exec(`UPDATE send_queue SET recipients_json='["old@example.test"]' WHERE id='due-000001'`); err != nil {
		t.Fatal(err)
	}
	if err := a.insertSentDedupeKeyWithDB(t.Context(), a.db, mb, folder, mid); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	h, err := a.submissionHistory(t.Context(), mb, mid)
	if err != nil || h.folderID != folder || h.sentID != "" || h.queuedID != "original" || !h.hasKey || calls.Load() != 1 {
		t.Fatalf("history=%+v calls=%d err=%v", h, calls.Load(), err)
	}
	calls.Store(0)
	set, found, err := a.priorSubmissionRecipients(t.Context(), mb, mid)
	if err != nil || !found || len(set) != 1 || !set["old@example.test"] || calls.Load() != 2 {
		t.Fatalf("legacy set=%v found=%t calls=%d err=%v", set, found, calls.Load(), err)
	}
	h, err = a.submissionHistory(t.Context(), "other", mid)
	if !errors.Is(err, sql.ErrNoRows) || h.queuedID != "" || h.sentID != "" || h.hasKey || h.envelope.Valid {
		t.Fatalf("other mailbox history=%+v err=%v", h, err)
	}
}

func BenchmarkSubmissionQueuedReplay(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(b, a)
	const recipient = "recipient@example.test"
	raw := []byte(submissionRaw(s.mailbox.Address, recipient, "<replay@example.test>"))
	submit := func() {
		if err := a.submitSMTPBytes(b.Context(), s.user, s.mailbox, s.mailbox.Address, []string{recipient}, raw); err != nil {
			b.Fatal(err)
		}
	}
	submit()
	calls.Store(0)
	for b.Loop() {
		submit()
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestSubmissionQueuedReplaySnapshot(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	const recipient = "recipient@example.test"
	raw := []byte(submissionRaw(s.mailbox.Address, recipient, "<queued-replay@example.test>"))
	submit := func(to string) error {
		return a.submitSMTPBytes(t.Context(), s.user, s.mailbox, s.mailbox.Address, []string{to}, raw)
	}
	if _, err := a.db.Exec("DELETE FROM folders WHERE mailbox_id=? AND lower(name)='sent'", s.mailbox.ID); err != nil {
		t.Fatal(err)
	}
	if err := submit(recipient); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"queued", "sending", "delivered"} {
		if _, err := a.db.Exec("UPDATE send_queue SET status=?", status); err != nil {
			t.Fatal(err)
		}
		calls.Store(0)
		if err := submit(recipient); err != nil || calls.Load() != 1 {
			t.Fatalf("%s duplicate SQL=%d err=%v", status, calls.Load(), err)
		}
		calls.Store(0)
		var smtpErr *smtpserver.SMTPError
		if err := submit("added@example.test"); !errors.As(err, &smtpErr) || smtpErr.Code != 554 || calls.Load() != 1 {
			t.Fatalf("%s changed recipient SQL=%d err=%v", status, calls.Load(), err)
		}
	}
}

func BenchmarkSubmissionLocalReplay(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	s := submissionEnvelopeSession(b, a)
	recipient := s.mailbox.Address
	raw := []byte(submissionRaw(recipient, recipient, "<local-replay@example.test>"))
	submit := func() {
		if err := a.submitSMTPBytes(b.Context(), s.user, s.mailbox, recipient, []string{recipient}, raw); err != nil {
			b.Fatal(err)
		}
	}
	submit()
	calls.Store(0)
	for b.Loop() {
		submit()
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func BenchmarkSubmissionClearedReceipt(b *testing.B) {
	a, ctx, mb := benchSeed(b, 1)
	calls := countDeliverySQL(b, a)
	if _, err := a.db.Exec(`INSERT INTO send_audit_events(id,queue_id,mailbox_id,sent_message_id,source,event,status,recipients_json,created_at)
 VALUES ('origin','relay',?,'bench-msg-0','submission','accepted','queued','["one@example.test"]','2025'),
 ('done','relay',?,'bench-msg-0','submission','delivered','delivered','[]','2025')`, mb, mb); err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<20000)
 INSERT INTO send_audit_events(id,queue_id,mailbox_id,sent_message_id,source,event,status,created_at)
 SELECT 'audit-'||i,'queue-'||i,?,'copy-'||i,'submission','delivered','delivered','2026' FROM seq`, mb); err != nil {
		b.Fatal(err)
	}
	calls.Store(0)
	for b.Loop() {
		envelope, found, err := a.clearedSubmissionReceipt(ctx, mb, "<bench-0@example.test>")
		if err != nil || !found || envelope.String != `["one@example.test"]` {
			b.Fatalf("receipt found=%t err=%v", found, err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestSubmissionClearedReceiptSeeksSentCopy(t *testing.T) {
	a, ctx, mb := benchSeed(t, 1)
	calls := countDeliverySQL(t, a)
	const mid = "<bench-0@example.test>"
	plan := adminDeliveryQueuePlan(t, a, a.clearedSubmissionReceiptSQL(), mb, mid)
	if !strings.Contains(plan, "(mailbox_id=? AND message_id=?)") || !strings.Contains(plan, "(sent_message_id=? AND mailbox_id=? AND source=?)") {
		t.Fatalf("expected Message-ID then copy lookup: %s", plan)
	}
	if _, err := a.db.Exec(`INSERT INTO send_audit_events(id,queue_id,mailbox_id,sent_message_id,source,event,status,created_at)
 VALUES ('wrong','other','other-mailbox','bench-msg-0','submission','delivered','delivered','2027'),
 ('partial','old',?,'bench-msg-0','submission','delivered','delivered','2026')`, mb); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	envelope, found, err := a.clearedSubmissionReceipt(ctx, mb, mid)
	if err != nil || !found || envelope.Valid || calls.Load() != 1 {
		t.Fatalf("missing original envelope found=%t valid=%t sql=%d err=%v", found, envelope.Valid, calls.Load(), err)
	}
	if _, err := a.db.Exec("DELETE FROM send_audit_events WHERE id='partial'"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := a.clearedSubmissionReceipt(ctx, mb, mid); err != nil || found {
		t.Fatalf("unrelated receipt found=%t err=%v", found, err)
	}
}

func seedSubmissionLocalFailures(tb testing.TB, a *App) {
	tb.Helper()
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<100)
 INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,created_at,updated_at)
 SELECT 'job-'||i,'original',printf('target-%03d',i),'',CASE WHEN i%2=0 THEN 'failed' ELSE 'canceled' END,'','','' FROM seq`); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkSubmissionLocalRequeue(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	seedSubmissionLocalFailures(b, a)
	for _, tc := range []struct{ name, id string }{
		{"all-failed", ""}, {"last-active", "job-100"}, {"first-active", "job-1"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			if _, err := a.db.Exec("UPDATE local_delivery_jobs SET status=CASE WHEN id=? THEN 'queued' ELSE 'failed' END", tc.id); err != nil {
				b.Fatal(err)
			}
			calls.Store(0)
			for b.Loop() {
				requeue, err := a.localDeliveryNeedsRequeue(b.Context(), "original")
				if err != nil || requeue != (tc.id == "") {
					b.Fatalf("requeue=%t err=%v", requeue, err)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func TestSubmissionLocalRequeueDecision(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	check := func(want bool) {
		t.Helper()
		calls.Store(0)
		got, err := a.localDeliveryNeedsRequeue(t.Context(), "original")
		if err != nil || got != want || calls.Load() != 1 {
			t.Fatalf("requeue=%t want=%t SQL=%d err=%v", got, want, calls.Load(), err)
		}
	}
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	check(true)
	a.updateConfig(func(c *Config) { c.SMTPHost = "" })
	check(false)
	seedSubmissionLocalFailures(t, a)
	check(true)
	for _, status := range []string{"queued", "sending", "delivered", "restore_paused", "failed"} {
		if _, err := a.db.Exec("UPDATE local_delivery_jobs SET status=? WHERE id='job-100'", status); err != nil {
			t.Fatal(err)
		}
		check(status == "failed")
	}
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	if _, err := a.db.Exec(`INSERT INTO delivery_events(id,external_id,provider,sent_message_id,recipient,status,occurred_at,created_at)
 VALUES ('receipt','receipt','local','original','target@example.test','delivered','','')`); err != nil {
		t.Fatal(err)
	}
	check(false)
	if _, err := a.db.Exec("DELETE FROM local_delivery_jobs WHERE source_id='original'"); err != nil {
		t.Fatal(err)
	}
	check(false)
}
