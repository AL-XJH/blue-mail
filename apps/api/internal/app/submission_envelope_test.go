package app

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"

	smtpserver "github.com/emersion/go-smtp"
)

// submissionEnvelopeSession builds a session as go-smtp would after a successful
// AUTH, without spinning up a listener.
func submissionEnvelopeSession(t testing.TB, a *App) *submissionSession {
	t.Helper()
	user, mb, err := a.authenticateSubmission(context.Background(), "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		t.Fatalf("authenticateSubmission: %v", err)
	}
	hash, _, _, err := a.submissionMailboxAuthState(context.Background(), mb, "")
	if err != nil {
		t.Fatalf("submissionMailboxAuthState: %v", err)
	}
	return &submissionSession{app: a, user: user, mailbox: mb, remoteIP: "127.0.0.1", authHash: hash}
}

func submissionRaw(from, to, messageID string, extra ...string) string {
	lines := []string{"From: " + from, "To: " + to, "Subject: envelope test"}
	lines = append(lines, extra...)
	lines = append(lines,
		"Message-ID: "+messageID,
		"Date: Tue, 24 Jun 2025 10:00:00 +0000",
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=utf-8",
		"",
		"hello",
	)
	return strings.Join(lines, "\r\n")
}

func submissionQueueRecipients(t *testing.T, a *App, messageID string) []string {
	t.Helper()
	var encoded string
	if err := a.db.QueryRow(`SELECT recipients_json FROM send_queue WHERE message_id=? ORDER BY created_at DESC LIMIT 1`, messageID).Scan(&encoded); err != nil {
		t.Fatalf("read send_queue recipients: %v", err)
	}
	return jsonDecodeSlice(encoded)
}

// A second From header used to slip through: the single-sender check reads
// only the first value, while serializeMessage writes every value verbatim.
func TestSubmissionRejectsDuplicateFromHeader(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	ctx := context.Background()
	user, mb, err := a.authenticateSubmission(ctx, "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		t.Fatal(err)
	}
	raw := submissionRaw("admin@blue-mail.local", "person@example.test", "<dup-from@example.test>",
		"From: CEO <ceo@victim.example>")
	err = a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"person@example.test"}, strings.NewReader(raw))
	if err == nil {
		t.Fatal("submission with two From headers was accepted")
	}
	var smtpErr *smtpserver.SMTPError
	if !errors.As(err, &smtpErr) || smtpErr.Code != 550 {
		t.Fatalf("want 550 SMTP error, got %v", err)
	}
	var queued int
	if err := a.db.QueryRow(`SELECT COUNT(1) FROM send_queue WHERE message_id=?`, "<dup-from@example.test>").Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("rejected submission still queued %d row(s)", queued)
	}
}

// normalizeEmail strips characters from the local part, which is correct for our
// own mailbox names but silently redirects mail addressed to an external person.
func TestSubmissionKeepsExternalRecipientLocalPart(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	ctx := context.Background()
	user, mb, err := a.authenticateSubmission(ctx, "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		t.Fatal(err)
	}
	raw := submissionRaw("admin@blue-mail.local", "o'brien@example.test", "<quoted-local-part@example.test>")
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"o'brien@example.test"}, strings.NewReader(raw)); err != nil {
		t.Fatalf("submit to external local part: %v", err)
	}
	got := submissionQueueRecipients(t, a, "<quoted-local-part@example.test>")
	if len(got) != 1 || got[0] != "o'brien@example.test" {
		t.Fatalf("queued recipients = %v, want [o'brien@example.test]", got)
	}

	// The domain is still normalized; local-part case is preserved.
	raw = submissionRaw("admin@blue-mail.local", "John.Doe@Example.TEST", "<mixed-case@example.test>")
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"John.Doe@Example.TEST"}, strings.NewReader(raw)); err != nil {
		t.Fatalf("submit mixed-case recipient: %v", err)
	}
	got = submissionQueueRecipients(t, a, "<mixed-case@example.test>")
	if len(got) != 1 || got[0] != "John.Doe@example.test" {
		t.Fatalf("queued recipients = %v, want [John.Doe@example.test]", got)
	}
}

