package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The SMTP result can be recovered more than once after a queue write fails.
func TestStatusWebhookSMTPRejectionsSurviveRecovery(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setRcptCode("Bad@example.test", 550)
	a, id := queueFixture(t, smtp)
	_, mb := defaultAdminUserAndMailbox(t, a)
	received := make(chan DeliveryEvent, 10)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var env struct {
			Type string
			Data DeliveryEvent
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			t.Error(err)
		}
		if env.Type == "delivery.rejected" {
			received <- env.Data
		}
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	a.updateConfig(func(c *Config) {
		c.StatusWebhookURL = receiver.URL
		c.StatusWebhookSecret = "test-secret"
		c.StatusWebhookAllowPrivateHosts = true
	})
	if _, err := a.db.Exec(`UPDATE send_queue SET recipients_json='["ok@example.test","Bad@example.test"]' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER fail_delivery BEFORE UPDATE OF delivered_at ON send_queue BEGIN SELECT RAISE(ABORT,'try later'); END`); err != nil {
		t.Fatal(err)
	}
	a.processSendQueueItem(t.Context(), id)
	if _, err := a.db.Exec("DROP TRIGGER fail_delivery"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE send_queue SET lease_until='' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != 1 || accepted != 1 {
		t.Fatalf("attempts=%v accepted=%d", attempts, accepted)
	}
	if err := a.processDueStatusWebhooks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(received) != 1 {
		t.Fatalf("got %d rejection callbacks, want one", len(received))
	}
	event := <-received
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM delivery_events e JOIN status_webhook_outbox w ON w.mailbox_id=? AND w.delivered_at IS NOT NULL AND w.event_type='delivery.rejected'
 WHERE e.id=? AND e.queue_id=? AND e.recipient=? AND e.external_id=?`, mb.ID, event.ID, id, event.Recipient, event.ExternalID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("callback not tied to sender and receipt: %+v count=%d err=%v", event, count, err)
	}
	if event.QueueID != id || event.Provider != "smtp" || event.Status != "rejected" || event.Recipient != "Bad@example.test" || !strings.Contains(event.Reason, "550") || event.OccurredAt.IsZero() {
		t.Fatalf("rejection=%+v", event)
	}
}

func TestStatusWebhookLocalDeliveryTracksSenderAndRollback(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.CatchAllEnabled = true; c.StatusWebhookURL = "https://example.test/status" })
	user, mb := defaultAdminUserAndMailbox(t, a)
	const mid = "<local-status@blue-mail.local>"
	recipients := []string{mb.Address, "one@blue-mail.local", "two@blue-mail.local"}
	if _, err := a.db.Exec(`CREATE TRIGGER fail_local_receipt BEFORE INSERT ON delivery_events WHEN NEW.recipient='two@blue-mail.local' BEGIN SELECT RAISE(ABORT,'unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.submitSMTPMessage(t.Context(), user, mb, mb.Address, recipients, strings.NewReader(submissionRaw(mb.Address, mb.Address, mid))); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		var total, matched int
		if err := a.db.QueryRow(`SELECT COUNT(*),COUNT(e.id) FROM status_webhook_outbox w LEFT JOIN delivery_events e
 ON e.id=json_extract(w.payload_json,'$.data.id') AND e.provider='local' AND e.status='delivered' AND e.rfc_message_id=?
 AND e.sent_message_id=json_extract(w.payload_json,'$.data.messageId') AND e.recipient=json_extract(w.payload_json,'$.data.recipient')
 AND w.mailbox_id=? WHERE w.event_type='delivery.delivered'`, mid, mb.ID).Scan(&total, &matched); err != nil || total != want || matched != want {
			t.Fatalf("local callbacks=%d matched=%d want=%d err=%v", total, matched, want, err)
		}
	}
	check(1)
	if _, err := a.db.Exec("DROP TRIGGER fail_local_receipt"); err != nil {
		t.Fatal(err)
	}
	var jobID string
	if err := a.db.QueryRow("SELECT id FROM local_delivery_jobs WHERE status='queued'").Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	now := a.now().Add(time.Hour)
	a.setNow(func() time.Time { return now })
	a.processLocalDelivery(t.Context(), jobID)
	check(3)
}

func TestStatusWebhookBatchesNewSMTPReceipts(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	insertQueueRowForTest(t, a, "batch-send", "failed", "YQ==", "", a.now())
	a.updateConfig(func(c *Config) { c.StatusWebhookURL = "https://example.test/status" })
	item := sendQueueItem{ID: "batch-send", MessageID: "<batch@example.test>"}
	record := func(n int, maxSQL int64) {
		t.Helper()
		calls.Store(0)
		if err := a.recordRejectedSendRecipients(t.Context(), item, smtpRejectionBatch(n)); err != nil {
			t.Fatal(err)
		}
		if got := calls.Load(); got > maxSQL {
			t.Errorf("%d recipients used %d SQL calls, want <=%d", n, got, maxSQL)
		}
		var total, distinctIDs, linked int
		if err := a.db.QueryRow(`SELECT COUNT(*),COUNT(DISTINCT w.id),COUNT(e.id)
 FROM status_webhook_outbox w LEFT JOIN delivery_events e ON e.id=json_extract(w.payload_json,'$.data.id')
 AND w.id=json_extract(w.payload_json,'$.id') AND json_extract(w.payload_json,'$.data.recipient')=e.recipient
 WHERE w.event_type='delivery.rejected'`).Scan(&total, &distinctIDs, &linked); err != nil || total != n || distinctIDs != n || linked != n {
			t.Fatalf("count=%d ids=%d linked=%d err=%v", total, distinctIDs, linked, err)
		}
	}
	record(100, 6)
	record(100, 2)
	record(105, 6)
}

func TestStatusWebhookBatchIsolatesOutboxFailure(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	insertQueueRowForTest(t, a, "bad-outbox", "failed", "YQ==", "", a.now())
	a.updateConfig(func(c *Config) { c.StatusWebhookURL = "https://example.test/status" })
	if _, err := a.db.Exec(`CREATE TRIGGER reject_one_webhook BEFORE INSERT ON status_webhook_outbox WHEN json_extract(NEW.payload_json,'$.data.recipient')='bad1@example.test' BEGIN SELECT RAISE(ABORT,'unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.recordRejectedSendRecipients(t.Context(), sendQueueItem{ID: "bad-outbox"}, smtpRejectionBatch(3)); err != nil {
		t.Fatal(err)
	}
	var receipts, hooks int
	if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM delivery_events WHERE queue_id='bad-outbox'),(SELECT COUNT(*) FROM status_webhook_outbox WHERE event_type='delivery.rejected')`).Scan(&receipts, &hooks); err != nil || receipts != 3 || hooks != 2 {
		t.Fatalf("receipts=%d notifications=%d err=%v", receipts, hooks, err)
	}
}

func TestStatusWebhookLocalRetryAfterSentDeletion(t *testing.T) {
	a, admin, sender := newAdminPaginationTest(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	recipient := createTestMailbox(t, admin, sender.DomainID, "retry-hook", "Retry", "", map[string]any{"userId": user.ID})
	a.updateConfig(func(c *Config) { c.StatusWebhookURL = "https://example.test/status"; c.SMTPHost = "smtp.example.test" })
	for _, name := range []string{"local", "mixed"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			mid := "<retry-" + name + "@example.test>"
			rcpts := []string{recipient.Address}
			if name == "mixed" {
				rcpts = append(rcpts, "external@example.test")
			}
			if _, err := a.db.Exec("CREATE TRIGGER defer_receipt BEFORE INSERT ON delivery_events BEGIN SELECT RAISE(ABORT,'unavailable'); END"); err != nil {
				t.Fatal(err)
			}
			if err := a.submitSMTPBytes(ctx, user, sender, sender.Address, rcpts, []byte(submissionRaw(sender.Address, recipient.Address, mid))); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("DROP TRIGGER defer_receipt"); err != nil {
				t.Fatal(err)
			}
			sent, _, _, _, _ := sentCopyForTest(t, a, sender.ID, mid)
			var job string
			if err := a.db.QueryRow("UPDATE local_delivery_jobs SET next_attempt_at='' WHERE source_id=? AND status='queued' RETURNING id", sent).Scan(&job); err != nil {
				t.Fatal(err)
			}
			if err := a.deleteMessage(ctx, sent); err != nil {
				t.Fatal(err)
			}
			a.processLocalDelivery(ctx, job)
			a.processLocalDelivery(ctx, job)
			var total, matched int
			err := a.db.QueryRow("SELECT COUNT(*),COUNT(w.id) FROM delivery_events e LEFT JOIN status_webhook_outbox w ON w.event_key='receipt:'||e.id AND w.mailbox_id=? AND w.event_type='delivery.delivered' WHERE e.sent_message_id=? AND e.provider='local' AND e.status='delivered'", sender.ID, sent).Scan(&total, &matched)
			if err != nil || total != 1 || matched != 1 {
				t.Fatalf("receipts=%d sender notifications=%d err=%v", total, matched, err)
			}
		})
	}
}
