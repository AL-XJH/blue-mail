package app

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestLane9ScheduleAdmissionDuringAttachmentReplacement(t *testing.T) {
	// Only the bytes change. Name, size, recipients, subject and preview cannot
	// distinguish the two snapshots when the scheduling transaction begins.
	a, owner, draft := draftConsistencyFixture(t)
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false })
	recipients := []string{"day@example.test", "night@example.test"}
	file := func(data string) []AttachmentInput {
		return []AttachmentInput{{Filename: "shift.txt", ContentType: "text/plain", ContentBase64: base64.StdEncoding.EncodeToString([]byte(data))}}
	}
	save := func(data string) {
		t.Helper()
		var saved MailMessage
		body := map[string]any{"mailboxId": draft.MailboxID, "baseModseq": draft.IMAPModSeq, "subject": draft.Subject, "text": draft.BodyText, "to": recipients, "attachments": file(data)}
		code := owner.do("POST", "/api/mail/drafts/"+draft.ID, body, &saved)
		if code != http.StatusOK || saved.ID != draft.ID || saved.IMAPModSeq <= draft.IMAPModSeq || len(saved.Attachments) != 1 || saved.Subject != draft.Subject || saved.BodyText != draft.BodyText {
			t.Fatalf("attachment save: %d revision=%d files=%d", code, saved.IMAPModSeq, len(saved.Attachments))
		}
		draft = saved
	}
	save("old")
	const path = "/api/mail/schedule-send"
	when := a.now().UTC().Add(2 * time.Hour)
	payload := func(index int, data string) map[string]any {
		body := map[string]any{"mailboxId": draft.MailboxID, "subject": draft.Subject, "text": draft.BodyText, "to": recipients[index : index+1], "attachments": file(data), "sendAt": when, "batchId": "shift-change"}
		if index == 0 {
			body["draftId"] = draft.ID
		}
		return body
	}
	prior := draft.Attachments[0]
	slow := interleaveBeforeTransaction(t, a, func() { save("new") })
	slow.policy = a.policy
	user, _ := defaultAdminUserAndMailbox(t, a)
	w := httptest.NewRecorder()
	slow.handleScheduleSend(w, adminMutationRequest(user, path, jsonEncode(payload(0, "old"))))
	if w.Code != http.StatusConflict || draft.Attachments[0].ID == prior.ID || draft.Attachments[0].SizeBytes != prior.SizeBytes {
		t.Fatalf("stale admission HTTP %d or unexpected replacement identity/size", w.Code)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM scheduled_sends WHERE mailbox_id=?", draft.MailboxID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale schedules=%d err=%v", count, err)
	}
	// Resubmit the updated batch and replay each request as if its response was lost.
	for i := range recipients {
		var row ScheduledSend
		if code := owner.do("POST", path, payload(i, "new"), &row); code != http.StatusCreated || row.ID == "" || !slices.Equal(row.To, recipients[i:i+1]) {
			t.Fatalf("schedule %d code=%d", i, code)
		}
		var replay ScheduledSend
		if code := owner.do("POST", path, payload(i, "new"), &replay); code != http.StatusOK || replay.ID != row.ID || replay.Status != "pending" {
			t.Fatalf("replay %d code=%d", i, code)
		}
	}
	var list struct{ Items []ScheduledSend }
	if code := owner.do("GET", "/api/mail/scheduled-sends?mailboxId="+draft.MailboxID, nil, &list); code != 200 || len(list.Items) != 2 {
		t.Fatalf("list HTTP %d rows=%d", code, len(list.Items))
	}
	for _, row := range list.Items {
		a.processScheduledSendByID(t.Context(), row.ID, queueTimestamp(when))
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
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
		msg, files, err := a.parseMaildirMessage(wire, "")
		if err != nil || len(files) != 1 || files[0].Filename != "shift.txt" || len(msg.To) != 1 || !slices.Equal(msg.To, attempts[i].Rcpts) {
			t.Fatalf("SMTP copy %d files=%d to=%v err=%v", i, len(files), msg.To, err)
		}
		data, err := files[0].contentBytes()
		if err != nil || string(data) != "new" {
			t.Errorf("stale shift.txt on SMTP copy %d, err=%v", i, err)
		}
		delivered = append(delivered, msg.To[0])
	}
	slices.Sort(delivered)
	if !slices.Equal(delivered, recipients) {
		t.Fatalf("delivered=%v", delivered)
	}
}
