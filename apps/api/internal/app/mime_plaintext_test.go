package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPlainMailHTMLImportAndMIMERoundTrip(t *testing.T) {
	a := &App{policy: NewHTMLPolicy()}
	a.setNow(time.Now)
	const text = "Report & notes\r\n  甲    10\r\n\r\n\t</p><img src=x>\rEnd"
	raw := "From: sender@example.test\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + text
	msg, _, err := a.parseMaildirMessage([]byte(raw), "recipient@example.test")
	if err != nil {
		t.Fatal(err)
	}
	const escaped = "Report &amp; notes<br>  甲    10<br><br>\t&lt;/p&gt;&lt;img src=x&gt;<br>End"
	if msg.BodyText != text || msg.Snippet != snippetFrom(text, "") || !strings.Contains(msg.BodyHTML, escaped) || strings.Contains(msg.BodyHTML, "<img") {
		t.Fatalf("text=%q snippet=%q html=%q", msg.BodyText, msg.Snippet, msg.BodyHTML)
	}
	wire, err := BuildMIME(MIMEMessage{From: msg.From, To: msg.To, Subject: msg.Subject, Text: msg.BodyText, HTML: msg.BodyHTML, Date: a.now()})
	if err != nil {
		t.Fatal(err)
	}
	imported, _, err := a.parseMaildirMessage(wire, "")
	if err != nil {
		t.Fatal(err)
	}
	if imported.BodyText != text || !strings.Contains(imported.BodyHTML, escaped) || !strings.Contains(imported.BodyHTML, "pre-wrap") || !strings.Contains(imported.BodyHTML, "line-height") {
		t.Fatalf("round trip: text=%q html=%q", imported.BodyText, imported.BodyHTML)
	}
}

func TestPlainMailHTMLReadingDirection(t *testing.T) {
	policy := NewHTMLPolicy()
	for _, tc := range []struct{ text, dir string }{
		{"(2026) مرحباً!\nBlue Mail", "rtl"},
		{"23:45 – שלום!", "rtl"},
		{"邮件回执\nمرحبا", "ltr"},
		{"123-456", "ltr"},
	} {
		body := plainMailHTML(tc.text)
		if !strings.Contains(body, "unicode-bidi:plaintext") || !strings.Contains(body, "text-align:start") {
			t.Errorf("missing per-line direction or alignment in %q", body)
		}
		clean := policy.Sanitize(body)
		if !strings.Contains(clean, `dir="`+tc.dir+`"`) || mailHTMLText(clean, false) != tc.text {
			t.Errorf("want %s and unchanged text for %q, got %q", tc.dir, tc.text, clean)
		}
	}
}

func TestPlainMailHTMLComposePaths(t *testing.T) {
	a := newTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	server := httptest.NewServer(a.Router())
	defer server.Close()
	client := loginAs(t, server, "admin@blue-mail.local", "ChangeMe123!")
	const text = "Notes\n  A    2\n  B    4"
	compose := mailComposeInput{MailboxID: mb.ID, To: []string{mb.Address}, Subject: "Plain report", Text: text}
	sent, err := a.sendMailNow(t.Context(), user, mb, compose)
	if err != nil {
		t.Fatal(err)
	}
	if sent.BodyText != text || !strings.Contains(sent.BodyHTML, "pre-wrap") || !strings.Contains(sent.BodyHTML, "overflow-wrap:anywhere") {
		t.Fatalf("sent html=%q", sent.BodyHTML)
	}
	payload := map[string]any{"mailboxId": mb.ID, "to": compose.To, "subject": compose.Subject, "text": text}
	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", payload, &draft); code != http.StatusCreated || draft.BodyHTML != sent.BodyHTML || draft.BodyText != text {
		t.Fatalf("draft status=%d html=%q", code, draft.BodyHTML)
	}
	var item ScheduledSend
	payload["sendAt"] = a.now().Add(time.Hour).Format(time.RFC3339Nano)
	if code := client.do("POST", "/api/mail/schedule-send", payload, &item); code != http.StatusCreated {
		t.Fatalf("schedule status=%d", code)
	}
	var raw string
	if err := a.db.QueryRow("SELECT payload_json FROM scheduled_sends WHERE id=?", item.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var scheduled scheduledSendPayload
	if err := json.Unmarshal([]byte(raw), &scheduled); err != nil || scheduled.HTML != sent.BodyHTML || scheduled.Text != text {
		t.Fatalf("scheduled html=%q err=%v", scheduled.HTML, err)
	}
}

func TestPlainMailHTMLTypography(t *testing.T) {
	policy := NewHTMLPolicy()
	for _, tc := range []struct {
		name, text string
		columns    bool
	}{
		{"prose", "A message with  two spaces.\nAnother line.", false},
		{"indentation", "  Hello  \r\n  World  ", false},
		{"one tab", "Name\tAmount\n\nPlan\tDetails", false},
		{"different positions", "One  sentence\nAnother  sentence", false},
		{"tabular", "Name\tAmount\r\nPlan\t100", true},
		{"aligned", "Report\n\nItem      Count\nWiFi      42\nSIM        7", true},
		{"right aligned", "Item      Count      Total\nWiFi         14       3.40\nSIM           2      12.10", true},
		{"aligned after accent", "Café   44\rTea    52", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := plainMailHTML(tc.text)
			clean := policy.Sanitize(body)
			if strings.Contains(clean, "monospace") != tc.columns || strings.Contains(clean, "72ch") == tc.columns || !strings.Contains(clean, "rem") {
				t.Errorf("unexpected typography after sanitization: %s", clean)
			}
			if strings.Contains(clean, "color:") || strings.Contains(clean, "background") || strings.Count(body, "<p ") != 1 {
				t.Errorf("unexpected colors or markup: %s", body)
			}
		})
	}
}
