package app

import (
	"errors"
	"strings"
	"testing"

	smtpserver "github.com/emersion/go-smtp"
)

// 发件人自己的邮箱满时，SMTP submission 以前把 errMailboxQuotaExceeded 落到
// 451 4.0.0；SMTP 客户端会把它当临时错误，反复重传整封（最多 35MB），
// 而且永远不知道原因是配额。现在映射成 552 5.2.2（mailbox full）。
func TestSubmissionMailboxQuotaExceededReturnsMailboxFull(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	session := submissionEnvelopeSession(t, a)
	session.mailFrom = session.mailbox.Address
	session.recipients = []string{"person@example.test"}

	if _, err := a.db.Exec(`UPDATE mailboxes SET quota_mb=1 WHERE id=?`, session.mailbox.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET size_bytes=1048576 WHERE mailbox_id=?`, session.mailbox.ID); err != nil {
		t.Fatal(err)
	}

	raw := submissionRaw(session.mailbox.Address, "person@example.test", "<quota-full@example.test>")
	err := session.Data(strings.NewReader(raw))
	var smtpErr *smtpserver.SMTPError
	if !errors.As(err, &smtpErr) {
		t.Fatalf("Data error=%v, want *smtpserver.SMTPError", err)
	}
	if smtpErr.Code != 552 || smtpErr.EnhancedCode != (smtpserver.EnhancedCode{5, 2, 2}) {
		t.Fatalf("code=%d enhanced=%v message=%q, want 552 5.2.2", smtpErr.Code, smtpErr.EnhancedCode, smtpErr.Message)
	}
	var queued int
	if err := a.db.QueryRow(`SELECT COUNT(1) FROM send_queue WHERE message_id=?`, "<quota-full@example.test>").Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("quota-rejected submission queued %d row(s)", queued)
	}
}