// RCPT used to accept anything with an "@" and the queue then dropped invalid
// addresses, so the client got 250 for a message that could never be delivered.
func TestSubmissionDuplicateRcptDoesNotConsumeRecipientSlots(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	for i := 0; i < maxRecipientsPerMessage; i++ {
		if err := s.Rcpt("person@example.test", nil); err != nil {
			t.Fatalf("duplicate RCPT %d rejected: %v", i+1, err)
		}
	}
	if len(s.recipients) != 1 || s.recipients[0] != "person@example.test" {
		t.Fatalf("stored recipients = %v, want one canonical recipient", s.recipients)
	}
	if err := s.Rcpt("other@example.test", nil); err != nil {
		t.Fatalf("duplicate recipients consumed the limit: %v", err)
	}
	if len(s.recipients) != 2 {
		t.Fatalf("stored recipients = %v, want two unique recipients", s.recipients)
	}
}

func TestSubmissionRejectsRecipientTheQueueWouldDrop(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	for _, to := range []string{"person@bad_domain", "person@[192.0.2.1]", "person@example..test", "per\rson@example.test", "person@exam\nple.test"} {
		err := s.Rcpt(to, nil)
		var smtpErr *smtpserver.SMTPError
		if !errors.As(err, &smtpErr) || smtpErr.Code != 501 {
			t.Fatalf("RCPT %q = %v, want 501", to, err)
		}
	}
	if err := s.Rcpt("o'brien@example.test", nil); err != nil {
		t.Fatalf("RCPT valid external address: %v", err)
	}
	if len(s.recipients) != 1 || s.recipients[0] != "o'brien@example.test" {
		t.Fatalf("stored recipients = %v", s.recipients)
	}
}

// A rejected MAIL FROM used to leave the previous transaction's envelope in
// place, so a subsequent DATA would go to the earlier recipients.
func TestSubmissionRejectedMailResetsEnvelope(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	if err := s.Mail(s.mailbox.Address, nil); err != nil {
		t.Fatalf("MAIL FROM own address: %v", err)
	}
	if err := s.Rcpt("person1@example.test", nil); err != nil {
		t.Fatalf("RCPT: %v", err)
	}
	if err := s.Mail("attacker@example.test", nil); err == nil {
		t.Fatal("unauthorized MAIL FROM was accepted")
	}
	if s.mailFrom != "" || len(s.recipients) != 0 {
		t.Fatalf("stale envelope survived rejected MAIL: from=%q recipients=%v", s.mailFrom, s.recipients)
	}
}

// Quota was charged before the duplicate check, so a client retrying the same
// Message-ID after a lost 250 got 452 instead of the (already queued) success.
func TestSubmissionDuplicateResubmitSkipsRateLimit(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	ctx := context.Background()
	user, mb, err := a.authenticateSubmission(ctx, "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		t.Fatal(err)
	}
	// Rate limiting only applies to non-admins.
	user.Role = "user"
	user.Limits.SMTPDailyLimit = 1
	raw := submissionRaw("admin@blue-mail.local", "person@example.test", "<retry-quota@example.test>")
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"person@example.test"}, strings.NewReader(raw)); err != nil {
		t.Fatalf("first submit: %v", err)
	}
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"person@example.test"}, strings.NewReader(raw)); err != nil {
		t.Fatalf("duplicate resubmit was charged quota: %v", err)
	}
	// The allowance is still enforced for a genuinely new message.
	fresh := submissionRaw("admin@blue-mail.local", "other@example.test", "<fresh-after-limit@example.test>")
	err = a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"other@example.test"}, strings.NewReader(fresh))
	var smtpErr *smtpserver.SMTPError
	if !errors.As(err, &smtpErr) || smtpErr.Code != 452 {
		t.Fatalf("new message over the daily limit = %v, want 452", err)
	}
}

func TestSubmissionKeepsDistinctExternalRecipients(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	const mid = "<distinct@example.test>"
	recipients := []string{"o'brien@example.test", "obrien@example.test"}
	raw := submissionRaw(s.mailbox.Address, recipients[1], mid)
	if err := a.submitSMTPMessage(context.Background(), s.user, s.mailbox, s.mailbox.Address, recipients, strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if got := submissionQueueRecipients(t, a, mid); strings.Join(got, ",") != strings.Join(recipients, ",") {
		t.Fatalf("queued recipients = %q, want %q", got, recipients)
	}
	var bcc string
	if err := a.db.QueryRow("SELECT bcc_addrs FROM messages WHERE message_id=?", mid).Scan(&bcc); err != nil || bcc != jsonEncode(recipients[:1]) {
		t.Fatalf("stored BCC = %s, err=%v", bcc, err)
	}
	a.recordRejectedSendRecipients(t.Context(), sendQueueItem{ID: "snd_distinct", MessageID: mid}, map[string]string{recipients[0]: "550", recipients[1]: "550"})
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM delivery_events WHERE queue_id='snd_distinct' AND recipient IN (?,?)", recipients[0], recipients[1]).Scan(&n); err != nil || n != 2 {
		t.Fatalf("distinct rejected recipients=%d err=%v", n, err)
	}
}

