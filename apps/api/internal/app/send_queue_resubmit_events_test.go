package app

import (
	"context"
	"testing"
	"time"
)

// 同一 Message-ID 重投会复用同一 send_queue 行并刷新收件人/报文。上一轮按
// 收件人写的 delivery_events（queue_id 关联）如果不清，重投到新收件人后状态
// 接口仍会报旧地址被拒收，把一封已全部投递的信显示成 partial。
func TestResubmittedQueueRowClearsStaleDeliveryEvents(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	var userID string
	if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	base := sendQueueInput{
		UserID: userID, MailboxID: mailboxID, SentMessageID: "sent-resubmit",
		MessageID: "<resubmit-events@example.test>", Source: sendSourceSubmission,
		MailFrom: "admin@blue-mail.local", HeaderFrom: "admin@blue-mail.local",
		MIMEBytes: []byte("From: admin@blue-mail.local\r\n\r\nbody"), Now: now,
	}
	first := base
	first.Recipients = []string{"bad@example.test"}
	queueID, err := a.enqueueSend(ctx, first)
	if err != nil || queueID == "" {
		t.Fatalf("first enqueue id=%q err=%v", queueID, err)
	}
	stamp := now.Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, newID("dev"), "smtp-reject:stale", "smtp", queueID, "sent-resubmit", base.MessageID, "bad@example.test", "rejected", "550 no such user", stamp, stamp); err != nil {
		t.Fatal(err)
	}

	second := base
	second.Recipients = []string{"good@example.test"}
	second.MIMEBytes = []byte("From: admin@blue-mail.local\r\n\r\nnew body")
	againID, err := a.enqueueSend(ctx, second)
	if err != nil {
		t.Fatalf("second enqueue: %v", err)
	}
	if againID != queueID {
		t.Fatalf("resubmit created a new queue row: %q != %q", againID, queueID)
	}
	var events int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_events WHERE queue_id=?`, queueID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Fatalf("stale delivery events survived resubmit: %d", events)
	}
	var recipients string
	if err := a.db.QueryRowContext(ctx, `SELECT recipients_json FROM send_queue WHERE id=?`, queueID).Scan(&recipients); err != nil {
		t.Fatal(err)
	}
	if recipients != `["good@example.test"]` {
		t.Fatalf("recipients=%s, want the resubmitted recipient", recipients)
	}
}
