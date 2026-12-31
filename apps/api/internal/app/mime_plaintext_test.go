package app

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/mail"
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

func composeTestClient(t *testing.T, a *App) *testClient {
	t.Helper()
	server := httptest.NewServer(a.Router())
	t.Cleanup(server.Close)
	return loginAs(t, server, "admin@blue-mail.local", "ChangeMe123!")
}

func TestHTMLComposePlainText(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := composeTestClient(t, a)
	mailboxID := adminMailboxIDForTest(t, a)
	const rich = "<table><tr><td>12</td><td>34</td></tr></table><p>R&amp;D<br>&amp;lt;</p>"
	for _, tc := range []struct{ name, text, want string }{
		{"html_only", "", "12 34\n\nR&D\n&lt;"},
		{"explicit_text", "Notes  A &amp; B", "Notes  A &amp; B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]any{"mailboxId": mailboxID, "to": []string{"reader@example.test"}, "subject": tc.name, "html": rich}
			if tc.text != "" {
				payload["text"] = tc.text
			}
			var sent MailMessage
			if code := client.do("POST", "/api/mail/send", payload, &sent); code != http.StatusCreated {
				t.Fatalf("send status=%d", code)
			}
			var encoded string
			if err := a.db.QueryRow("SELECT mime_base64 FROM send_queue WHERE sent_message_id=?", sent.ID).Scan(&encoded); err != nil {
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
				if got != tc.want {
					t.Errorf("%s = %q, want %q", path, got, tc.want)
				}
			}
		})
	}
}

func TestPlainMailHTMLComposePaths(t *testing.T) {
	a := newTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	client := composeTestClient(t, a)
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
	draft, scheduled := saveAndScheduleCompose(t, a, client, payload)
	if draft.BodyHTML != sent.BodyHTML || draft.BodyText != text {
		t.Fatalf("draft html=%q", draft.BodyHTML)
	}
	if scheduled.HTML != sent.BodyHTML || scheduled.Text != text {
		t.Fatalf("scheduled html=%q", scheduled.HTML)
	}
}

