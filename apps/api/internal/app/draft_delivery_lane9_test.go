package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// 两个窗口基于同一版本改收件人、正文和附件。只允许一个完整版本进入
// Maildir、排期与 SMTP，不能把输掉竞争的窗口中的某个字段拼到胜者上。
func TestLane9ConcurrentDraftEditsThroughScheduledSMTP(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	host, port, received := startCapturingSMTP(t, 2)
	a.updateConfig(func(c *Config) { c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false })
	var schedule ScheduledSend
	if code := client.do("POST", "/api/mail/schedule-send", map[string]any{
		"mailboxId": draft.MailboxID, "draftId": draft.ID, "to": []string{"before@example.test"},
		"subject": draft.Subject, "text": draft.BodyText, "sendAt": a.now().Add(time.Hour),
	}, &schedule); code != http.StatusCreated {
		t.Fatalf("schedule status = %d", code)
	}

	type editResult struct {
		name     string
		response *httptest.ResponseRecorder
	}
	results := make(chan editResult, 2)
	start := make(chan struct{})
	for _, name := range []string{"alpha", "bravo"} {
		data, err := json.Marshal(map[string]any{
			"mailboxId": draft.MailboxID, "baseModseq": draft.IMAPModSeq,
			"subject": name, "text": "body " + name, "to": []string{name + "@example.test"},
			"bcc":         []string{"private-" + name + "@example.test"},
			"attachments": []AttachmentInput{{Filename: name + ".txt", ContentType: "text/plain", ContentBase64: base64.StdEncoding.EncodeToString([]byte("file " + name))}},
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/api/mail/drafts/"+draft.ID, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(client.cookie)
		go func() {
			w := httptest.NewRecorder()
			<-start
			client.server.Config.Handler.ServeHTTP(w, req)
			results <- editResult{name, w}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.response.Code == http.StatusConflict {
		first, second = second, first
	}
	if first.response.Code != http.StatusOK || second.response.Code != http.StatusConflict {
		t.Fatalf("concurrent saves = %d, %d, want one 200 and one 409", first.response.Code, second.response.Code)
	}
	winner := first.name
	var saved MailMessage
	if err := json.Unmarshal(first.response.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.ID != draft.ID || saved.Subject != winner || saved.IMAPModSeq <= draft.IMAPModSeq {
		t.Fatalf("unexpected save response: subject=%q modseq=%d", saved.Subject, saved.IMAPModSeq)
	}
	to, blind := winner+"@example.test", "private-"+winner+"@example.test"
	checkMessage := func(raw []byte, private bool) {
		t.Helper()
		msg, files, err := a.parseMaildirMessage(raw, "")
		if err != nil {
			t.Fatal(err)
		}
		if msg.Subject != winner || strings.TrimSpace(msg.BodyText) != "body "+winner || !slices.Equal(msg.To, []string{to}) {
			t.Fatalf("mixed message: subject=%q text=%q to=%v", msg.Subject, msg.BodyText, msg.To)
		}
		if private && !slices.Equal(msg.BCC, []string{blind}) {
			t.Fatalf("draft lost Bcc: %v", msg.BCC)
		}
		if !private && (len(msg.BCC) != 0 || bytes.Contains(raw, []byte(blind))) {
			t.Fatal("Bcc exposed in SMTP message")
		}
		if len(files) != 1 || files[0].Filename != winner+".txt" {
			t.Fatalf("wrong attachment set (%d files)", len(files))
		}
		content, err := files[0].contentBytes()
		if err != nil || string(content) != "file "+winner {
			t.Fatalf("attachment = %q, err=%v", content, err)
		}
	}
	raw, err := os.ReadFile(trackedRawPath(t, a, draft.ID))
	if err != nil {
		t.Fatal(err)
	}
	checkMessage(raw, true)

	// 重复扫描同一截止时间也只能产生一封信。密送人必须还在投递信封中。
	for range 2 {
		a.processScheduledSendByID(t.Context(), schedule.ID, queueTimestamp(schedule.SendAt))
	}
	var count int
	var envelope string
	if err := a.db.QueryRow("SELECT COUNT(*),COALESCE(MAX(recipients_json),'') FROM send_queue").Scan(&count, &envelope); err != nil {
		t.Fatal(err)
	}
	var recipients []string
	if count != 1 || json.Unmarshal([]byte(envelope), &recipients) != nil || len(recipients) != 2 || !slices.Contains(recipients, to) || !slices.Contains(recipients, blind) {
		t.Fatalf("queued=%d recipients=%v", count, recipients)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case wire := <-received:
		checkMessage([]byte(wire), false)
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled message did not reach SMTP")
	}
}
