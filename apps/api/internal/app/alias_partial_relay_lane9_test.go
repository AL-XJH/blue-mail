package app

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	smtpserver "github.com/emersion/go-smtp"
)

// One recipient is already at DATA, the other received 451 at RCPT. Changing
// the sender alias at this point must affect the next attempt only.
func TestLane9AliasChangeDuringPartialRelay(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false })
	aliases := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "routing", []string{"aliases:write"})}
	queue := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "queue", []string{"messages:read", "messages:manage"})}
	const route = "/api/open/v1/aliases"
	var alias Alias
	if code := aliases.do("POST", route, map[string]string{"domainId": box.DomainID, "source": "dispatch", "destination": box.Address}, &alias); code != 201 || alias.ID == "" || !alias.Enabled {
		t.Fatalf("create alias status=%d", code)
	}
	retarget := func(address string) {
		t.Helper()
		var changed Alias
		if code := aliases.do("POST", route+"/"+alias.ID, map[string]string{"destination": address}, &changed); code != 200 || changed.Destination != address || !changed.Enabled || changed.Source != alias.Source {
			t.Fatalf("retarget status=%d destination=%q", code, changed.Destination)
		}
	}
	const mid = "<partial-alias@example.test>"
	rcpts := []string{"delivered@example.test", "deferred@example.test"}
	smtp.setRcptCode(rcpts[1], 451)
	session := authenticateTestSubmissionSession(t, a)
	if err := session.Mail(alias.Source, nil); err != nil {
		t.Fatal(err)
	}
	for _, recipient := range rcpts {
		if err := session.Rcpt(recipient, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := session.Data(strings.NewReader(submissionRaw(alias.Source, strings.Join(rcpts, ", "), mid))); err != nil {
		t.Fatal(err)
	}
	entry := func() SendQueueEntry {
		t.Helper()
		var page struct{ Items []SendQueueEntry }
		if code := admin.do("GET", "/api/mail/send-queue", nil, &page); code != 200 || len(page.Items) != 1 {
			t.Fatalf("queue status=%d rows=%d", code, len(page.Items))
		}
		item := page.Items[0]
		if item.MessageID != mid || item.SentMessageID == "" || item.MailFrom != alias.Source || item.MailboxID != box.ID {
			t.Fatal("wrong submission identity")
		}
		return item
	}
	initial := entry()
	path := "/api/open/v1/send/" + initial.SentMessageID
	// The fake relay signals after reading all the MIME bytes, before the 250.
	data, reply, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(reply) })
	smtp.mu.Lock()
	smtp.beforeReply = sync.OnceFunc(func() { close(data); <-reply })
	smtp.mu.Unlock()
	go func() { defer close(done); a.processSendQueueItem(t.Context(), initial.ID) }()
	defer func() { release(); <-done }()
	select {
	case <-data:
	case <-done:
		t.Fatal("worker stopped before DATA")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for DATA")
	}
	retarget("other@example.test")
	release()
	<-done
	partial := entry()
	if partial.Status != "failed" || partial.RetryState != "scheduled" || !slices.Equal(partial.Recipients, rcpts[1:]) {
		t.Fatalf("partial relay status=%s retry=%s recipients=%v", partial.Status, partial.RetryState, partial.Recipients)
	}
	var smtpErr *smtpserver.SMTPError
	if err := session.Mail(alias.Source, nil); !errors.As(err, &smtpErr) || smtpErr.Code != 553 {
		t.Fatalf("old session after retarget: %v", err)
	}
	smtp.setRcptCode(rcpts[1], 250)
	// Make the automatic retry due, without touching queue state directly.
	a.setNow(func() time.Time { return partial.NextAttemptAt.Add(time.Second) })
	drain := func() {
		t.Helper()
		if err := a.processDueSendQueue(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	blocked := entry()
	if blocked.Status != "failed" || blocked.RetryState != "terminal" || !blocked.Retryable || !blocked.PayloadAvailable || !slices.Equal(blocked.Recipients, rcpts[1:]) {
		t.Fatalf("withdrawn alias status=%s retry=%s recipients=%v", blocked.Status, blocked.RetryState, blocked.Recipients)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != 1 || accepted != 1 || !slices.Equal(attempts[0].Rcpts, rcpts) {
		t.Fatalf("unexpected attempts after retarget: %v accepted=%d", attempts, accepted)
	}
	retarget(box.Address)
	drain()
	if attempts, _ := smtp.snapshot(); len(attempts) != 1 {
		t.Fatal("terminal failure retried without user action")
	}
	var queued openAPISendStatus
	if code := queue.do("POST", path+"/retry", nil, &queued); code != 200 || queued.QueueID != initial.ID || queued.QueueStatus != "queued" || !slices.Equal(queued.Recipients, rcpts[1:]) {
		t.Fatalf("manual retry status=%d queue=%s recipients=%v", code, queued.QueueStatus, queued.Recipients)
	}
	drain()
	var result openAPISendStatus
	if code := queue.do("GET", path, nil, &result); code != 200 || result.Status != "relayed" || result.QueueID != initial.ID || result.MailboxAddress != box.Address {
		t.Fatalf("lookup status=%d result=%s mailbox=%s", code, result.Status, result.MailboxAddress)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != 2 || accepted != 2 || !slices.Equal(attempts[1].Rcpts, rcpts[1:]) {
		t.Fatalf("unexpected retry: %v accepted=%d", attempts, accepted)
	}
	var history struct{ AuditEvents []SendAuditEvent }
	if code := queue.do("GET", path+"/events", nil, &history); code != 200 {
		t.Fatal(code)
	}
	var failed, delivered int
	for _, event := range history.AuditEvents {
		switch event.Event {
		case sendAuditFailed:
			failed++
		case sendAuditDelivered:
			delivered++
		default:
			continue
		}
		if event.QueueID != initial.ID || event.MailFrom != alias.Source || !slices.Equal(event.Recipients, rcpts[1:]) {
			t.Fatalf("%s wrong audit envelope: sender=%s recipients=%v", event.Event, event.MailFrom, event.Recipients)
		}
	}
	if failed != 1 || delivered != 1 {
		t.Fatalf("audit failed=%d delivered=%d", failed, delivered)
	}
}
