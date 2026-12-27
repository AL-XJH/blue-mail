package app

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func submissionRawWithBody(from, to, messageID, subject, body string, extra ...string) string {
	lines := []string{"From: " + from, "To: " + to, "Subject: " + subject}
	lines = append(lines, extra...)
	lines = append(lines,
		"Message-ID: "+messageID,
		"Date: Tue, 24 Jun 2025 10:00:00 +0000",
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=utf-8",
		"",
		body,
	)
	return strings.Join(lines, "\r\n")
}

func submissionRawWithAttachment(from, to, messageID, subject, body, filename, content string) string {
	const boundary = "lq-resubmit-boundary"
	return strings.Join([]string{
		"From: " + from,
		"To: " + to,
		"Subject: " + subject,
		"Message-ID: " + messageID,
		"Date: Tue, 24 Jun 2025 10:00:00 +0000",
		"MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="` + boundary + `"`,
		"",
		"--" + boundary,
		"Content-Type: text/plain; charset=utf-8",
		"",
		body,
		"--" + boundary,
		`Content-Type: application/pdf; name="` + filename + `"`,
		"Content-Transfer-Encoding: base64",
		`Content-Disposition: attachment; filename="` + filename + `"`,
		"",
		content,
		"--" + boundary + "--",
		"",
	}, "\r\n")
}

func markSendQueueFailedForTest(t *testing.T, a *App, mailboxID, messageID string) {
	t.Helper()
	stamp := a.now().UTC().Format(time.RFC3339Nano)
	res, err := a.db.ExecContext(context.Background(), `UPDATE send_queue SET status='failed',last_error='550 5.1.1 no such user',next_attempt_at=?,updated_at=? WHERE mailbox_id=? AND message_id=?`,
		stamp, stamp, mailboxID, messageID)
	if err != nil {
		t.Fatalf("mark send queue failed: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("mark send queue failed: updated %d rows, want 1", n)
	}
}

func sentCopyForTest(t *testing.T, a *App, mailboxID, messageID string) (id, subject, toJSON, bodyText, rawPath string) {
	t.Helper()
	sentFolderID, err := a.ensureFolder(context.Background(), mailboxID, "Sent")
	if err != nil {
		t.Fatalf("ensure Sent: %v", err)
	}
	if err := a.db.QueryRowContext(context.Background(), `SELECT id,subject,to_addrs,body_text,COALESCE(raw_path,'') FROM messages WHERE mailbox_id=? AND folder_id=? AND message_id=?`,
		mailboxID, sentFolderID, messageID).Scan(&id, &subject, &toJSON, &bodyText, &rawPath); err != nil {
		t.Fatalf("read Sent copy: %v", err)
	}
	return id, subject, toJSON, bodyText, rawPath
}

// 客户端在第一轮投递失败（全部收件人被 5xx 拒收）后，编辑收件人/正文并用
// 同一 Message-ID 重发。队列载荷会被 enqueueSend 刷新成新内容，但 Sent 副本
// 以前直接复用旧行，归档里留着第一次的收件人与正文——发出去的与保存的不是
// 同一封信。
func TestResubmitAfterFailureRefreshesSentCopy(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	mailRoot := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test"; cfg.MaildirRoot = mailRoot })
	ctx := context.Background()
	user, mb, err := a.authenticateSubmission(ctx, "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		t.Fatal(err)
	}
	const messageID = "<edited-resend@example.test>"
	first := submissionRawWithBody(mb.Address, "bad@example.test", messageID, "first subject", "first body")
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"bad@example.test"}, strings.NewReader(first)); err != nil {
		t.Fatalf("first submit: %v", err)
	}
	markSendQueueFailedForTest(t, a, mb.ID, messageID)

	second := submissionRawWithBody(mb.Address, "good@example.test", messageID, "edited subject", "second body")
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"good@example.test"}, strings.NewReader(second)); err != nil {
		t.Fatalf("resubmit after failure: %v", err)
	}

	_, subject, toJSON, bodyText, rawPath := sentCopyForTest(t, a, mb.ID, messageID)
	if subject != "edited subject" {
		t.Fatalf("Sent subject=%q, want the edited subject", subject)
	}
	to := jsonDecodeSlice(toJSON)
	if len(to) != 1 || to[0] != "good@example.test" {
		t.Fatalf("Sent recipients=%v, want [good@example.test]", to)
	}
	if !strings.Contains(bodyText, "second body") {
		t.Fatalf("Sent body=%q, want the resubmitted body", bodyText)
	}
	if rawPath == "" {
		t.Fatal("Sent copy has no raw maildir file")
	}
	raw, rerr := os.ReadFile(rawPath)
	if rerr != nil {
		t.Fatalf("read Sent raw file: %v", rerr)
	}
	if !strings.Contains(string(raw), "Subject: edited subject") {
		t.Fatalf("Sent maildir file still holds the first submission: %s", raw)
	}
	var status, recipientsJSON string
	if err := a.db.QueryRowContext(ctx, `SELECT status,recipients_json FROM send_queue WHERE mailbox_id=? AND message_id=?`, mb.ID, messageID).Scan(&status, &recipientsJSON); err != nil {
		t.Fatal(err)
	}
	if status != sendQueueStatusQueued {
		t.Fatalf("queue status=%q after resubmit, want queued", status)
	}
	if got := jsonDecodeSlice(recipientsJSON); len(got) != 1 || got[0] != "good@example.test" {
		t.Fatalf("queue recipients=%v, want [good@example.test]", got)
	}
	var copies int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?`, mb.ID, messageID).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if copies != 1 {
		t.Fatalf("resubmit left %d Sent copies, want 1", copies)
	}
}

// 重发时附件也要跟着换：旧附件行/文件不能留下，新附件要能被 Sent 副本下载。
func TestResubmitAfterFailureReplacesSentAttachments(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	ctx := context.Background()
	user, mb, err := a.authenticateSubmission(ctx, "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		t.Fatal(err)
	}
	const messageID = "<edited-resend-attachment@example.test>"
	first := submissionRawWithBody(mb.Address, "bad@example.test", messageID, "no attachment yet", "first body")
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"bad@example.test"}, strings.NewReader(first)); err != nil {
		t.Fatalf("first submit: %v", err)
	}
	markSendQueueFailedForTest(t, a, mb.ID, messageID)

	withAttachment := submissionRawWithAttachment(mb.Address, "good@example.test", messageID, "with invoice", "see attached", "invoice.pdf", "cGRmLWJ5dGVz")
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"good@example.test"}, strings.NewReader(withAttachment)); err != nil {
		t.Fatalf("resubmit with attachment: %v", err)
	}
	sentID, _, _, _, _ := sentCopyForTest(t, a, mb.ID, messageID)
	var filename, storagePath string
	if err := a.db.QueryRowContext(ctx, `SELECT filename,storage_path FROM attachments WHERE message_id=?`, sentID).Scan(&filename, &storagePath); err != nil {
		t.Fatalf("read Sent attachment: %v", err)
	}
	if filename != "invoice.pdf" {
		t.Fatalf("Sent attachment=%q, want invoice.pdf", filename)
	}
	if _, err := os.Stat(storagePath); err != nil {
		t.Fatalf("Sent attachment file missing: %v", err)
	}

	// 再把失败后的重发改成不带附件：旧附件行与文件都必须消失。
	markSendQueueFailedForTest(t, a, mb.ID, messageID)
	plain := submissionRawWithBody(mb.Address, "good@example.test", messageID, "attachment removed", "no attachment this time")
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"good@example.test"}, strings.NewReader(plain)); err != nil {
		t.Fatalf("resubmit without attachment: %v", err)
	}
	var attachmentRows int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachments WHERE message_id=?`, sentID).Scan(&attachmentRows); err != nil {
		t.Fatal(err)
	}
	if attachmentRows != 0 {
		t.Fatalf("Sent copy still has %d attachment row(s) after resubmitting without one", attachmentRows)
	}
	if _, err := os.Stat(storagePath); !os.IsNotExist(err) {
		t.Fatalf("old attachment file still on disk: stat err=%v", err)
	}
}

