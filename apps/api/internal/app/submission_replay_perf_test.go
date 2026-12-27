package app

import (
	"database/sql"
	"errors"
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
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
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
