package app

import (
	"encoding/base64"
	"fmt"

	"testing"
	"time"
)

func smtpRejectionBatch(n int) map[string]string {
	rejected := make(map[string]string, n)
	for i := range n {
		rejected[fmt.Sprintf("bad%d@example.test", i)] = fmt.Sprintf("550 unknown user %d", i)
	}
	return rejected
}

func BenchmarkSMTPRejectionReceipts(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	item := sendQueueItem{SentMessageID: "msg_reject", MessageID: "<reject@example.test>"}
	rejected := smtpRejectionBatch(100)
	for b.Loop() {
		item.ID = newID("snd")
		a.recordRejectedSendRecipients(b.Context(), item, rejected)
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM delivery_events WHERE sent_message_id=?", item.SentMessageID).Scan(&n); err != nil || n != b.N*len(rejected) {
		b.Fatalf("receipts=%d err=%v", n, err)
	}
}

func TestRecordRejectedSendRecipientsBatchedReplay(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	item := sendQueueItem{ID: "snd_batch", SentMessageID: "msg_batch", MessageID: "<batch@example.test>"}
	rejected := smtpRejectionBatch(100)
	for range 2 {
		calls.Store(0)
		a.recordRejectedSendRecipients(t.Context(), item, rejected)
		if n := calls.Load(); n != 2 {
			t.Fatalf("SQL calls=%d, want 2", n)
		}
	}
	rows, err := a.db.Query("SELECT recipient,reason FROM delivery_events WHERE queue_id=? AND sent_message_id=? AND rfc_message_id=? AND provider='smtp' AND status='rejected'", item.ID, item.SentMessageID, item.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var recipient, reason string
		if err := rows.Scan(&recipient, &reason); err != nil {
			t.Fatal(err)
		}
		if expected, ok := rejected[recipient]; !ok || expected != reason {
			t.Fatalf("unexpected receipt %q: %q", recipient, reason)
		}
		delete(rejected, recipient)
	}
	if rows.Err() != nil || len(rejected) != 0 {
		t.Fatalf("missing=%d err=%v", len(rejected), rows.Err())
	}
}

func TestRecordRejectedSendRecipientsIsolatesWriteFailure(t *testing.T) {
	a := newTestApp(t)
	if _, err := a.db.Exec(`CREATE TRIGGER reject_one BEFORE INSERT ON delivery_events WHEN NEW.recipient='bad1@example.test' BEGIN SELECT RAISE(ABORT,'broken row'); END`); err != nil {
		t.Fatal(err)
	}
	a.recordRejectedSendRecipients(t.Context(), sendQueueItem{ID: "snd_isolated"}, smtpRejectionBatch(3))
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM delivery_events WHERE queue_id='snd_isolated'").Scan(&n); err != nil || n != 2 {
		t.Fatalf("receipts=%d err=%v", n, err)
	}
}

