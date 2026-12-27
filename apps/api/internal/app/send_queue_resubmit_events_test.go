package app

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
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

func TestResubmitPreservesDeliveryMarkerOnConflict(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "127.0.0.1" })
	user, mb := defaultAdminUserAndMailbox(t, a)
	in := sendQueueInput{UserID: user.ID, MailboxID: mb.ID, MessageID: "<guard@example.test>", Source: sendSourceSubmission, MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{"one@example.test"}, MIMEBytes: []byte("first"), Now: a.now().UTC()}
	id, err := a.enqueueSend(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.writeSendQueueDeliveredMarker(id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER skip_replacement BEFORE UPDATE ON send_queue BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	in.MIMEBytes = []byte("second")
	if _, err := a.enqueueSend(t.Context(), in); err != errSendQueueInFlight {
		t.Fatalf("conflict: %v", err)
	}
	if ok, err := a.hasSendQueueDeliveredMarker(id); err != nil || !ok {
		t.Fatalf("lost marker on conflict: ok=%v err=%v", ok, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER skip_replacement"); err != nil {
		t.Fatal(err)
	}
	var before, after string
	if err := a.db.QueryRow("SELECT updated_at FROM send_queue WHERE id=?", id).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := a.enqueueSend(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow("SELECT updated_at FROM send_queue WHERE id=?", id).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after <= before {
		t.Errorf("version did not advance at equal timestamps: %q -> %q", before, after)
	}
	if ok, err := a.hasSendQueueDeliveredMarker(id); err != nil || ok {
		t.Fatalf("replacement inherited old marker: ok=%v err=%v", ok, err)
	}
}

func TestSendQueueStaleLeaseCannotPublishRejections(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	const id = "snd_late_rejection"
	insertQueuedSendQueueRow(t, a, id)
	first, err := a.claimSendQueueItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE send_queue SET lease_until='' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	rejected := map[string]string{"person@example.com": "550 stale"}
	if err := a.recordRejectedSendRecipients(ctx, first, rejected); err == nil {
		t.Fatal("expired worker published a rejection before takeover")
	}
	if err := a.recoverStaleSendQueueItems(ctx); err != nil {
		t.Fatal(err)
	}
	current, err := a.claimSendQueueItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.recordRejectedSendRecipients(ctx, first, rejected); err == nil {
		t.Error("previous worker published a rejection after takeover")
	}
	rejected["person@example.com"] = "550 current"
	if err := a.recordRejectedSendRecipients(ctx, current, rejected); err != nil {
		t.Fatal(err)
	}
	var reason string
	if err := a.db.QueryRow("SELECT reason FROM delivery_events WHERE queue_id=?", id).Scan(&reason); err != nil || reason != "550 current" {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

func TestResubmitRollbackPreservesDeliveryMarker(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "127.0.0.1" })
	user, mb := defaultAdminUserAndMailbox(t, a)
	in := sendQueueInput{UserID: user.ID, MailboxID: mb.ID, MessageID: "<rollback-marker@example.test>", Source: sendSourceSubmission, MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{"one@example.test"}, MIMEBytes: []byte("first"), Now: a.now().UTC()}
	id, err := a.enqueueSend(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.writeSendQueueDeliveredMarker(id); err != nil {
		t.Fatal(err)
	}
	in.MIMEBytes = []byte("replacement")
	tx, err := a.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, resubmitted, err := a.enqueueSendTx(t.Context(), tx, in, base64.StdEncoding.EncodeToString(in.MIMEBytes)); err != nil || got != id || !resubmitted {
		_ = tx.Rollback()
		t.Fatalf("enqueue replacement id=%q resubmitted=%v err=%v", got, resubmitted, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.hasSendQueueDeliveredMarker(id); err != nil || !ok {
		t.Fatalf("rollback lost delivery marker: ok=%v err=%v", ok, err)
	}
}

func TestSendQueueIgnoresLegacyMarkerFromBeforeResubmission(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	const id = "snd_legacy_marker_resubmit"
	insertQueuedSendQueueRow(t, a, id)
	item, err := a.claimSendQueueItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	cutoff := a.now().UTC().Add(-time.Second)
	if _, err := a.db.ExecContext(ctx, "UPDATE send_queue SET marker_valid_after=? WHERE id=?", queueTimestamp(cutoff), id); err != nil {
		t.Fatal(err)
	}
	item.markerValidAfter = queueTimestamp(cutoff)
	if err := os.MkdirAll(filepath.Dir(a.sendQueueDeliveredMarkerPath(id)), 0o700); err != nil {
		t.Fatal(err)
	}
	oldMarker := cutoff.Add(-time.Second).Format(time.RFC3339Nano)
	if err := os.WriteFile(a.sendQueueDeliveredMarkerPath(id), []byte(oldMarker), 0o600); err != nil {
		t.Fatal(err)
	}
	if handled, err := a.recoverSendQueueMarker(ctx, item); err != nil || handled {
		t.Fatalf("stale legacy marker handled=%v err=%v", handled, err)
	}
	var status string
	if err := a.db.QueryRowContext(ctx, "SELECT status FROM send_queue WHERE id=?", id).Scan(&status); err != nil || status != sendQueueStatusSending {
		t.Fatalf("stale marker changed queue status to %q, err=%v", status, err)
	}

	newMarker := a.now().UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(a.sendQueueDeliveredMarkerPath(id), []byte(newMarker), 0o600); err != nil {
		t.Fatal(err)
	}
	if handled, err := a.recoverSendQueueMarker(ctx, item); err != nil || !handled {
		t.Fatalf("fresh legacy marker handled=%v err=%v", handled, err)
	}
	if err := a.db.QueryRowContext(ctx, "SELECT status FROM send_queue WHERE id=?", id).Scan(&status); err != nil || status != sendQueueStatusDelivered {
		t.Fatalf("fresh marker did not complete queue item, status=%q err=%v", status, err)
	}
}