type submissionReadFunc func([]byte) (int, error)

func (f submissionReadFunc) Read(p []byte) (int, error) { return f(p) }

func assertSubmissionNotStored(t *testing.T, a *App, mid string) {
	t.Helper()
	var copies, queued int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM messages WHERE message_id=?), (SELECT COUNT(*) FROM send_queue WHERE message_id=?)", mid, mid).Scan(&copies, &queued); err != nil || copies != 0 || queued != 0 {
		t.Fatalf("rejected message %s: copies=%d queued=%d err=%v", mid, copies, queued, err)
	}
}

func TestSubmissionRechecksAuthAfterUpload(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	const mid = "<revoked-upload@example.test>"
	const recipient = "person@example.test"
	if err := s.Mail(s.mailbox.Address, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Rcpt(recipient, nil); err != nil {
		t.Fatal(err)
	}
	raw := submissionRaw(s.mailFrom, recipient, mid)
	end := submissionReadFunc(func([]byte) (int, error) {
		if _, err := a.db.Exec("UPDATE mailboxes SET password_hash='revoked' WHERE id=?", s.mailbox.ID); err != nil {
			t.Fatal(err)
		}
		return 0, io.EOF
	})
	err := s.Data(io.MultiReader(strings.NewReader(raw), end))
	var smtpErr *smtpserver.SMTPError
	if !errors.As(err, &smtpErr) || smtpErr.Code != 535 || s.user != nil || s.mailbox != nil {
		t.Errorf("DATA after revocation = %v, want 535 and invalidated session", err)
	}
	assertSubmissionNotStored(t, a, mid)
}

func TestSubmissionRechecksMailboxOwner(t *testing.T) {
	a, _, _, owner, _ := setupQuotaTest(t)
	s := submissionEnvelopeSession(t, a)
	if _, err := a.db.Exec("UPDATE mailboxes SET user_id=? WHERE id=?", owner.ID, s.mailbox.ID); err != nil {
		t.Fatal(err)
	}
	err := s.Mail(s.mailbox.Address, nil)
	var smtpErr *smtpserver.SMTPError
	if !errors.As(err, &smtpErr) || smtpErr.Code != 535 {
		t.Fatalf("MAIL after ownership change = %v, want 535", err)
	}
}

func TestSubmissionUploadLimitIncreaseDoesNotAcceptTruncatedBody(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test"; cfg.SubmissionMaxMessageMB = 1 })
	s := submissionEnvelopeSession(t, a)
	const mid = "<limit-change@example.test>"
	const recipient = "person@example.test"
	if err := s.Mail(s.mailbox.Address, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Rcpt(recipient, nil); err != nil {
		t.Fatal(err)
	}
	raw := submissionRaw(s.mailFrom, recipient, mid)
	change := submissionReadFunc(func([]byte) (int, error) {
		a.updateConfig(func(cfg *Config) { cfg.SubmissionMaxMessageMB = 2 })
		return 0, io.EOF
	})
	err := s.Data(io.MultiReader(strings.NewReader(raw), change, strings.NewReader(strings.Repeat("x", 1<<20))))
	var smtpErr *smtpserver.SMTPError
	if !errors.As(err, &smtpErr) || smtpErr.Code != 552 {
		t.Errorf("DATA with truncated body = %v, want 552", err)
	}
	assertSubmissionNotStored(t, a, mid)
}

func TestSubmissionRelayRemovedAfterRcpt(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	const mid = "<relay-change@example.test>"
	const recipient = "person@example.test"
	if err := s.Mail(s.mailbox.Address, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Rcpt(recipient, nil); err != nil {
		t.Fatal(err)
	}
	raw := submissionRaw(s.mailFrom, recipient, mid)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "" })
	err := s.Data(strings.NewReader(raw))
	var smtpErr *smtpserver.SMTPError
	if !errors.As(err, &smtpErr) || smtpErr.Code != 451 {
		t.Errorf("DATA after relay removal = %v, want 451", err)
	}
	assertSubmissionNotStored(t, a, mid)
	var accepted int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_audit_events WHERE mailbox_id=? AND event=?", s.mailbox.ID, sendAuditAccepted).Scan(&accepted); err != nil || accepted != 0 {
		t.Errorf("accepted events before retry=%d err=%v", accepted, err)
	}
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	if err := s.Mail(s.mailbox.Address, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Rcpt(recipient, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Data(strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_audit_events e JOIN send_queue q ON q.id=e.queue_id WHERE q.message_id=? AND e.event=?", mid, sendAuditAccepted).Scan(&accepted); err != nil || accepted != 1 {
		t.Errorf("accepted events linked to queue=%d err=%v", accepted, err)
	}
}

func TestSubmissionStripsBlindHeadersAndRejectsAmbiguousFields(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	s := submissionEnvelopeSession(t, a)
	const visible = "person@example.test"
	const blind = "private@example.test"
	prepare := func(extra ...string) ([]byte, storedMessage, error) {
		raw := submissionRaw(s.mailbox.Address, visible, "<headers@example.test>", extra...)
		wire, msg, _, err := a.prepareSubmittedMessage(t.Context(), s.user, []byte(raw), s.mailbox, s.mailbox.Address, []string{visible, blind})
		return wire, msg, err
	}
	wire, msg, err := prepare("Bcc: "+blind, "Resent-Bcc: "+blind, "rEsEnT-bCc: hidden@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(wire)), "bcc:") || strings.Join(msg.BCC, ",") != blind {
		t.Errorf("wire=%q sent BCC=%v", wire, msg.BCC)
	}
	for _, extra := range []string{"From : other@example.test", "Bcc : " + blind} {
		_, _, err := prepare(extra)
		var smtpErr *smtpserver.SMTPError
		if !errors.As(err, &smtpErr) || smtpErr.Code != 554 {
			t.Errorf("ambiguous %q error=%v", extra, err)
		}
	}
}

func TestSubmissionReplayUsesAcceptedEnvelope(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	const mid = "<envelope-replay@example.test>"
	const alias = "group@blue-mail.local"
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec("INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at) VALUES(?,?,?,?,1,?,?)", newID("als"), s.mailbox.DomainID, alias, "first@example.test", stamp, stamp); err != nil {
		t.Fatal(err)
	}
	raw := submissionRaw(s.mailbox.Address, s.mailbox.Address+", "+alias, mid)
	submit := func(rcpt string) error {
		return a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, []string{rcpt}, strings.NewReader(raw))
	}
	if err := submit(alias); err != nil {
		t.Fatal(err)
	}
	for _, recipient := range []string{s.mailbox.Address, "first@example.test"} {
		err := submit(recipient)
		var smtpErr *smtpserver.SMTPError
		if !errors.As(err, &smtpErr) || smtpErr.Code != 554 {
			t.Errorf("new envelope recipient %q: %v", recipient, err)
		}
	}
	if _, err := a.db.Exec("UPDATE aliases SET destination=? WHERE source=?", s.mailbox.Address, alias); err != nil {
		t.Fatal(err)
	}
	if err := submit(alias); err != nil {
		t.Fatal(err)
	}
	var jobs int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM local_delivery_jobs").Scan(&jobs); err != nil || jobs != 0 {
		t.Errorf("replay created %d local jobs: %v", jobs, err)
	}
	id, _, _, _, _ := sentCopyForTest(t, a, s.mailbox.ID, mid)
	if err := a.deleteMessage(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := submit(alias); err != nil {
		t.Errorf("replay of accepted alias after deleting Sent: %v", err)
	}
}

func TestSubmissionSenderIdentityIsLossless(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	s := submissionEnvelopeSession(t, a)
	const other = "ad'min@blue-mail.local"
	if err := s.Mail(other, nil); err == nil || s.mailFrom != "" {
		t.Errorf("MAIL accepted rewritten identity: %q, %v", s.mailFrom, err)
	}
	if err := s.Mail(strings.ToUpper(s.mailbox.Address), nil); err != nil {
		t.Fatal(err)
	}
	prepare := func(from string, extra ...string) ([]byte, error) {
		raw := submissionRaw(from, "recipient@example.test", "<identities@example.test>", extra...)
		wire, _, _, err := a.prepareSubmittedMessage(t.Context(), s.user, []byte(raw), s.mailbox, s.mailFrom, []string{"recipient@example.test"})
		return wire, err
	}
	if _, err := prepare(other); err == nil {
		t.Error("accepted rewritten From")
	}
	for _, field := range []string{"Sender", "Resent-From", "Resent-Sender"} {
		if _, err := prepare(s.mailFrom, field+": "+other); err == nil {
			t.Errorf("accepted rewritten %s", field)
		}
		wire, err := prepare(s.mailFrom, field+": Untrusted Name <"+s.mailFrom+">")
		if err != nil {
			t.Fatal(err)
		}
		header, _, err := readMessageHeader(wire)
		if err != nil || header.Get(field) != header.Get("From") || header.Get(field) == "" {
			t.Errorf("%s=%q from=%q err=%v", field, header.Get(field), header.Get("From"), err)
		}
	}
}

func BenchmarkSubmissionRecipients(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(b, a)
	if _, err := a.db.Exec("UPDATE users SET role='user' WHERE id=?", s.user.ID); err != nil {
		b.Fatal(err)
	}
	if err := s.Mail(s.mailbox.Address, nil); err != nil {
		b.Fatal(err)
	}
	recipients := make([]string, 100)
	for i := range recipients {
		recipients[i] = newID("rcpt") + "@example.test"
	}
	calls.Store(0)
	for b.Loop() {
		s.recipients = s.recipients[:0]
		for _, to := range recipients {
			if err := s.Rcpt(to, nil); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestSubmissionRecipientRefreshesRoleLimitsAndPermission(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	if err := s.Mail(s.mailbox.Address, nil); err != nil {
		t.Fatal(err)
	}
	check := func(to string, want int64) {
		t.Helper()
		calls.Store(0)
		if err := s.Rcpt(to, nil); err != nil || calls.Load() != want {
			t.Fatalf("RCPT %s SQL=%d want %d err=%v", to, calls.Load(), want, err)
		}
	}
	check("first@example.test", 1)
	if _, err := a.db.Exec("UPDATE users SET role='user' WHERE id=?", s.user.ID); err != nil {
		t.Fatal(err)
	}
	limits := defaultPermissionLimits()
	limits.SMTPDailyLimit = 17
	limits.MaxAttachmentMB = 3
	if _, err := a.db.Exec("UPDATE permission_groups SET limits_json=? WHERE id=?", encodePermissionLimits(limits), PermissionGroupRegular); err != nil {
		t.Fatal(err)
	}
	check("second@example.test", 2)
	if s.user.Role != "user" || s.user.Limits.SMTPDailyLimit != 17 || s.user.Limits.MaxAttachmentMB != 3 {
		t.Fatalf("stale role or limits: %s %+v", s.user.Role, s.user.Limits)
	}
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id=?", PermissionGroupRegular); err != nil {
		t.Fatal(err)
	}
	var smtpErr *smtpserver.SMTPError
	if err := s.Rcpt("third@example.test", nil); !errors.As(err, &smtpErr) || smtpErr.Code != 535 || s.user != nil || len(s.recipients) != 0 {
		t.Fatalf("revoked RCPT: err=%v recipients=%v", err, s.recipients)
	}
}

func TestSubmissionLocalReplayChecksActualEnvelopeAfterSentDeletion(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test"; c.CatchAllEnabled = true })
	s := submissionEnvelopeSession(t, a)
	s.user.Role = "user"
	s.user.Limits.SMTPDailyLimit = 10
	for _, rcpt := range []string{s.mailbox.Address, "unknown@blue-mail.local"} {
		mid := "<local-" + newID("message") + "@example.test>"
		const headerOnly = "header-only@example.test"
		raw := submissionRaw(s.mailbox.Address, headerOnly, mid)
		submit := func(address string) error {
			return a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, []string{address}, strings.NewReader(raw))
		}
		if err := submit(rcpt); err != nil {
			t.Fatal(err)
		}
		sentID, _, _, _, _ := sentCopyForTest(t, a, s.mailbox.ID, mid)
		for _, deleted := range []bool{false, true} {
			if deleted {
				if err := a.deleteMessage(t.Context(), sentID); err != nil {
					t.Fatal(err)
				}
			}
			calls.Store(0)
			if err := submit(rcpt); err != nil || calls.Load() != 1 {
				t.Errorf("replay %q deleted=%v SQL=%d err=%v", rcpt, deleted, calls.Load(), err)
			}
			calls.Store(0)
			var smtpErr *smtpserver.SMTPError
			if err := submit(headerOnly); !errors.As(err, &smtpErr) || smtpErr.Code != 554 || calls.Load() != 1 {
				t.Errorf("header-only RCPT for %q deleted=%v SQL=%d err=%v", rcpt, deleted, calls.Load(), err)
			}
		}
	}
	var charges, jobs, queued int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM smtp_send_events WHERE mailbox_id=?),(SELECT COUNT(*) FROM local_delivery_jobs),(SELECT COUNT(*) FROM send_queue)", s.mailbox.ID).Scan(&charges, &jobs, &queued); err != nil || charges != 2 || jobs != 2 || queued != 0 {
		t.Fatalf("charges=%d jobs=%d relay=%d err=%v", charges, jobs, queued, err)
	}
}

