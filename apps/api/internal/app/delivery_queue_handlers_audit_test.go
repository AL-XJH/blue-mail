package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestAdminDeliveryQueueSendAuditAndWebhook(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	a.updateConfig(func(c *Config) { c.StatusWebhookURL = "https://example.test/status" })
	user, mb := defaultAdminUserAndMailbox(t, a)
	const id = "audit-manual"
	const path = "/api/admin/delivery-queue/send/" + id
	insertQueueRowForTest(t, a, id, "failed", "c2VjcmV0", "451 private error", a.now())
	if _, err := a.db.Exec("UPDATE send_queue SET sent_message_id='mail_manual',source='open_api' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, suffix, event, status string }{
		{"POST", "/retry", "retry", "queued"},
		{"DELETE", "", "canceled", "canceled"},
	} {
		for _, want := range []int{http.StatusOK, http.StatusConflict} {
			var response map[string]any
			if code := admin.do(tc.method, path+tc.suffix, nil, &response); code != want {
				t.Fatalf("%s status=%d want=%d body=%v", tc.event, code, want, response)
			}
			if len(response) != 1 && want == 200 {
				t.Fatalf("unexpected admin response: %v", response)
			}
		}
		var count int
		var raw, auditID string
		err := a.db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(a.id),''), COALESCE(MAX(w.payload_json),'')
 FROM send_audit_events a JOIN status_webhook_outbox w ON w.event_key='audit:'||a.id AND w.mailbox_id=a.mailbox_id
 WHERE a.queue_id=? AND a.user_id=? AND a.event=? AND a.status=? AND w.event_type=?`, id, user.ID, tc.event, tc.status, "send."+tc.event).Scan(&count, &auditID, &raw)
		if err != nil || count != 1 {
			t.Fatalf("event=%s count=%d err=%v", tc.event, count, err)
		}
		var envelope struct {
			Type string
			Data SendAuditEvent
		}
		if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
			t.Fatal(err)
		}
		item := envelope.Data
		if envelope.Type != "send."+tc.event || item.ID != auditID || item.QueueID != id || item.MailboxID != mb.ID || item.SentMessageID != "mail_manual" || item.Source != "open_api" || item.Status != tc.status || item.Event != tc.event || strings.Join(item.Recipients, ",") != "person@example.test" || strings.Contains(raw, "c2VjcmV0") || strings.Contains(raw, "private error") {
			t.Fatalf("unexpected envelope %s", raw)
		}
	}
}

func TestAdminDeliveryQueueAuditFailureRollsBackMutation(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	insertQueueRowForTest(t, a, "rollback", "failed", "c2VjcmV0", "451", a.now())
	if _, err := a.db.Exec(`CREATE TRIGGER fail_manual_audit BEFORE INSERT ON send_audit_events BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, suffix string }{{"POST", "/retry"}, {"DELETE", ""}} {
		if code := admin.do(tc.method, "/api/admin/delivery-queue/send/rollback"+tc.suffix, nil, nil); code != 500 {
			t.Fatalf("%s status=%d", tc.method, code)
		}
		var state, body, reason string
		if err := a.db.QueryRow("SELECT status,mime_base64,last_error FROM send_queue WHERE id='rollback'").Scan(&state, &body, &reason); err != nil || state != "failed" || body != "c2VjcmV0" || reason != "451" {
			t.Fatalf("status=%s payload=%q reason=%q err=%v", state, body, reason, err)
		}
	}
}
