package app

import (
	"bytes"
	"net/mail"
	"net/textproto"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestLane9TemplatePreviewToSMTPReader(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	const path = "/api/admin/mail-templates/smtp_test"
	const to = "design+qa@example.test"
	const title = "投递状态 · "
	fallback := func(recipient string) string {
		return "LapisMail 徽标\n\n投递成功\n\n收件人：" + recipient + "\n\n查看报告 & 明细"
	}
	// Deliberately omit bodyText. A text-only client and the inbox preview must
	// get the words in reading order without style rules or HTML entity syntax.
	draft := map[string]string{
		"subject": "投递状态 · {{to}}",
		"bodyHtml": `<style>.notice { font-weight: 600; }</style>
<table width="600" cellpadding="0" cellspacing="0" bgcolor="#ffffff">
<tr><td align="left" style="padding: 24px 32px; color: #172554; line-height: 1.6">
<img src="https://assets.example.test/logo.png" alt="LapisMail 徽标" width="40" height="40">
<h2 class="notice">投递成功</h2>
<p>收件人：<strong>{{to}}</strong></p>
<a href="https://mail.example.test/report?view=full&amp;lang=zh" style="background-color: #1e40af; color: #ffffff; border-radius: 8px; padding: 10px 18px">查看报告 &amp; 明细</a>
</td></tr></table>`,
	}
	preview := func(draftVersion bool, recipient string) {
		t.Helper()
		request := map[string]any{"to": recipient}
		if draftVersion {
			request["draft"] = draft
		}
		var out struct{ Subject, BodyText, BodyHTML string }
		if code := admin.do("POST", path+"/preview", request, &out); code != 200 {
			t.Fatalf("preview HTTP %d", code)
		}
		if out.Subject != title+recipient || out.BodyText != fallback(recipient) {
			t.Fatalf("draft=%t: title=%q fallback=%q", draftVersion, out.Subject, out.BodyText)
		}
		lane9CheckNotice(t, out.BodyHTML, recipient)
	}
	preview(true, "design&qa@example.test")
	preview(true, to)
	if code := admin.do("POST", path, draft, nil); code != 200 {
		t.Fatalf("save HTTP %d", code)
	}
	preview(false, to)
	if code := admin.do("POST", "/api/admin/settings/test-smtp", map[string]any{"to": to, "smtpHost": host, "smtpPort": port, "smtpRequireTls": false}, nil); code != 200 {
		t.Fatalf("test send HTTP %d", code)
	}
	attempts, accepted := smtp.snapshot()
	if len(attempts) != 1 || accepted != 1 || len(attempts[0].Rcpts) != 1 || attempts[0].Rcpts[0] != to {
		t.Fatalf("SMTP envelope=%+v, want %s", attempts, to)
	}
	smtp.mu.Lock()
	raw := smtp.accepted[0]
	smtp.mu.Unlock()
	// Inspect both MIME alternatives before the reader's own fallback generation
	// and HTML normalization can conceal a missing part on the wire.
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var parts parsedMail
	if err := parseMailPart(textproto.MIMEHeader(msg.Header), msg.Body, &parts); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(strings.ReplaceAll(parts.Text, "\r\n", "\n")) != fallback(to) || parts.DroppedParts != 0 {
		t.Fatalf("SMTP text=%q dropped=%d", parts.Text, parts.DroppedParts)
	}
	lane9CheckNotice(t, parts.HTML, to)
	read, files, err := a.parseMaildirMessage(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 || read.Subject != title+to || read.Snippet != strings.Join(strings.Fields(fallback(to)), " ") || strings.TrimSpace(strings.ReplaceAll(read.BodyText, "\r\n", "\n")) != fallback(to) {
		t.Fatalf("reader title=%q snippet=%q files=%d", read.Subject, read.Snippet, len(files))
	}
	lane9CheckNotice(t, read.BodyHTML, to)
}

func lane9CheckNotice(t *testing.T, body, to string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	tags := map[string]*html.Node{}
	for node := range doc.Descendants() {
		if node.Type == html.ElementNode {
			if tags[node.Data] != nil && (node.Data == "img" || node.Data == "a") {
				t.Fatalf("duplicate <%s> in notification", node.Data)
			}
			tags[node.Data] = node
		}
	}
	for _, tag := range []string{"style", "table", "td", "h2", "strong", "img", "a"} {
		if tags[tag] == nil {
			t.Fatalf("missing <%s>", tag)
		}
	}
	text := func(tag string) string {
		var result strings.Builder
		for n := range tags[tag].Descendants() {
			if n.Type == html.TextNode {
				result.WriteString(n.Data)
			}
		}
		return strings.TrimSpace(result.String())
	}
	if text("h2") != "投递成功" || text("strong") != to || text("a") != "查看报告 & 明细" || text("style") != ".notice { font-weight: 600; }" {
		t.Fatal("lost heading, recipient, action name or heading style")
	}
	attr := func(tag, name string) string {
		for _, a := range tags[tag].Attr {
			if a.Key == name {
				return a.Val
			}
		}
		return ""
	}
	for tag, expected := range map[string]map[string]string{
		"h2":    {"class": "notice"},
		"table": {"width": "600", "cellpadding": "0", "cellspacing": "0", "bgcolor": "#ffffff"},
		"td":    {"align": "left"},
		"img":   {"src": "https://assets.example.test/logo.png", "width": "40", "height": "40", "alt": "LapisMail 徽标"},
		"a":     {"href": "https://mail.example.test/report?view=full&lang=zh"},
	} {
		for key, want := range expected {
			if got := attr(tag, key); got != want {
				t.Errorf("%s %s=%q want %q", tag, key, got, want)
			}
		}
	}
	for tag, expected := range map[string]map[string]string{
		"td": {"color": "#172554", "padding": "24px 32px", "line-height": "1.6"},
		"a":  {"background-color": "#1e40af", "color": "#ffffff", "border-radius": "8px", "padding": "10px 18px"},
	} {
		properties := map[string]string{}
		for declaration := range strings.SplitSeq(attr(tag, "style"), ";") {
			if name, value, ok := strings.Cut(declaration, ":"); ok {
				properties[strings.TrimSpace(name)] = strings.TrimSpace(value)
			}
		}
		for key, want := range expected {
			if got := properties[key]; got != want {
				t.Errorf("%s %s=%q want %q", tag, key, got, want)
			}
		}
	}
}