func BenchmarkSendQueueEnqueue(b *testing.B) {
	for _, resubmit := range []bool{false, true} {
		b.Run(map[bool]string{false: "new", true: "resubmit"}[resubmit], func(b *testing.B) {
			a := benchNewApp(b)
			calls := countDeliverySQL(b, a)
			a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
			in := sendQueueInput{MessageID: "<original@example.test>", MailFrom: "sender@example.test", HeaderFrom: "sender@example.test", Recipients: []string{"dst@example.test"}, MIMEBytes: []byte("Subject: bench\r\n\r\nhello"), Source: sendSourceSubmission}
			if err := a.db.QueryRow("SELECT user_id,id FROM mailboxes ORDER BY created_at LIMIT 1").Scan(&in.UserID, &in.MailboxID); err != nil {
				b.Fatal(err)
			}
			var first string
			if resubmit {
				if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<30000)
 INSERT INTO delivery_events(id,external_id,provider,queue_id,recipient,status,occurred_at,created_at)
 SELECT 'event-'||i,'old-'||i,'smtp','other-'||i,'old@example.test','rejected',?,? FROM seq`, queueTimestamp(a.now()), queueTimestamp(a.now())); err != nil {
					b.Fatal(err)
				}
				var err error
				first, err = a.enqueueSend(b.Context(), in)
				if err != nil || first == "" {
					b.Fatalf("seed id=%q err=%v", first, err)
				}
			}
			calls.Store(0)
			for b.Loop() {
				if !resubmit {
					in.MessageID = "<" + newID("mail") + "@example.test>"
				}
				id, err := a.enqueueSend(b.Context(), in)
				if err != nil || id == "" || resubmit && id != first {
					b.Fatalf("id=%q err=%v", id, err)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func TestEnqueueSendReadsOnlyOnConflict(t *testing.T) {
	a := newTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	calls := countDeliverySQL(t, a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	in := sendQueueInput{UserID: user.ID, MailboxID: mb.ID, MessageID: "<enqueue@example.test>", Source: sendSourceSubmission, MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{"dst@example.test"}, MIMEBytes: []byte("first")}
	calls.Store(0)
	first, err := a.enqueueSend(t.Context(), in)
	if err != nil || first == "" || calls.Load() != 2 {
		t.Fatalf("new id=%q err=%v SQL=%d, want insert and audit", first, err, calls.Load())
	}
	in.MIMEBytes = []byte("second")
	calls.Store(0)
	second, err := a.enqueueSend(t.Context(), in)
	if err != nil || second != first || calls.Load() != 5 {
		t.Fatalf("resubmit id=%q err=%v SQL=%d", second, err, calls.Load())
	}
	var audit int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_audit_events WHERE queue_id=? AND event='queued'", first).Scan(&audit); err != nil || audit != 2 {
		t.Fatalf("audits=%d err=%v", audit, err)
	}
}

func seedDueSendQueue(tb testing.TB, a *App, n int) {
	tb.Helper()
	stamp := queueTimestamp(a.now())
	_, err := a.db.ExecContext(tb.Context(), `WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO send_queue(id,user_id,mailbox_id,source,mail_from,header_from,recipients_json,mime_base64,status,attempt_count,next_attempt_at,created_at,updated_at)
 SELECT printf('due-%06d',i),mb.user_id,mb.id,'submission',mb.address,mb.address,'[]','eA==',CASE WHEN i%2=0 THEN 'queued' ELSE 'failed' END,1,
 '2025-01-01T00:00:00.'||printf('%09d',i)||'Z',?,? FROM seq CROSS JOIN (SELECT id,user_id,address FROM mailboxes LIMIT 1) mb`, n, stamp, stamp)
	if err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkSendQueueDueIDs(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 10000)
	calls.Store(0)
	for b.Loop() {
		ids, err := a.dueSendQueueIDs(b.Context())
		if err != nil || len(ids) != 20 || ids[19] != "due-000020" {
			b.Fatalf("ids=%v err=%v", ids, err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestSendQueueDueIDsMergeAndSkipUnavailable(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	seedDueSendQueue(t, a, 50)
	now := queueTimestamp(a.now())
	a.setNow(func() time.Time { return parseTime(now) })
	for _, query := range []string{
		`UPDATE send_queue SET lease_until='2099-01-01T00:00:00.000000000Z' WHERE id<='due-000020'`,
		`UPDATE send_queue SET attempt_count=max_attempts WHERE id='due-000021'`,
		`UPDATE send_queue SET next_attempt_at='2099-01-01T00:00:00.000000000Z' WHERE id='due-000022'`,
		`UPDATE send_queue SET status='sending' WHERE id='due-000023'`,
		`UPDATE send_queue SET status='delivered' WHERE id='due-000024'`,
		`UPDATE send_queue SET status='canceled' WHERE id='due-000025'`,
	} {
		if _, err := a.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec("UPDATE send_queue SET lease_until=? WHERE id='due-000026'", now); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	ids, err := a.dueSendQueueIDs(t.Context())
	if err != nil || len(ids) != 20 || calls.Load() != 1 {
		t.Fatalf("ids=%v SQL=%d err=%v", ids, calls.Load(), err)
	}
	for i, id := range ids {
		if id != fmt.Sprintf("due-%06d", 26+i) {
			t.Fatalf("ordering: %v", ids)
		}
	}
}

func BenchmarkSendQueueExhaustedRetries(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 20020)
	if _, err := a.db.Exec("UPDATE send_queue SET status='failed',attempt_count=max_attempts WHERE id<='due-020000'"); err != nil {
		b.Fatal(err)
	}
	calls.Store(0)
	for b.Loop() {
		ids, err := a.dueSendQueueIDs(b.Context())
		if err != nil || len(ids) != 20 || ids[0] != "due-020001" || ids[19] != "due-020020" {
			b.Fatalf("ids=%v err=%v", ids, err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func BenchmarkSendQueueMIMEEncoding(b *testing.B) {
	raw := make([]byte, 6<<20)
	for _, tc := range []struct {
		name   string
		encode func([]byte) string
	}{
		{"EncodeToString", base64.StdEncoding.EncodeToString},
		{"queue", encodeSendQueueMIME},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			var encoded string
			for b.Loop() {
				encoded = tc.encode(raw)
			}
			if len(encoded) != base64.StdEncoding.EncodedLen(len(raw)) {
				b.Fatal("truncated MIME")
			}
		})
	}
}

func TestSendQueueMIMEEncoding(t *testing.T) {
	raw := make([]byte, (1<<20)+2)
	for i := range raw {
		raw[i] = byte(i * 17)
	}
	for _, size := range []int{0, 1, (24 << 10) - 1, 24 << 10, (24 << 10) + 1, (24 << 10) + 2, 1 << 20, (1 << 20) + 1, len(raw)} {
		if got := encodeSendQueueMIME(raw[:size]); got != base64.StdEncoding.EncodeToString(raw[:size]) {
			t.Errorf("MIME encoding differs for %d bytes", size)
		}
	}
}

// Old unknown-outcome rows can outlive their parking date with unused attempts.
func BenchmarkSendQueueUnknownOutcomes(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 10020)
	if _, err := a.db.Exec("UPDATE send_queue SET status='failed',last_error=CASE WHEN rowid%2=0 THEN ? ELSE ? END WHERE id<='due-010000'", unknownDeliveryReason, interruptedFinalReason); err != nil {
		b.Fatal(err)
	}
	calls.Store(0)
	for b.Loop() {
		ids, err := a.dueSendQueueIDs(b.Context())
		if err != nil || len(ids) != 20 || ids[0] != "due-010001" || ids[19] != "due-010020" {
			b.Fatalf("ids=%v err=%v", ids, err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}
