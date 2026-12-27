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
