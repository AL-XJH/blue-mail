package app

import (
	"encoding/base64"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

const mailLayoutSample = `<table style="table-layout:fixed;width:100%"><tr><th colspan="2" style="border-bottom:1px solid #ddd">账单</th></tr>` +
	`<tr><td style="border-right:1px solid #eee">合计</td><td style="border-top-color:#333">42</td></tr></table>` +
	`<blockquote style="border-left:3px solid #ccc;padding-left:8px"><p>原文</p></blockquote>`

func TestMailParseHTMLTableAndQuoteLayout(t *testing.T) {
	encoded, err := simplifiedchinese.GBK.NewEncoder().String(mailLayoutSample)
	if err != nil {
		t.Fatal(err)
	}
	raw := "Content-Type: text/html; charset=gb2312\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(encoded))
	msg, _, err := parseExternalIMAPRawForSnippet([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if msg.BodyText != "账单\n\n合计 42\n\n原文" || msg.Snippet != "账单 合计 42 原文" {
		t.Errorf("text=%q snippet=%q", msg.BodyText, msg.Snippet)
	}
	for _, want := range []string{
		`<table style="table-layout: fixed`, `colspan="2"`, "border-bottom: 1px solid #ddd",
		"border-right: 1px solid #eee", "border-top-color: #333",
		`<blockquote style="border-left: 3px solid #ccc`, "<p>原文</p></blockquote>",
	} {
		if !strings.Contains(msg.BodyHTML, want) {
			t.Errorf("missing %q in %s", want, msg.BodyHTML)
		}
	}
}

func TestMailLayoutStyleLimits(t *testing.T) {
	policy := NewHTMLPolicy()
	clean := policy.Sanitize(`<table style="table-layout:auto !important"><tr><td style="table-layout:fixed;border-left:url(https://example.test/b);border-bottom-width:2px">A</td></tr></table>` +
		`<table style="table-layout:invalid"><tr><td>B</td></tr></table>`)
	if !strings.Contains(clean, "table-layout: auto") || !strings.Contains(clean, "border-bottom-width: 2px") ||
		strings.Count(clean, "table-layout") != 1 || strings.Contains(clean, "border-left") || strings.Contains(clean, "example.test") {
		t.Fatalf("unexpected layout styles: %s", clean)
	}
}

func BenchmarkMailLayoutSanitize(b *testing.B) {
	policy := NewHTMLPolicy()
	b.ReportAllocs()
	for b.Loop() {
		policy.Sanitize(mailLayoutSample)
	}
}