func saveAndScheduleCompose(t *testing.T, a *App, client *testClient, payload map[string]any) (MailMessage, scheduledSendPayload) {
	t.Helper()
	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", payload, &draft); code != http.StatusCreated {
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
	if err := json.Unmarshal([]byte(raw), &scheduled); err != nil {
		t.Fatal(err)
	}
	return draft, scheduled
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
		{"wide label", "名称    数量\nApple   12", true},
		{"wide right aligned", "A    １２\nB      34", true},
		{"combining accent", "Cafe\u0301   44\nTea    52", true},
		{"matched rune counts only", "报表  甲\nAB  21", false},
		{"indented row", "Name    Count\n  Foo   17", true},
		{"misaligned indent", "Name    Count\n  Plan    Price", false},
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

func TestPlainMailHTMLMixedReports(t *testing.T) {
	app := &App{policy: NewHTMLPolicy()}
	app.setNow(time.Now)
	const text = "Hello & welcome\r\n\r\nItem    Qty\r\nA&B     12\r\nC<D     32\r\n\r\nNotes\r\nA\tOne\r\nB\tTwo\r\n</span><img src=x>"
	body := plainMailHTML(text)
	wire, err := BuildMIME(MIMEMessage{From: "sender@example.test", To: []string{"reader@example.test"}, Text: text, HTML: body, Date: app.now()})
	if err != nil {
		t.Fatal(err)
	}
	msg, _, err := app.parseMaildirMessage(wire, "")
	if err != nil {
		t.Fatal(err)
	}
	if msg.BodyText != text || mailHTMLText(msg.BodyHTML, false) != normalizePlainBody(text) {
		t.Fatal("report changed plain text or the text extracted from HTML")
	}
	for _, html := range []string{body, msg.BodyHTML} {
		prefix, _, _ := strings.Cut(html, "Hello")
		if !strings.Contains(prefix, "system-ui") || strings.Contains(prefix, "monospace") || strings.Contains(html, "<img") {
			t.Fatalf("unexpected prose or unescaped content: %s", html)
		}
		for _, want := range []string{"<span ", "ui-monospace", "border-radius", "inline-block", "calc(100% - 1.5em - 2px)"} {
			if strings.Count(html, want) != 2 {
				t.Errorf("expected two reports with %q in %s", want, html)
			}
		}
		for _, want := range []string{"Item    Qty<br>A&amp;B     12<br>C&lt;D     32</span>", "A\tOne<br>B\tTwo</span>", "&lt;/span&gt;&lt;img src=x&gt;"} {
			if !strings.Contains(strings.ReplaceAll(html, "<br/>", "<br>"), want) {
				t.Errorf("missing %q in %s", want, html)
			}
		}
	}
}

func TestPlainMailHTMLMixedBlockLayout(t *testing.T) {
	policy := NewHTMLPolicy()
	for _, tc := range []struct{ text, outer, inner string }{
		{"مرحبا\nItem    Qty\nTea     12\n> Confirm?", "rtl", "ltr"},
		{"Hello\nاسم\tعدد\nشاي\t12\n> شكرا", "ltr", "rtl"},
	} {
		clean := policy.Sanitize(plainMailHTML(tc.text))
		if !strings.HasPrefix(clean, `<p dir="`+tc.outer+`"`) || strings.Count(clean, `<span dir="`+tc.inner+`"`) != 2 {
			t.Errorf("report and quote should follow their own direction: %s", clean)
		}
		if strings.Count(clean, "margin: 0.18em 0") != 2 || strings.Count(clean, "background-color: rgba(") != 1 || strings.Contains(clean, "; color:") {
			t.Errorf("expected separated blocks with inherited text color: %s", clean)
		}
		if mailHTMLText(clean, false) != normalizePlainBody(tc.text) {
			t.Fatalf("block layout changed plain text: %s", clean)
		}
	}
}

func TestPlainMailHTMLCompactReportMarkup(t *testing.T) {
	const report = "Name\tQty\nTea\t12"
	for _, text := range []string{
		report,
		"Hello\n----- Original Message -----\nFrom: A\nTo: B\nDate: Fri\nSubject: C\n" + report,
		strings.Repeat(report+"\n\n", 128),
	} {
		body := plainMailHTML(text)
		if strings.Contains(body, "<span") || !strings.Contains(body, "monospace") || !strings.HasSuffix(body, ">"+htmlEscape(text)+"</p>") {
			t.Errorf("expected a single p with br for %d bytes", len(text))
		}
	}
}

func BenchmarkPlainMailHTML(b *testing.B) {
	for _, tc := range []struct{ name, line string }{
		{"report", "<item> & status: reviewed\r\n"},
		{"paragraph", "This is a plain text paragraph. "},
		{"lines", "普通文本正文\n"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			input := strings.Repeat(tc.line, 32768)
			b.SetBytes(int64(len(input)))
			for b.Loop() {
				if html := plainMailHTML(input); len(html) < len(input) {
					b.Fatal("short HTML")
				}
			}
		})
	}
}

func TestPlainMailHTMLSingleEscape(t *testing.T) {
	for _, input := range []string{"A &amp; B<\n>>", "<a>\r\n\r&\n\n\r", "\r\r\n", "&\n&\n&&\n", "单行", strings.Repeat("<&>\n", 2048)} {
		normalized := strings.ReplaceAll(strings.ReplaceAll(input, "\r\n", "\n"), "\r", "\n")
		want := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(normalized, "&", "&amp;"), "<", "&lt;"), ">", "&gt;"), "\n", "<br>")
		if got := plainMailHTML(input); !strings.HasSuffix(got, ">"+want+"</p>") {
			t.Errorf("unexpected HTML for %d bytes", len(input))
		}
	}
}