func TestSubmissionLocalEnvelopeLifetime(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.CatchAllEnabled = true })
	s := submissionEnvelopeSession(t, a)
	const mid = "<local-lifetime@example.test>"
	rcpts := []string{s.mailbox.Address, "unknown@blue-mail.local"}
	raw := submissionRaw(s.mailbox.Address, rcpts[0], mid)
	submit := func() error {
		return a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, rcpts, strings.NewReader(raw))
	}
	if _, err := a.db.Exec("CREATE TRIGGER block_local BEFORE INSERT ON local_delivery_jobs BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
		t.Fatal(err)
	}
	if err := submit(); err == nil {
		t.Fatal("accepted failed handoff")
	}
	check := func(want int) {
		t.Helper()
		var got int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM local_submission_envelopes WHERE message_id=?", mid).Scan(&got); err != nil || got != want {
			t.Fatalf("envelopes=%d want=%d err=%v", got, want, err)
		}
	}
	check(0)
	if _, err := a.db.Exec("DROP TRIGGER block_local"); err != nil {
		t.Fatal(err)
	}
	if err := submit(); err != nil {
		t.Fatal(err)
	}
	check(1)
	for i, target := range []string{s.mailbox.ID, localCatchAllJobTarget} {
		if _, err := a.db.Exec("DELETE FROM local_delivery_jobs WHERE target_mailbox_id=?", target); err != nil {
			t.Fatal(err)
		}
		check(1 - i)
	}
}

