package app

import (
	"strings"
	"testing"
)

func BenchmarkMailPlainBody(b *testing.B) {
	html := strings.Repeat(`<div><p>Sample text</p><a href="https://example.test">Read more</a></div>`, 1000)
	for _, tc := range []struct{ name, text string }{
		{"multiline", "Hello\n\nThis is a message.\nBye"},
		{"css", strings.Repeat("p { font-family: monospace !important; }\n", 1000)},
		{"html_only", ""},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if emailPlainBody(tc.text, html, "") == "" {
					b.Fatal("empty")
				}
			}
		})
	}
}

func TestNormalizePlainBodyWhitespaceAndLists(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{" \r\n\t\n\u3000", ""},
		{"\r\n  Hello \u00a0  world\r\n\n\n\t第二\u3000行\n\n", "Hello world\n\n第二 行"},
		{"A\n\n•\t B\n\n  •\u3000C \n\n• \n\n•D", "A\n• B\n• C\n\n•\n\n•D"},
		{"a\rb\vc\fd", "a b c d"},
	} {
		if got := normalizePlainBody(tc.input); got != tc.want {
			t.Errorf("input=%q got=%q want=%q", tc.input, got, tc.want)
		}
	}
}

func TestEmailPlainBodyMultilineFallbacks(t *testing.T) {
	const css = "div {font-family: monospace;}\nbody {color:red !important;}"
	for _, tc := range []struct{ text, html, want string }{
		{" first\r\n\r\nsecond  ", "<p>other</p>", "first\n\nsecond"},
		{css, "<p>real</p>", "real"},
		{css, "<style>hidden</style>", "snippet"},
		{" one two three ", "<p>one</p><p>two</p><p>three</p>", "one\n\ntwo\n\nthree"},
	} {
		if got := emailPlainBody(tc.text, tc.html, " snippet "); got != tc.want {
			t.Errorf("text=%q got=%q want=%q", tc.text, got, tc.want)
		}
	}
}

func TestMailParseHTMLOnlyReadableBodyAndPreview(t *testing.T) {
	a := newTestApp(t)
	const link = "https://example.test/report?token=hidden"
	raw := "From: notes@example.test\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" +
		"<style>.bill {font-size:12px}</style><p>Research &amp; Design</p><table><tr><th>Price</th><td>$10</td></tr></table>" +
		"<div><img src=\"cid:delivery\" alt=\"Order shipped\"><img src=\"cid:decorative\" alt=\"\"></div>" +
		"<p><a href=\"" + link + "\">Open report</a></p><script>hidden()</script>"
	msg, _, err := a.parseMaildirMessage([]byte(raw), "reader@example.test")
	if err != nil {
		t.Fatal(err)
	}
	const want = "Research & Design\n\nPrice $10\n\nOrder shipped\n\nOpen report"
	if msg.BodyText != want || msg.Snippet != "Research & Design Price $10 Order shipped Open report" {
		t.Errorf("text=%q preview=%q html=%q", msg.BodyText, msg.Snippet, msg.BodyHTML)
	}
	if got := emailPlainBody(msg.BodyText, msg.BodyHTML, msg.Snippet); got != want+" ("+link+")" {
		t.Errorf("notification text=%q", got)
	}
	if got := emailPlainBody("real\nplain", msg.BodyHTML, msg.Snippet); got != "real\nplain" {
		t.Errorf("replaced original text: %q", got)
	}
}

func TestMailParseHTMLOnlySeparatesCenteredBlocks(t *testing.T) {
	a := newTestApp(t)
	raw := "From: orders@example.test\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" +
		"<center>订单 12</center><center><span>3</span><strong>4</strong> 件</center>"
	msg, _, err := a.parseMaildirMessage([]byte(raw), "reader@example.test")
	if err != nil {
		t.Fatal(err)
	}
	const want = "订单 12\n\n34 件"
	if msg.BodyText != want || msg.Snippet != "订单 12 34 件" {
		t.Errorf("body=%q preview=%q", msg.BodyText, msg.Snippet)
	}
	for _, body := range []string{msg.BodyText, "", "订单 1234 件"} {
		if got := emailPlainBody(body, msg.BodyHTML, msg.Snippet); got != want {
			t.Errorf("notification for body %q = %q, want %q", body, got, want)
		}
	}
}