func TestPlainMailHTMLQuotedReplies(t *testing.T) {
	a := &App{policy: NewHTMLPolicy()}
	a.setNow(time.Now)
	const text = "Reply\r\n> Hello & goodbye\r\n>\r\n>> </span><img src=x>\r\nItem    Qty\r\nTea     42\r\n> مرحبا\r\nEnd"
	body := plainMailHTML(text)
	wire, err := BuildMIME(MIMEMessage{From: "sender@example.test", To: []string{"reader@example.test"}, Text: text, HTML: body, Date: a.now()})
	if err != nil {
		t.Fatal(err)
	}
	msg, _, err := a.parseMaildirMessage(wire, "")
	if err != nil {
		t.Fatal(err)
	}
	if msg.BodyText != text || mailHTMLText(msg.BodyHTML, false) != normalizePlainBody(text) {
		t.Fatal("quoted lines changed after MIME round trip")
	}
	for _, html := range []string{body, msg.BodyHTML} {
		html = strings.ReplaceAll(html, "<br/>", "<br>")
		if strings.Count(html, "<span ") != 3 || strings.Contains(html, "<img") {
			t.Fatalf("unexpected markup: %q", html)
		}
		for _, want := range []string{
			`<span dir="ltr"`, "0 0 0 3px", "&gt; Hello &amp; goodbye<br>&gt;<br>&gt;&gt; &lt;/span&gt;&lt;img src=x&gt;</span>",
			"ui-monospace", "Item    Qty<br>Tea     42</span>", `<span dir="rtl"`, "0 3px 0 0", "&gt; مرحبا</span><br>End",
		} {
			if !strings.Contains(html, want) {
				t.Errorf("missing %q in %q", want, html)
			}
		}
	}
}

func TestPlainMailHTMLQuoteBoundaries(t *testing.T) {
	for _, text := range []string{
		"a > b\n>= 42\n>file\n>>\n > indented",
		"Reply\n----- Original Message -----\nFrom: A\nTo: B\nDate: Fri\nSubject: C\n> quoted",
		strings.Repeat("> quoted\nreply\n", 100),
	} {
		if body := plainMailHTML(text); strings.Contains(body, "<span") || !strings.HasSuffix(body, ">"+htmlEscape(text)+"</p>") {
			t.Errorf("unexpected quote markup for %d bytes", len(text))
		}
	}
}

func TestPlainMailHTMLReportDividers(t *testing.T) {
	policy := NewHTMLPolicy()
	for _, report := range []string{
		"Item   Qty\n-----  -----\nTea    12",
		"Item   Qty\n==========\nTea    12\nMilk   18\n----------\nTotal  30",
		"名称\t数量\n──────────\n茶\t12",
	} {
		text := "Hello\n\n" + report + "\n\n> Please confirm\nThanks!"
		clean := strings.ReplaceAll(policy.Sanitize(plainMailHTML(text)), "<br/>", "<br>")
		if strings.Count(clean, "ui-monospace") != 1 || !strings.Contains(clean, ">"+htmlEscape(report)+"</span>") || !strings.Contains(clean, "&gt; Please confirm</span>") || mailHTMLText(clean, false) != normalizePlainBody(text) {
			t.Errorf("report not isolated from prose and quote: %s", clean)
		}
	}
	for _, separator := range []string{"", "-- ", "--- notes ---", "---\n---"} {
		if body := plainMailHTML("Hello  there\n" + separator + "\nThank  you"); strings.Contains(body, "monospace") {
			t.Errorf("unrelated lines grouped across %q", separator)
		}
	}
	for _, title := range []string{"原始邮件", "原始郵件", "Original Message"} {
		text := "Reply\n----- " + title + " -----\nFrom: A\nTo: B\nDate: Fri\nSubject: C\n> quoted\nA\t1\nB\t2"
		if body := plainMailHTML(text); strings.Contains(body, "<span") || !strings.HasSuffix(body, ">"+htmlEscape(text)+"</p>") {
			t.Errorf("changed legacy reply markup for %s", title)
		}
	}
}