func TestSubmissionDuplicateRcptRechecksSession(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	if err := s.Mail(s.mailbox.Address, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Rcpt("person@example.test", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE users SET disabled=1 WHERE id=?", s.user.ID); err != nil {
		t.Fatal(err)
	}
	var smtpErr *smtpserver.SMTPError
	if err := s.Rcpt("Person@example.test", nil); !errors.As(err, &smtpErr) || smtpErr.Code != 535 {
		t.Fatalf("duplicate RCPT after disable: %v", err)
	}
	if len(s.recipients) != 0 || s.mailFrom != "" || s.user != nil || s.mailbox != nil {
		t.Fatal("disabled session retained envelope or authentication")
	}
}

func TestSubmissionRelayEnvelopeSurvivesAuditFailure(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	const mid = "<lost-audit@example.test>"
	const alias = "alias@blue-mail.local"
	const dest = "expanded@example.test"
	const headerOnly = "header-only@example.test"
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec("INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at) VALUES(?,?,?,?,1,?,?)", newID("als"), s.mailbox.DomainID, alias, dest, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	submit := func(rcpts ...string) error {
		raw := submissionRaw(s.mailbox.Address, headerOnly, mid)
		return a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, rcpts, strings.NewReader(raw))
	}
	const old = "old@example.test"
	if err := submit(old); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE send_queue SET status='failed'; CREATE TRIGGER deny_accepted BEFORE INSERT ON send_audit_events WHEN NEW.event='accepted' BEGIN SELECT RAISE(ABORT,'offline'); END`); err != nil {
		t.Fatal(err)
	}
	if err := submit(alias, s.mailbox.Address); err != nil {
		t.Fatal(err)
	}
	id, _, _, _, _ := sentCopyForTest(t, a, s.mailbox.ID, mid)
	if err := a.deleteMessage(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	for _, rcpt := range []string{alias, s.mailbox.Address} {
		if err := submit(rcpt); err != nil {
			t.Errorf("accepted envelope %s: %v", rcpt, err)
		}
	}
	for _, rcpt := range []string{old, headerOnly, dest} {
		var smtpErr *smtpserver.SMTPError
		if err := submit(rcpt); !errors.As(err, &smtpErr) || smtpErr.Code != 554 {
			t.Errorf("new recipient %s: %v", rcpt, err)
		}
	}
}

func BenchmarkSubmissionAliasFanout(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	s := submissionEnvelopeSession(b, a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	seedSubmissionAliasFanout(b, a, s.mailbox)
	calls.Store(0)
	for b.Loop() {
		s.recipients = nil
		if err := s.Rcpt("list@blue-mail.local", nil); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func seedSubmissionAliasFanout(tb testing.TB, a *App, mb *Mailbox) {
	tb.Helper()
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<100)
 INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at)
 SELECT 'alias-'||i,?,'alias-'||i||'@blue-mail.local','user@domain-'||i||'.test',1,?,? FROM seq`, mb.DomainID, stamp, stamp); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at)
 SELECT 'list',?,'list@blue-mail.local',group_concat(source,','),1,?,? FROM (SELECT source FROM aliases WHERE domain_id=? AND id LIKE 'alias-%' ORDER BY id)`, mb.DomainID, stamp, stamp, mb.DomainID); err != nil {
		tb.Fatal(err)
	}
}

func TestSubmissionAliasFanoutBatchesDomainsAndRechecksRoutes(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	s := submissionEnvelopeSession(t, a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	seedSubmissionAliasFanout(t, a, s.mailbox)
	calls.Store(0)
	if err := s.Rcpt("list+tag@blue-mail.local", nil); err != nil || calls.Load() != 4 {
		t.Fatalf("RCPT err=%v SQL=%d", err, calls.Load())
	}
	plan, err := a.resolveLocalDelivery(t.Context(), s.recipients)
	if err != nil || len(plan.External) != 100 || plan.External[0] != "user@domain-1.test" || plan.External[1] != "user@domain-10.test" || plan.External[99] != "user@domain-99.test" {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	if _, err := a.db.Exec(`UPDATE aliases SET destination='list@blue-mail.local' WHERE id='alias-10'`); err != nil {
		t.Fatal(err)
	}
	plan, err = a.resolveLocalDelivery(t.Context(), s.recipients)
	if err != nil || len(plan.External) != 99 || len(plan.Missing) != 1 || plan.Missing[0] != "alias-10@blue-mail.local" {
		t.Fatalf("changed plan=%+v err=%v", plan, err)
	}
}

func TestSubmissionAliasDepthBoundary(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM seq WHERE i<20)
 INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at)
 SELECT 'level-'||i,?,'level-'||i||'@blue-mail.local',CASE WHEN i=20 THEN 'Admin@blue-mail.local,Last@away.test' ELSE 'level-'||(i+1)||'@blue-mail.local' END,1,?,? FROM seq`, mb.DomainID, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	plan, err := a.resolveLocalDelivery(t.Context(), []string{"level-0@blue-mail.local"})
	if err != nil || len(plan.External) != 1 || plan.External[0] != "Last@away.test" || len(plan.Missing) != 1 || plan.Missing[0] != mb.Address || len(plan.Targets) != 0 {
		t.Fatalf("depth limit: plan=%+v err=%v", plan, err)
	}
	plan, err = a.resolveLocalDelivery(t.Context(), []string{"level-1@blue-mail.local"})
	if err != nil || len(plan.External) != 1 || len(plan.Missing) != 0 || !plan.Targets[mb.ID] {
		t.Fatalf("at limit: plan=%+v err=%v", plan, err)
	}
}

