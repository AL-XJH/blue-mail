package app

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 客户端没收到 250 会用同一 Message-ID 重投。以前「是否已发出」只看本邮箱
// Sent 目录：用户把 Sent 副本移动/删除后，重投会新插一份 Sent 并重新入队，
// 收件人收到两封。队列行（delivered/queued/sending）才是权威记录。
func TestResubmissionAfterSentCopyMovedDoesNotResend(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	ctx := context.Background()
	user, mb, err := a.authenticateSubmission(ctx, "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		t.Fatal(err)
	}
	const messageID = "<moved-sent-copy@example.test>"
	raw := submissionRaw(mb.Address, "person@example.test", messageID)
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"person@example.test"}, strings.NewReader(raw)); err != nil {
		t.Fatalf("first submit: %v", err)
	}
	// 模拟首次投递成功（worker 不跑，直接落最终状态）并清掉报文。
	stamp := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status='delivered',delivered_at=?,mime_base64='',updated_at=? WHERE mailbox_id=? AND message_id=?`, stamp, stamp, mb.ID, messageID); err != nil {
		t.Fatal(err)
	}
	// 用户把已发送副本移到存档；Sent 去重键不会跟着移动。
	archiveID, err := a.ensureFolder(ctx, mb.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET folder_id=? WHERE mailbox_id=? AND message_id=?`, archiveID, mb.ID, messageID); err != nil {
		t.Fatal(err)
	}

	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"person@example.test"}, strings.NewReader(raw)); err != nil {
		t.Fatalf("resubmit after moving Sent: %v", err)
	}
	var copies int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?`, mb.ID, messageID).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if copies != 1 {
		t.Fatalf("resubmit created %d copies of the message, want 1", copies)
	}
	var status string
	if err := a.db.QueryRowContext(ctx, `SELECT status FROM send_queue WHERE mailbox_id=? AND message_id=?`, mb.ID, messageID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != sendQueueStatusDelivered {
		t.Fatalf("queue status=%q after resubmit, want delivered (old code requeued it)", status)
	}
}