func TestPlainMailHTMLQuotedReports(t *testing.T) {
	policy := NewHTMLPolicy()
	for _, tc := range []struct{ text, edge string }{
		{"> Item    Qty\n> Tea     12", "0 0 0 3px"},
		{"Thanks\n>> اسم\tعدد\n>> شاي\t12\nEnd", "0 3px 0 0"},
		{"Reply\n> Name\tQty\n> Tea\t12\n", "0 0 0 3px"},
		{"> Name\tQty\nTea\t12", ""},
		{">file\tQty\n>file\t12", ""},
		{"----- Original Message -----\n> Name\tQty\n> Tea\t12", ""},
	} {
		clean := policy.Sanitize(plainMailHTML(tc.text))
		if strings.Count(clean, "ui-monospace") != 1 || mailHTMLText(clean, false) != normalizePlainBody(tc.text) {
			t.Fatalf("report typography or content changed: %s", clean)
		}
		if tc.edge == "" {
			if strings.Contains(clean, "border-width:") || strings.Contains(clean, "<span") {
				t.Errorf("unexpected quote decoration: %s", clean)
			}
		} else if !strings.Contains(clean, "border-width: "+tc.edge) || !strings.Contains(clean, "background-color: rgba(") || strings.Contains(clean, "border: 1px") {
			t.Errorf("missing quote styling or double border: %s", clean)
		}
	}
}

func TestPlainMailHTMLSignature(t *testing.T) {
	a := &App{policy: NewHTMLPolicy()}
	a.setNow(time.Now)
	for _, tc := range []struct{ body, signature, dir string }{
		{"Hello", "ليلى\r\nفريق البريد", "rtl"},
		{"مرحبا", "Blue & Co.\r\n</span><img src=x>", "ltr"},
		{"Notes\r\nItem\tQty\r\nTea\t12\r\n> Thanks", "邮件团队", "ltr"},
	} {
		text := tc.body + "\r\n-- \r\n" + tc.signature + "\r\n"
		raw := "From: sender@example.test\r\nContent-Type: text/plain; charset=utf-8; format=flowed\r\n\r\n" + text
		msg, _, err := a.parseMaildirMessage([]byte(raw), "reader@example.test")
		if err != nil {
			t.Fatal(err)
		}
		clean := strings.ReplaceAll(a.policy.Sanitize(msg.BodyHTML), "<br/>", "<br>")
		if msg.BodyText != text || mailHTMLText(clean, false) != normalizePlainBody(text) || strings.Contains(clean, "<img") {
			t.Fatalf("signature changed mail content: %s", clean)
		}
		// 报表、引文和签名可同向，单独检查最后一块。
		i := strings.LastIndex(clean, "<span ")
		if i < 0 {
			t.Fatalf("missing signature block: %s", clean)
		}
		style, found := strings.CutPrefix(clean[i:], "<span dir=\""+tc.dir+"\" style=\"")
		want := "\">-- <br>" + htmlEscape(strings.ReplaceAll(tc.signature, "\r\n", "\n")) + "</span><br></p>"
		if !found || !strings.HasSuffix(clean[:i], "<br>") || !strings.HasSuffix(style, want) ||
			!strings.Contains(style, "font-size: 0.9375rem") || !strings.Contains(style, "padding-top:") || strings.Contains(style, "color:") {
			t.Errorf("unexpected signature typography: %s", clean)
		}
	}
}

func TestPlainMailHTMLSignatureBoundaries(t *testing.T) {
	for _, text := range []string{
		"Hi\n--\nName", "Hi\n--- \nName", "Hi -- \nName", "Hi\n-- \n \n", "Hi\n> -- \n> Name",
		"Hi\n-- \nName\n> Earlier", "Hi\n-- \nItem\tQty\nTea\t12",
		"Hi\n-- \nName\n----- Original Message -----\nFrom: A\nTo: B\nDate: Fri\nSubject: C\n> quoted",
		"Hi\n-- \n" + strings.Repeat("more text\n", 20),
		strings.Repeat("> quote\nreply\n", maxPlainMailBlocks) + "-- \nName",
	} {
		body := plainMailHTML(text)
		if strings.Contains(body, "padding-top:") || strings.Count(body, "<span ") > maxPlainMailBlocks || mailHTMLText(body, false) != normalizePlainBody(text) {
			t.Errorf("unexpected signature formatting: %s", body)
		}
	}
}
