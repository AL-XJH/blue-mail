package app

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	smtpserver "github.com/emersion/go-smtp"
	"github.com/go-chi/chi/v5"
)

// A partial SMTP success is followed by a lost DATA reply for the remaining
// recipient. Neither operator intervention nor a restart can undo either handoff.
func TestLane9PartialSubmissionLostReplyAcrossRestart(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, web, _ := newAdminPaginationTest(t)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false })
	session := submissionEnvelopeSession(t, a)
	const mid = "<partial-restart@example.test>"
	recipients := []string{"first@example.test", "blind@example.test"}
	from := session.mailbox.Address
	raw := submissionRaw(from, recipients[0], mid)
	submit := func(s *submissionSession, to []string) error {
		return s.app.submitSMTPMessage(t.Context(), s.user, s.mailbox, from, to, strings.NewReader(raw))
	}
	smtp.setRcptCode(recipients[1], 451)
	if err := submit(session, recipients); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	var list struct{ Items []SendQueueEntry }
	if code := web.do("GET", "/api/mail/send-queue", nil, &list); code != 200 || len(list.Items) != 1 {
		t.Fatalf("initial list code=%d rows=%d", code, len(list.Items))
	}
	item := list.Items[0]
	if item.MessageID != mid || item.SentMessageID == "" || item.Status != "failed" || !item.Retryable || item.AttemptCount != 1 || !slices.Equal(item.Recipients, recipients[1:]) {
		t.Fatalf("partial state=%s attempts=%d recipients=%v", item.Status, item.AttemptCount, item.Recipients)
	}

	// Let the worker finish its scheduled retry just before the admin's write.
	_, _, _, due := queueRow(t, a, item.ID)
	a.setNow(func() time.Time { return due.Add(time.Second) })
	smtp.setRcptCode(recipients[1], 250)
	smtp.setFinal(0)
	admin := interleaveBeforeTransaction(t, a, func() { a.processSendQueueItem(t.Context(), item.ID) })
	router := chi.NewRouter()
	router.Post("/api/admin/delivery-queue/{queueType}/{id}/retry", admin.handleAdminDeliveryQueueRetry)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, adminMutationRequest(session.user, "/api/admin/delivery-queue/send/"+item.ID+"/retry", ""))
	var conflict struct{ Reason string }
	if err := json.Unmarshal(w.Body.Bytes(), &conflict); err != nil || w.Code != 409 || conflict.Reason != "outcome_unknown" {
		t.Fatalf("admin retry status=%d reason=%s err=%v", w.Code, conflict.Reason, err)
	}
	status, n, reason, _ := queueRow(t, a, item.ID)
	if status != "failed" || n != 2 || !sendQueueFailureOutcomeUnknown(reason) {
		t.Fatalf("after retry status=%s attempts=%d reason=%q", status, n, reason)
	}
	if err := admin.db.Close(); err != nil {
		t.Fatal(err)
	}

	// A shorter audit retention period must not change duplicate detection.
	if _, err := a.db.Exec("DELETE FROM send_audit_events WHERE queue_id=?", item.ID); err != nil {
		t.Fatal(err)
	}
	api := &testClient{t: t, server: web.server, bearer: createTestAPITokenWithScopes(t, web, "restart", []string{"messages:read", "messages:manage"})}
	path := "/api/open/v1/send/" + item.SentMessageID
	if code := api.do("POST", path+"/retry", nil, nil); code != 409 {
		t.Fatalf("integration retry status=%d", code)
	}
	var canceled openAPISendStatus
	if code := api.do("POST", path+"/cancel", nil, &canceled); code != 200 || canceled.QueueID != item.ID || canceled.QueueStatus != "canceled" {
		t.Fatalf("cancel status=%d queue=%s", code, canceled.QueueStatus)
	}
	cfg := *a.config()
	web.server.Close()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	smtp.setFinal(250)
	restarted := newTestAppWithConfig(t, cfg)
	stopTestWorkers(restarted)
	fresh := submissionEnvelopeSession(t, restarted)
	if err := submit(fresh, recipients); err != nil {
		t.Fatalf("original blind recipient no longer recognized: %v", err)
	}
	var invalid *smtpserver.SMTPError
	if err := submit(fresh, []string{"other@example.test"}); !errors.As(err, &invalid) || invalid.Code != 554 {
		t.Fatalf("changed envelope: %v", err)
	}
	if err := restarted.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	attempts, accepted := smtp.snapshot()
	if len(attempts) != 2 || accepted != 1 || attempts[0].Final != 250 || !slices.Equal(attempts[0].Rcpts, recipients) || !attempts[1].Closed || !slices.Equal(attempts[1].Rcpts, recipients[1:]) {
		t.Fatalf("SMTP attempts=%v accepted=%d", attempts, accepted)
	}
	server, owner := testServerClient(t, restarted)
	api.server = server
	var history struct{ AuditEvents []SendAuditEvent }
	if code := api.do("GET", path+"/events", nil, &history); code != 200 || len(history.AuditEvents) != 1 || history.AuditEvents[0].Event != sendAuditCanceled || !slices.Equal(history.AuditEvents[0].Recipients, recipients[1:]) {
		t.Fatalf("after restart status=%d audit rows=%d", code, len(history.AuditEvents))
	}
	var after struct{ Items []SendQueueEntry }
	if code := owner.do("GET", "/api/mail/send-queue", nil, &after); code != 200 || len(after.Items) != 1 || after.Items[0].ID != item.ID || after.Items[0].Status != "canceled" || after.Items[0].PayloadAvailable || after.Items[0].Retryable || after.Items[0].AttemptCount != 2 {
		t.Fatalf("after replay status=%d queue rows=%d", code, len(after.Items))
	}
}