func TestSubmissionRecipientCollectionIsCommandScoped(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	a.updateConfig(func(c *Config) { c.CatchAllEnabled = false; c.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	if err := s.Mail(s.mailbox.Address, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO domain_collections(domain_id,target_mailbox_id,updated_at) VALUES(?,?,?)", s.mailbox.DomainID, s.mailbox.ID, queueTimestamp(a.now())); err != nil {
		t.Fatal(err)
	}
	const recipient = "missing@blue-mail.local"
	calls.Store(0)
	if err := s.Rcpt(recipient, nil); err != nil || calls.Load() != 2 {
		t.Fatalf("collection RCPT err=%v SQL=%d", err, calls.Load())
	}
	if _, err := a.db.Exec("DELETE FROM domain_collections WHERE domain_id=?", s.mailbox.DomainID); err != nil {
		t.Fatal(err)
	}
	var smtpErr *smtpserver.SMTPError
	if err := s.Rcpt("another@blue-mail.local", nil); !errors.As(err, &smtpErr) || smtpErr.Code != 550 {
		t.Fatalf("missing RCPT after collection removal: %v", err)
	}
	raw := submissionRaw(s.mailbox.Address, recipient, "<collection-changed@example.test>")
	if err := s.Data(strings.NewReader(raw)); !errors.As(err, &smtpErr) || smtpErr.Code != 451 {
		t.Fatalf("DATA after collection removal: %v", err)
	}
	var jobs int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM local_delivery_jobs)+(SELECT COUNT(*) FROM send_queue)").Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("jobs=%d err=%v", jobs, err)
	}
}

