package app

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
)

// A lost response can lead to both a repeat click in compose and a manual
// queue retry. Only the deferred recipient should need a second SMTP attempt.
func TestLane9AttachmentReplayAcrossLocalAndDeferredDelivery(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	root := t.TempDir()
	a.updateConfig(func(c *Config) {
		c.MaildirRoot = root
		c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false
	})
	server, sender := testServerClient(t, a)
	_, owner := defaultAdminUserAndMailbox(t, a)
	password := "Fixture9!" + newID("reader")
	local := createTestMailbox(t, sender, owner.DomainID, "reports", "Reports", password, nil)
	reader := loginAs(t, server, local.Address, password)
	const visible = "desk@example.test"
	const hidden = "later@example.test"
	smtp.setRcptCode(hidden, 451)
	content := bytes.Repeat([]byte{0, 1, 127, 128, 255, 13, 10}, 37)
	const filename = "月报 12月.bin"
	input := mailComposeInput{
		ClientToken: newID("compose"), MailboxID: owner.ID, To: []string{local.Address, visible}, BCC: []string{hidden},
		Subject: "Report archive", Text: "See attached report.",
		Attachments: []AttachmentInput{{
			Filename: filename, ContentType: "application/octet-stream",
			ContentBase64: base64.StdEncoding.EncodeToString(content),
		}},
	}
	send := func(payload mailComposeInput, want int) MailMessage {
		t.Helper()
		var result MailMessage
		if code := sender.do("POST", "/api/mail/send", payload, &result); code != want {
			t.Fatalf("send returned %d, want %d", code, want)
		}
		return result
	}
	sent := send(input, http.StatusCreated)
	if sent.ID == "" || sent.MessageID == "" || len(sent.Attachments) != 1 || !slices.Equal(sent.BCC, input.BCC) {
		t.Fatal("missing private Sent receipt or attachment")
	}
	replay := func() {
		t.Helper()
		receipt := send(input, http.StatusOK)
		if receipt.ID != sent.ID || len(receipt.Attachments) != 1 || receipt.Attachments[0].ID != sent.Attachments[0].ID || !slices.Equal(receipt.BCC, input.BCC) {
			t.Fatal("repeat send changed the original receipt")
		}
	}
	runQueue := func() {
		t.Helper()
		if err := a.processDueSendQueue(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	runQueue()
	var id string
	if err := a.db.QueryRow("SELECT id FROM send_queue WHERE sent_message_id=?", sent.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	pending, err := a.loadSendQueueEntryForUser(t.Context(), id, owner.UserID)
	if err != nil || pending.Status != sendQueueStatusFailed || !pending.Retryable || !slices.Equal(pending.Recipients, []string{hidden}) {
		t.Fatalf("deferred status=%q recipients=%v err=%v", pending.Status, pending.Recipients, err)
	}
	replay()
	// Same name and size, different bytes. A changed request must not take
	// the place of the message already accepted for the other two recipients.
	changed := input
	changed.Attachments = slices.Clone(input.Attachments)
	altered := bytes.Clone(content)
	altered[len(altered)-1] ^= 1
	changed.Attachments[0].ContentBase64 = base64.StdEncoding.EncodeToString(altered)
	send(changed, http.StatusConflict)
	smtp.setRcptCode(hidden, 250)
	if code := sender.do("POST", "/api/mail/send-queue/"+id+"/retry", nil, nil); code != http.StatusOK {
		t.Fatalf("retry status=%d", code)
	}
	runQueue()
	replay()
	runQueue()
	attempts, accepted := smtp.snapshot()
	if len(attempts) != 2 || accepted != 2 || !slices.Equal(attempts[1].Rcpts, []string{hidden}) {
		t.Fatalf("SMTP attempts=%v accepted=%d", attempts, accepted)
	}
	initial := slices.Clone(attempts[0].Rcpts)
	slices.Sort(initial)
	if !slices.Equal(initial, []string{visible, hidden}) {
		t.Fatalf("initial SMTP envelope=%v", initial)
	}
	final, err := a.loadSendQueueEntryForUser(t.Context(), id, owner.UserID)
	if err != nil || final.Status != sendQueueStatusDelivered || final.PayloadAvailable || final.Retryable {
		t.Fatalf("final status=%q payload=%v err=%v", final.Status, final.PayloadAvailable, err)
	}
	checkMIME := func(raw []byte, private bool) {
		t.Helper()
		msg, files, err := a.parseMaildirMessage(raw, "")
		if err != nil || msg.MessageID != sent.MessageID || msg.Subject != input.Subject || !slices.Equal(msg.To, input.To) || len(files) != 1 || files[0].Filename != filename {
			t.Fatalf("message identity changed: subject=%q recipients=%v parts=%d err=%v", msg.Subject, msg.To, len(files), err)
		}
		if private && !slices.Equal(msg.BCC, input.BCC) {
			t.Fatal("Sent copy lost Bcc")
		}
		if !private && (len(msg.BCC) != 0 || bytes.Contains(raw, []byte(hidden))) {
			t.Fatal("recipient copy disclosed Bcc")
		}
		data, err := files[0].contentBytes()
		if err != nil || !bytes.Equal(data, content) {
			t.Fatalf("attachment differs: size=%d err=%v", len(data), err)
		}
	}
	smtp.mu.Lock()
	first, second := smtp.accepted[0], smtp.accepted[1]
	smtp.mu.Unlock()
	if !bytes.Equal(first, second) {
		t.Fatal("SMTP retry changed the accepted MIME message")
	}
	checkMIME(first, false)
	checkStored := func(box string) string {
		t.Helper()
		var count int
		var messageID string
		if err := a.db.QueryRow("SELECT COUNT(*),COALESCE(MAX(id),'') FROM messages WHERE mailbox_id=? AND subject=?", box, input.Subject).Scan(&count, &messageID); err != nil || count != 1 {
			t.Fatalf("copies=%d err=%v", count, err)
		}
		raw, err := os.ReadFile(trackedRawPath(t, a, messageID))
		if err != nil {
			t.Fatal(err)
		}
		checkMIME(raw, box == owner.ID)
		return messageID
	}
	if checkStored(owner.ID) != sent.ID {
		t.Fatal("unexpected Sent copy")
	}
	inboxID := checkStored(local.ID)
	var received MailMessage
	code := reader.do("GET", "/api/mail/messages/"+inboxID+"?markRead=0", nil, &received)
	if code != http.StatusOK || received.ID != inboxID || len(received.BCC) != 0 || len(received.Attachments) != 1 {
		t.Fatalf("local detail status=%d attachments=%d", code, len(received.Attachments))
	}
	part := received.Attachments[0]
	if part.ID == "" || part.ID == sent.Attachments[0].ID || part.MessageID != inboxID || part.Filename != filename || part.SizeBytes != int64(len(content)) {
		t.Fatal("incorrect local attachment metadata")
	}
	if code := reader.do("GET", "/api/mail/attachments/"+sent.Attachments[0].ID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("reader could access the private Sent attachment: HTTP %d", code)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/mail/attachments/"+part.ID, nil)
	req.AddCookie(reader.cookie)
	w := httptest.NewRecorder()
	server.Config.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), content) {
		t.Fatalf("local download status=%d bytes=%d", w.Code, w.Body.Len())
	}
}