func TestMailHTMLDescriptionListSeparatesValues(t *testing.T) {
	a := newTestApp(t)
	const html = "<dl><dt>可选数量</dt><dd>12</dd><dd><span>3</span><strong>4</strong></dd></dl>"
	const want = "可选数量\n\n12\n\n34"
	raw := "From: orders@example.test\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + html
	msg, _, err := a.parseMaildirMessage([]byte(raw), "reader@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if msg.BodyText != want || msg.Snippet != "可选数量 12 34" {
		t.Errorf("body=%q preview=%q", msg.BodyText, msg.Snippet)
	}
	for _, body := range []string{msg.BodyText, "可选数量1234"} {
		if got := emailPlainBody(body, msg.BodyHTML, msg.Snippet); got != want {
			t.Errorf("notification for body %q = %q, want %q", body, got, want)
		}
	}
	compose := mailComposeInput{HTML: html}
	a.sanitizeComposeBody(&compose)
	if compose.Text != want {
		t.Errorf("composed text=%q, want %q", compose.Text, want)
	}
}

func TestMailParseImageOnlyLinkUsesAltText(t *testing.T) {
	a := newTestApp(t)
	raw := "From: notes@example.test\r\nContent-Type: text/html\r\n\r\n<a href=\"https://example.test/deal\"><img alt=\"Annual report\" src=\"https://example.test/banner\"></a>"
	msg, _, err := a.parseMaildirMessage([]byte(raw), "reader@example.test")
	if err != nil || msg.Snippet != "Annual report" || msg.BodyText != "Annual report" {
		t.Fatalf("text=%q preview=%q html=%q err=%v", msg.BodyText, msg.Snippet, msg.BodyHTML, err)
	}
	if got := emailPlainBody(msg.BodyText, msg.BodyHTML, msg.Snippet); got != "Annual report (https://example.test/deal)" {
		t.Errorf("notification=%q", got)
	}
}

func TestMailParseHTMLOnlyKeepsNumberedSteps(t *testing.T) {
	a := newTestApp(t)
	const link = "https://example.test/settings"
	const rich = "<p>Setup</p><ol>\n<li><p>Sign in</p></li>\n<li>\n<a href='" + link + "'>Open settings</a></li>\n</ol><p>Done</p>"
	raw := "From: notes@example.test\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + rich
	msg, _, err := a.parseMaildirMessage([]byte(raw), "reader@example.test")
	if err != nil {
		t.Fatal(err)
	}
	const want = "Setup\n\n1. Sign in\n2. Open settings\n\nDone"
	if msg.BodyText != want || msg.Snippet != "Setup 1. Sign in 2. Open settings Done" {
		t.Fatalf("body=%q snippet=%q", msg.BodyText, msg.Snippet)
	}
	const legacy = "Setup\n\n•\nSign in\n\n•\nOpen settings\n\nDone"
	for _, body := range []string{want, legacy} {
		if got, expected := emailPlainBody(body, msg.BodyHTML, msg.Snippet), strings.Replace(body, "Open settings", "Open settings ("+link+")", 1); got != expected {
			t.Errorf("body=%q notification=%q want=%q", body, got, expected)
		}
	}
}

func TestMailHTMLTextKeepsOrderedListCounters(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{"<ol start='4'><li>A</li><li value='8'>B</li><li>C</li></ol>", "4. A\n8. B\n9. C"},
		{"<ol reversed><li>A<ol><li>Nested</li></ol></li><li>B</li></ol>", "2. A\n1. Nested\n1. B"},
		{"<ol reversed start='0'><li>A<ul><li>Detail</li></ul></li><li>B</li></ol>", "0. A\n• Detail\n-1. B"},
		{"<ol start='invalid'><li>A</li><li value='4294967296'>B</li></ol>", "1. A\n2. B"},
		{"<ol reversed><li>A</li><li style='display:none' value='8'>Hidden</li><li>B</li></ol>", "2. A\n1. B"},
	} {
		if got := htmlToPlainText(tc.source); got != tc.want {
			t.Errorf("html=%q text=%q want=%q", tc.source, got, tc.want)
		}
	}
}

func TestMailPlainTextKeepsDistinctAnchorDestinations(t *testing.T) {
	const target = "https://example.test/report"
	for _, tc := range []struct{ label, want string }{
		{target, target},
		{"Open " + target + " now", "Open " + target + " now"},
		{target + "/archive", target + "/archive (" + target + ")"},
		{target + "?year=2025", target + "?year=2025 (" + target + ")"},
		{"https://other.test/?url=" + target, "https://other.test/?url=" + target + " (" + target + ")"},
	} {
		rich := `<p>Summary</p><p><a href="` + target + `">` + tc.label + `</a></p>`
		stored := mailHTMLText(rich, false)
		if stored != "Summary\n\n"+tc.label {
			t.Errorf("unexpected stored text %q", stored)
		}
		if got := emailPlainBody(stored, rich, ""); got != "Summary\n\n"+tc.want {
			t.Errorf("label=%q notification=%q want=%q", tc.label, got, tc.want)
		}
	}
}