func TestSubmissionArchivesVisibleAndBlindRecipients(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	const blind = "private@example.test"
	for _, tc := range []struct {
		name, headers, to, cc string
		recipients            []string
	}{
		{"blind-only", "Bcc: " + blind, "", "", []string{blind}},
		{"group", "To: undisclosed-recipients:;", "", "", []string{blind}},
		{"repeated", "To: A@example.test\r\nTo: B@example.test, a@example.test\r\nCc: C@example.test\r\nCc: D@example.test\r\nBcc: " + blind, "A@example.test,B@example.test", "C@example.test,D@example.test", []string{"A@example.test", "B@example.test", "C@example.test", "D@example.test", blind}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "<" + tc.name + "@example.test>"
			raw := "From: " + s.mailbox.Address + "\r\nMessage-ID: " + id + "\r\n" + tc.headers + "\r\n\r\nhello"
			if err := s.Mail(s.mailbox.Address, nil); err != nil {
				t.Fatal(err)
			}
			for _, rcpt := range tc.recipients {
				if err := s.Rcpt(rcpt, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Data(strings.NewReader(raw)); err != nil {
				t.Fatal(err)
			}
			var to, cc, bcc, mime, rcpts string
			if err := a.db.QueryRow(`SELECT m.to_addrs,m.cc_addrs,m.bcc_addrs,q.mime_base64,q.recipients_json FROM messages m JOIN send_queue q ON q.sent_message_id=m.id WHERE q.message_id=?`, id).Scan(&to, &cc, &bcc, &mime, &rcpts); err != nil {
				t.Fatal(err)
			}
			if strings.Join(jsonDecodeSlice(to), ",") != tc.to || strings.Join(jsonDecodeSlice(cc), ",") != tc.cc || strings.Join(jsonDecodeSlice(bcc), ",") != blind {
				t.Errorf("sent to=%s cc=%s bcc=%s", to, cc, bcc)
			}
			wire, err := base64.StdEncoding.DecodeString(mime)
			if err != nil || strings.Contains(string(wire), blind) || strings.Contains(strings.ToLower(string(wire)), "bcc:") || strings.Join(jsonDecodeSlice(rcpts), ",") != strings.Join(tc.recipients, ",") {
				t.Fatalf("relay envelope=%s, wire=%q err=%v", rcpts, wire, err)
			}
		})
	}
}

func TestSubmissionRejectsConflictingMessageIDsBeforeReplay(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	const recipient = "user@example.test"
	const oldID = "<original@example.test>"
	const newID = "<replacement@example.test>"
	submit := func(id string, extra ...string) error {
		t.Helper()
		if err := s.Mail(s.mailbox.Address, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.Rcpt(recipient, nil); err != nil {
			t.Fatal(err)
		}
		return s.Data(strings.NewReader(submissionRaw(s.mailbox.Address, recipient, id, extra...)))
	}
	if err := submit(oldID); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"mEsSaGe-Id: " + oldID, "Message-ID: ", "Message-ID: <another@example.test>"} {
		err := submit(newID, field)
		var reply *smtpserver.SMTPError
		if !errors.As(err, &reply) || reply.Code != 554 || reply.EnhancedCode != (smtpserver.EnhancedCode{5, 6, 0}) || !strings.Contains(reply.Message, "Message-ID") {
			t.Errorf("conflicting %q got %v", field, err)
		}
	}
	var rows, copies int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM send_queue WHERE mailbox_id=?),(SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?)", s.mailbox.ID, s.mailbox.ID, newID).Scan(&rows, &copies); err != nil || rows != 1 || copies != 0 {
		t.Fatalf("queued=%d new copies=%d err=%v", rows, copies, err)
	}
	// Some clients repeat the same field. Collapse identical values and keep the
	// usual generated identifier when no value was supplied.
	if err := submit(newID, "Message-Id:  "+newID+"  "); err != nil {
		t.Fatal(err)
	}
	if err := submit(""); err != nil {
		t.Fatal(err)
	}
	var encoded string
	if err := a.db.QueryRow("SELECT mime_base64 FROM send_queue WHERE message_id=?", newID).Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	wire, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	headers, _, err := readMessageHeader(wire)
	if err != nil || strings.Join(headers.Values("Message-Id"), ",") != newID {
		t.Fatalf("headers=%v err=%v", headers, err)
	}
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue WHERE mailbox_id=? AND message_id<>''", s.mailbox.ID).Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("queued=%d err=%v", rows, err)
	}
}
