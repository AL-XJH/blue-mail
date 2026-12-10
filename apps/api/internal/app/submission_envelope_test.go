package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	smtpserver "github.com/emersion/go-smtp"
)

// submissionEnvelopeSession builds a session as go-smtp would after a successful
// AUTH, without spinning up a listener.
func submissionEnvelopeSession(t *testing.T, a *App) *submissionSession {
	t.Helper()
	user, mb, err := a.authenticateSubmission(context.Background(), "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		t.Fatalf("authenticateSubmission: %v", err)
	}
	hash, err := a.submissionMailboxAuthState(context.Background(), mb.ID)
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
func TestSubmissionRejectsRecipientTheQueueWouldDrop(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	for _, to := range []string{"person@bad_domain", "person@[192.0.2.1]", "person@example..test"} {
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
