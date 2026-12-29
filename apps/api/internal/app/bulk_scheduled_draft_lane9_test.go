package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The combined mailbox view submitted both drafts before an autosave in
// another window. Both mailboxes happen to use the same client-side batch ID.
func TestLane9BulkTrashDuringScheduledDraftSave(t *testing.T) {
	a, client, first := draftConsistencyFixture(t)
	ctx := t.Context()
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false })
	owner, primary := defaultAdminUserAndMailbox(t, a)
	secondBox := createTestMailbox(t, client, primary.DomainID, "dispatch", "Dispatch", "", map[string]any{"userId": owner.ID})
	second := createBatchDraft(t, a, client, secondBox.ID)
	const batch = "dispatch-window"
	canceled := createScheduledBatch(t, a, client, first.MailboxID, first.ID, []string{"old-a@example.test", "old-b@example.test"}, batch)
	recipients := []string{"new-a@example.test", "new-b@example.test"}
	active := createScheduledBatch(t, a, client, second.MailboxID, second.ID, recipients, batch)

	// Hold the first lock until the other draft has been saved through the real
	// router. Waiting for a waiter ensures the handler has taken its snapshot.
	unlock := sync.OnceFunc(a.lockMaildirMessage(first.ID))
	defer unlock()
	body := jsonEncode(map[string]any{"action": "trash", "ids": []string{first.ID, second.ID}})
	req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(client.cookie)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); client.server.Config.Handler.ServeHTTP(rec, req) }()
	waitForMaildirLockWaiters(t, a, first.ID, 1)
	var edited MailMessage
	code := client.do("POST", "/api/mail/drafts/"+second.ID, map[string]any{
		"mailboxId": second.MailboxID, "baseModseq": second.IMAPModSeq, "to": recipients,
		"subject": "Revised dispatch", "text": "Use the corrected manifest",
		"attachments": []AttachmentInput{{Filename: "manifest.txt", ContentType: "text/plain", ContentBase64: "bmV3"}},
	}, &edited)
	unlock()
	<-done
	if code != http.StatusOK || edited.IMAPModSeq <= second.IMAPModSeq || len(edited.Attachments) != 1 {
		t.Fatalf("save status=%d modseq=%d parts=%d", code, edited.IMAPModSeq, len(edited.Attachments))
	}
	var receipt struct {
		OK              bool
		Updated         int
		Failed, Missing []string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil || rec.Code != 200 || receipt.OK || receipt.Updated != 1 || !slices.Equal(receipt.Failed, []string{second.ID}) || len(receipt.Missing) != 0 {
		t.Fatalf("trash status=%d receipt=%+v err=%v", rec.Code, receipt, err)
	}
	if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{first.ID: "Trash", second.ID: "Drafts"} {
		var detail MailMessage
		status := client.do("GET", "/api/mail/messages/"+id+"?markRead=0", nil, &detail)
		if status != 200 || detail.Folder != want {
			t.Fatalf("%s detail status=%d folder=%s want=%s", id, status, detail.Folder, want)
		}
		if id == second.ID && (detail.IMAPModSeq != edited.IMAPModSeq || detail.Subject != edited.Subject || len(detail.Attachments) != 1 || detail.Attachments[0].ID != edited.Attachments[0].ID) {
			t.Fatal("bulk move or rescan changed the edited draft")
		}
	}
	checkStatus := func(rows []ScheduledSend, want string) {
		t.Helper()
		for _, row := range rows {
			var status string
			var empty bool
			if err := a.db.QueryRow("SELECT status,payload_json='' FROM scheduled_sends WHERE id=?", row.ID).Scan(&status, &empty); err != nil || status != want || empty != (want != "pending") {
				t.Fatalf("schedule %s status=%q empty=%t want=%q err=%v", row.ID, status, empty, want, err)
			}
		}
	}
	checkStatus(canceled, "canceled")
	checkStatus(active, "pending")
	// A second worker can still have IDs from before cancellation. Process the
	// recipient without a draft link first and replay both scans.
	for range 2 {
		for _, row := range []ScheduledSend{canceled[1], active[1], canceled[0], active[0]} {
			a.processScheduledSendByID(ctx, row.ID, queueTimestamp(row.SendAt))
		}
	}
	checkStatus(canceled, "canceled")
	checkStatus(active, "sent")
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatal(err)
	}
	attempts, accepted := smtp.snapshot()
	if len(attempts) != 2 || accepted != 2 {
		t.Fatalf("SMTP attempts=%d accepted=%d", len(attempts), accepted)
	}
	smtp.mu.Lock()
	wires := slices.Clone(smtp.accepted)
	smtp.mu.Unlock()
	var delivered []string
	for i, wire := range wires {
		msg, parts, err := a.parseMaildirMessage(wire, "")
		if err != nil || len(parts) != 1 || parts[0].Filename != "manifest.txt" || msg.Subject != "Revised dispatch" || strings.TrimSpace(msg.BodyText) != "Use the corrected manifest" {
			t.Fatalf("SMTP copy %d has wrong content, parts=%d err=%v", i, len(parts), err)
		}
		data, err := parts[0].contentBytes()
		if err != nil || string(data) != "new" {
			t.Fatalf("wrong manifest for copy %d: %v", i, err)
		}
		if len(msg.To) != 1 || !slices.Equal(msg.To, attempts[i].Rcpts) || !strings.Contains(msg.From, secondBox.Address) {
			t.Fatalf("SMTP identity mismatch for copy %d", i)
		}
		delivered = append(delivered, msg.To[0])
	}
	slices.Sort(delivered)
	if !slices.Equal(delivered, recipients) {
		t.Fatalf("unexpected delivery recipients: %v", delivered)
	}
}