func TestResubmitFailedHandoffPreservesSentAndRetiresReplacedRelay(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port; c.MaildirRoot = root })
	s := submissionEnvelopeSession(t, a)
	s.user.Role = "user"
	s.user.Limits.SMTPDailyLimit = 10
	mb := s.mailbox
	const mid = "<replace-local@example.test>"
	submit := func(to, subject string) error {
		raw := submissionRawWithAttachment(mb.Address, to, mid, subject, "body", subject+".pdf", "YWJj")
		return a.submitSMTPMessage(t.Context(), s.user, mb, mb.Address, []string{to}, strings.NewReader(raw))
	}
	if err := submit("first@example.test", "original"); err != nil {
		t.Fatal(err)
	}
	markSendQueueFailedForTest(t, a, mb.ID, mid)
	id, _, _, _, rawPath := sentCopyForTest(t, a, mb.ID, mid)
	var oldFile string
	if err := a.db.QueryRow("SELECT storage_path FROM attachments WHERE message_id=?", id).Scan(&oldFile); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER block_local_resubmit BEFORE UPDATE ON send_queue BEGIN SELECT RAISE(ABORT,'queue unavailable'); END"); err != nil {
		t.Fatal(err)
	}
	if err := submit("replacement@example.test", "blocked"); err == nil {
		t.Fatal("accepted rejected job")
	}
	_, subject, _, _, afterPath := sentCopyForTest(t, a, mb.ID, mid)
	if subject != "original" || afterPath != rawPath {
		t.Errorf("changed Sent after rollback: %q %q", subject, afterPath)
	}
	if b, err := os.ReadFile(oldFile); err != nil || string(b) != "abc" {
		t.Errorf("old attachment lost: %v", err)
	}
	if ids, err := a.dueSendQueueIDs(t.Context()); err != nil || len(ids) != 1 {
		t.Fatalf("lost old relay: %v %v", ids, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_local_resubmit"); err != nil {
		t.Fatal(err)
	}
	if err := submit("replacement@example.test", "replacement"); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if attempts, _ := smtp.snapshot(); len(attempts) != 1 || len(attempts[0].Rcpts) != 1 || attempts[0].Rcpts[0] != "replacement@example.test" {
		t.Errorf("unexpected relay after replacement: %v", attempts)
	}
	var charges, jobs int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM smtp_send_events WHERE mailbox_id=?),(SELECT COUNT(*) FROM local_delivery_jobs WHERE source_id=? AND status='delivered')", mb.ID, id).Scan(&charges, &jobs); err != nil || charges != 2 || jobs != 0 {
		t.Errorf("charges=%d jobs=%d err=%v", charges, jobs, err)
	}
}