func TestEmailPlainBodyRestoresLinksAcrossAnchorVariants(t *testing.T) {
	const text = "Hello\n\nOpen report"
	const href = "https://example.test/annual"
	for _, tag := range []string{"<A ", "<a\r\n", "<A\t", "<a\f"} {
		rich := "<p>Hello</p><p>" + tag + "HREF='" + href + "'>Open report</a></p>"
		if got := emailPlainBody(text, rich, ""); got != text+" ("+href+")" {
			t.Errorf("%q notification=%q", tag, got)
		}
		if got := emailPlainBody("Different\ntext", rich, ""); got != "Different\ntext" {
			t.Errorf("replaced separate plain body: %q", got)
		}
		if got := emailPlainBody(text, strings.Replace(rich, href, "javascript:bad()", 1), ""); got != text {
			t.Errorf("unsafe target in notification: %q", got)
		}
	}
}

func BenchmarkNormalizeMailBody(b *testing.B) {
	for _, tc := range []struct{ name, line string }{
		{"plain", "Order 1234 is ready. View details in your account."},
		{"unicode", "您的订单已发货。 请查看物流信息。"},
		{"spaces", "  Order  1234	  is ready.   "},
	} {
		body := strings.TrimSuffix(strings.Repeat(tc.line+"\n", 1500), "\n")
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				normalizePlainBody(body)
			}
		})
	}
}

func TestNormalizeMailBodyCanonical(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"one\n\ntwo\n• item", "one\n\ntwo\n• item"},
		{"一\n\n• 二", "一\n• 二"},
		{"a\n\n•\n\n•b", "a\n\n•\n\n•b"},
		{"a\n\n\nb", "a\n\nb"},
		{"a \nb\n", "a\nb"},
		{"a\n b\u0085c\u2028d", "a\nb c d"},
		{"\n\na  b", "a b"},
	} {
		if got := normalizePlainBody(tc.input); got != tc.want || normalizePlainBody(got) != got {
			t.Fatalf("input=%q got=%q want=%q", tc.input, got, tc.want)
		}
	}
}

func TestMailParseIgnoresHiddenPreviewInPlainText(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	const raw = "From: notes@example.test\r\nMessage-ID: <preview@example.test>\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" +
		`<div style="color:red;display:none"><a href="https://example.test/hidden">OTP: 112233</a><img alt="preheaderonly" src="cid:wrong"></div>` +
		`<p>Verification code: 765432</p><p><a href="https://example.test/open">Sign in</a></p>`
	msg, files, err := a.parseMaildirMessage([]byte(raw), mb.Address)
	if err != nil {
		t.Fatal(err)
	}
	const want = "Verification code: 765432\n\nSign in"
	if msg.BodyText != want || msg.Snippet != "Verification code: 765432 Sign in" {
		t.Errorf("body=%q preview=%q", msg.BodyText, msg.Snippet)
	}
	if got := emailPlainBody(msg.BodyText, msg.BodyHTML, msg.Snippet); got != want+" (https://example.test/open)" {
		t.Errorf("notification=%q", got)
	}
	msg.MailboxID, msg.FolderID = mb.ID, inbox
	id, err := a.insertMessage(t.Context(), msg, files)
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/mail/messages?mailboxId=" + mb.ID + "&q=body:"
	page := getMailMessagePage(t, client, base+"765432")
	if len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].VerificationCode != "765432" {
		t.Error("visible verification code missing from mail list")
	}
	if page := getMailMessagePage(t, client, base+"preheaderonly"); page.TotalCount != 0 {
		t.Error("hidden image appeared in search")
	}
}

func TestMailPlainTextInlineDisplayPrecedence(t *testing.T) {
	for _, tc := range []struct{ attrs, want string }{
		{`hidden`, "AB"}, {`style="DISPLAY : None !important; display:block"`, "AB"},
		{`style="display:none; display:inline"`, "AXB"},
		{`style="display:block!important;display:none"`, "A\nX\nB"},
		{`style="font-family:'display:none'"`, "AXB"},
		{`style="--display:none"`, "AXB"},
		{`style="display : none ! important"`, "AB"},
	} {
		if got := htmlToPlainText("A<span " + tc.attrs + "><b>X</b></span>B"); got != tc.want {
			t.Errorf("%s got %q want %q", tc.attrs, got, tc.want)
		}
	}
}
