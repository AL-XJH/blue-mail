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

func TestMailParseHTMLOnlyReceiptSections(t *testing.T) {
	a := newTestApp(t)
	const link = "https://example.test/order"
	const rich = "<p>Receipt</p><dl><dt>Order</dt><dd><a href='" + link + "'>AB42</a></dd><dt>Amount</dt><dd>25 USD</dd><dd>paid</dd></dl><p>Thanks</p>"
	raw := "From: shop@example.test\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + rich
	msg, _, err := a.parseMaildirMessage([]byte(raw), "reader@example.test")
	if err != nil {
		t.Fatal(err)
	}
	const want = "Receipt\n\nOrder\nAB42\nAmount\n25 USD\npaid\n\nThanks"
	if msg.BodyText != want || msg.Snippet != "Receipt Order AB42 Amount 25 USD paid Thanks" {
		t.Errorf("body=%q snippet=%q", msg.BodyText, msg.Snippet)
	}
	const old = "Receipt\nOrderAB42Amount25 USDpaid\nThanks"
	for _, body := range []string{want, old} {
		expected := strings.Replace(body, "AB42", "AB42 ("+link+")", 1)
		if got := emailPlainBody(body, msg.BodyHTML, ""); got != expected {
			t.Errorf("notification=%q want=%q", got, expected)
		}
	}
}

func TestMailHTMLTextBlockBoundaries(t *testing.T) {
	for _, tc := range []struct{ rich, want string }{
		{"Before<hr>After", "Before\nAfter"},
		{"<dl>\n  <dt>库存</dt>\n <dd>8</dd>\n</dl>", "库存\n8"},
		{"Total<pre>one\ntwo</pre>End", "Total\none\ntwo\nEnd"},
		{"<table><caption>Invoice</caption><tr><td>Item</td><td>Price</td></tr></table>", "Invoice\nItem Price"},
		{"<figure>Report<figcaption>Q1</figcaption></figure>Next", "Report\nQ1\nNext"},
		{"<ul>\n<li><p>First</p></li>\n<li>\n<div>Second</div></li></ul>", "• First\n• Second"},
	} {
		if got := mailHTMLText(tc.rich, false); got != tc.want {
			t.Errorf("html=%q body=%q want=%q", tc.rich, got, tc.want)
		}
	}
}

func TestEmailPlainBodyLegacyBulletBlocks(t *testing.T) {
	const rich = "<ol><li>Start</li></ol><ul><li><p><a href='https://example.test/go'>Continue</a></p></li></ul>"
	for _, body := range []string{"1. Start\n• Continue", "1. Start\n\n•\nContinue", "• Start\n\n•\nContinue"} {
		if got := emailPlainBody(body, rich, ""); got != body+" (https://example.test/go)" {
			t.Errorf("body=%q notification=%q", body, got)
		}
	}
}

func TestMailParseHTMLOnlyContactLinks(t *testing.T) {
	a := newTestApp(t)
	const rich = `<p>Questions?</p><p><a href="mailto:Support%2Bplans@example.test?subject=Review&amp;bcc=hidden@example.test&amp;body=extra">Write to us</a></p>`
	raw := "From: service@example.test\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + rich
	msg, _, err := a.parseMaildirMessage([]byte(raw), "reader@example.test")
	if err != nil || msg.BodyText != "Questions?\n\nWrite to us" || msg.Snippet != "Questions? Write to us" {
		t.Fatalf("body=%q snippet=%q err=%v", msg.BodyText, msg.Snippet, err)
	}
	if got := emailPlainBody(msg.BodyText, msg.BodyHTML, msg.Snippet); got != "Questions?\n\nWrite to us (Support+plans@example.test)" {
		t.Errorf("notification=%q", got)
	}
	if got := emailPlainBody("Separate\ntext", msg.BodyHTML, msg.Snippet); got != "Separate\ntext" {
		t.Errorf("changed original text=%q", got)
	}
}

func TestMailPlainTextContactTargets(t *testing.T) {
	for _, tc := range []struct{ target, label, want string }{
		{"MAILTO:help@example.test", "Help", "Help (help@example.test)"},
		{"mailto:help@example.test?subject=Offer", "help@example.test", "help@example.test"},
		{"mailto:other@example.test", "help@example.test", "help@example.test (other@example.test)"},
		{"mailto:a+b@example.test", "", "a+b@example.test"},
		{"mailto:r%26d%40example.test", "Team", "Team (r&d@example.test)"},
		{"mailto:?to=help@example.test", "Ask", "Ask"},
		{"mailto://example.test/other", "Ask", "Ask"},
		{"mailto://user@example.test", "Ask", "Ask"},
		{"mailto:first@example.test,second@example.test", "Ask", "Ask"},
		{"mailto:a%0d%0aBcc:other@example.test", "Ask", "Ask"},
		{"mailto:a%E2%80%AEb@example.test", "Ask", "Ask"},
		{"mailto:bad%XX@example.test", "Ask", "Ask"},
		{"mailto:help@example.test#fragment", "Ask", "Ask"},
		{"javascript:noop()", "Ask", "Ask"},
	} {
		rich := `<a href="` + tc.target + `">` + tc.label + `</a>`
		if got := htmlToPlainText(rich); got != tc.want {
			t.Errorf("target=%q got=%q want=%q", tc.target, got, tc.want)
		}
		if got := mailHTMLText(rich, false); got != tc.label {
			t.Errorf("stored=%q want=%q", got, tc.label)
		}
	}
}
