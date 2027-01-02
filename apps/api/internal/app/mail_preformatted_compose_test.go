package app

import (
	"encoding/base64"
	"net/http"
	"net/mail"
	"strings"
	"testing"
)

func TestMailHTMLPreservesDeclaredWhitespace(t *testing.T) {
	for _, tc := range []struct{ name, rich, want string }{
		{"pre", "<pre>  parent\n    child\tvalue  tail</pre>", "  parent\n    child\tvalue  tail"},
		{"pre wrap between paragraphs", "<p>Before   text</p><div style=\"white-space:pre-wrap\">  parent\n    child\tvalue  tail</div><p>After   text</p>", "Before text\n\n  parent\n    child\tvalue  tail\n\nAfter text"},
		{"inline", "<p>A  <span style=\"white-space:pre-wrap\">  B\tC  </span>  D</p>", "A   B\tC   D"},
		{"inherited", "<div style=\"white-space:pre-wrap\">  A<em>  B</em>\n\tC</div>", "  A  B\n\tC"},
		{"normal descendant", "<div style=\"white-space:pre-wrap\">  A<span style=\"white-space:normal\">   B  C   </span>  D</div>", "  A B C   D"},
		{"important", "<div style=\"white-space:pre-wrap!important;white-space:normal\">  A  B</div>", "  A  B"},
		{"later normal", "<div style=\"white-space:pre-wrap;white-space:normal\">  A  B</div>", "A B"},
		{"later pre", "<div style=\"white-space:normal;white-space:PRE\">  A  B</div>", "  A  B"},
		{"explicit breaks", "<div style=\"white-space:pre-wrap\">  A<br><br><br> B</div>", "  A\n\n\n B"},
		{"hidden descendant", "<pre>  A<span hidden>skip</span>\tB</pre>", "  A\tB"},
		{"ordinary paragraphs", "<p> A  B </p><p>C</p>", "A B\n\nC"},
		{"only preserved whitespace", "<pre>  \t</pre>", "  \t"},
		{"pre normal override", "<pre style=\"white-space:normal\">  A  B</pre>", "A B"},
		{"pre explicit inherit", "<pre style=\"white-space:inherit\">  A  B</pre>", "A B"},
		{"body contains context characters", "<p>x  x<span style=\"white-space:pre-wrap\"> x  x </span>x  x</p>", "x x x  x x x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mailHTMLText(tc.rich, false); got != tc.want {
				t.Errorf("plain=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestHTMLComposePreservesPreformattedPlainText(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := composeTestClient(t, a)
	mailboxID := adminMailboxIDForTest(t, a)
	for _, tc := range []struct{ name, rich string }{
		{"pre", "<pre>  parent\n    child\t123  456 &amp; notes</pre>"},
		{"pre-wrap", "<div style=\"white-space:pre-wrap\">  parent\n    child\t123  456 &amp; notes</div>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const want = "  parent\n    child\t123  456 & notes"
			payload := map[string]any{
				"mailboxId": mailboxID, "to": []string{"reader@example.test"},
				"subject": "preformatted " + tc.name, "html": tc.rich,
			}
			var sent MailMessage
			if code := client.do(http.MethodPost, "/api/mail/send", payload, &sent); code != http.StatusCreated {
				t.Fatalf("send HTTP=%d", code)
			}
			if sent.Snippet != "parent child 123 456 & notes" {
				t.Errorf("snippet=%q, want compact text", sent.Snippet)
			}
			var encoded string
			if err := a.db.QueryRow(`SELECT mime_base64 FROM send_queue WHERE sent_message_id=?`, sent.ID).Scan(&encoded); err != nil {
				t.Fatal(err)
			}
			msg, err := mail.ReadMessage(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded)))
			if err != nil {
				t.Fatal(err)
			}
			parts, err := a.readMaildirParts(msg, mimeFullMessage)
			if err != nil {
				t.Fatal(err)
			}
			draft, scheduled := saveAndScheduleCompose(t, a, client, payload)
			for path, got := range map[string]string{"sent": sent.BodyText, "text/plain": parts.Text, "draft": draft.BodyText, "scheduled": scheduled.Text} {
				if got != want {
					t.Errorf("%s=%q, want %q", path, got, want)
				}
			}
		})
	}
}
