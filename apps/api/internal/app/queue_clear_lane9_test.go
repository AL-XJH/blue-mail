package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLane9WebmailClearPreservesInFlightOpenAPISendAndAudit(t *testing.T) {
	a, webmail, mailbox := newAdminPaginationTest(t)
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) {
		c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false
	})
	token := createTestAPITokenWithScopes(t, webmail, "clear-queue", []string{"messages:send", "messages:read"})
	const recipient = "recipient@example.test"
	const path = "/api/open/v1/send"
	submit := func(subject, key string, want int) (*httptest.ResponseRecorder, openAPISendStatus) {
		t.Helper()
		payload := jsonEncode(map[string]any{"mailboxId": mailbox.ID, "to": []string{recipient}, "subject": subject, "text": "queue clear test"})
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		webmail.server.Config.Handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("submit %q HTTP %d, want %d", subject, w.Code, want)
		}
		var status openAPISendStatus
		if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		return w, status
	}
	_, active := submit("In flight", "active", http.StatusCreated)
	_, queued := submit("Waiting", "waiting", http.StatusCreated)
	if active.MessageID == "" || queued.MessageID == "" || active.MessageID == queued.MessageID || active.QueueID == "" || queued.QueueID == "" || active.QueueID == queued.QueueID {
		t.Fatal("expected two independently queued Sent copies")
	}

	data, reply, worker := make(chan struct{}), make(chan struct{}), make(chan struct{})
	smtp.mu.Lock()
	smtp.beforeReply = func() { close(data); <-reply }
	smtp.mu.Unlock()
	go func() {
		defer close(worker)
		a.processSendQueueItem(t.Context(), active.QueueID)
	}()
	finish := sync.OnceFunc(func() {
		close(reply)
		<-worker
		smtp.mu.Lock()
		smtp.beforeReply = nil
		smtp.mu.Unlock()
	})
	defer finish()
	select {
	case <-data:
	case <-worker:
		t.Fatal("worker stopped before SMTP DATA")
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not reach SMTP DATA")
	}

	type cleared struct {
		OK                         bool
		Canceled, Cleared, Sending int
	}
	filter := "?mailboxId=" + mailbox.ID
	clear := func(want cleared) {
		t.Helper()
		var got cleared
		if code := webmail.do(http.MethodPost, "/api/mail/send-queue/clear"+filter, nil, &got); code != http.StatusOK || got != want {
			t.Fatalf("clear HTTP %d, result %+v, want %+v", code, got, want)
		}
	}
	clear(cleared{OK: true, Canceled: 1, Cleared: 1, Sending: 1})
	var page struct {
		Items       []SendQueueEntry
		ActiveCount int
		Total       int
	}
	if code := webmail.do(http.MethodGet, "/api/mail/send-queue"+filter, nil, &page); code != http.StatusOK || page.ActiveCount != 1 || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != active.QueueID || page.Items[0].Status != "sending" {
		t.Fatalf("queue HTTP %d, active=%d total=%d rows=%d", code, page.ActiveCount, page.Total, len(page.Items))
	}
	w, replay := submit("In flight", "active", http.StatusOK)
	if w.Header().Get("Idempotency-Replayed") != "true" || replay.MessageID != active.MessageID || replay.QueueID != active.QueueID || replay.Status != "sending" {
		t.Fatalf("unexpected replay while SMTP is in flight: status=%q queue=%q", replay.Status, replay.QueueStatus)
	}
	finish()
	_, replay = submit("In flight", "active", http.StatusOK)
	if replay.Status != "relayed" || replay.QueueStatus != "delivered" || replay.MessageID != active.MessageID || replay.QueueID != active.QueueID || replay.AttemptCount != 1 {
		t.Fatalf("unexpected replay after SMTP accepted: status=%q queue=%q attempts=%d", replay.Status, replay.QueueStatus, replay.AttemptCount)
	}
	clear(cleared{OK: true, Cleared: 1})

	for _, tc := range []struct {
		status openAPISendStatus
		final  string
	}{
		{active, "delivered"},
		{queued, "canceled"},
	} {
		var audit struct{ Items []SendAuditEvent }
		if code := webmail.do(http.MethodGet, "/api/admin/send-audit?queueId="+tc.status.QueueID+"&source=open_api", nil, &audit); code != http.StatusOK {
			t.Fatalf("audit HTTP %d for %s", code, tc.final)
		}
		events := make(map[string]int)
		for _, e := range audit.Items {
			if e.QueueID != tc.status.QueueID || e.SentMessageID != tc.status.MessageID || e.MessageID != tc.status.RFCMessageID || e.MailboxID != mailbox.ID || e.Source != "open_api" || !slices.Equal(e.Recipients, []string{recipient}) {
				t.Fatalf("audit changed send identity: %+v", e)
			}
			events[e.Event]++
		}
		if len(events) != 3 || events["queued"] != 1 || events["accepted"] != 1 || events[tc.final] != 1 {
			t.Fatalf("audit for %s: %v", tc.final, events)
		}
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if attempts, accepted := smtp.snapshot(); accepted != 1 || len(attempts) != 1 || !slices.Equal(attempts[0].Rcpts, []string{recipient}) {
		t.Fatalf("SMTP accepted %d messages, attempts=%v", accepted, attempts)
	}
}
