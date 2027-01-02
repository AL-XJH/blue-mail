package app

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestPlainMailHTMLDirectionBlocks(t *testing.T) {
	const numbers = "2027-01-02 12:30:45\t123456.78\t00123456\n"
	for _, tc := range []struct {
		name string
		text string
		dirs []string
	}{
		{"late RTL in block", strings.Repeat(numbers, 5000) + "00000000\t123456.78\tمرحبا\n", []string{"rtl", "rtl"}},
		{"late LTR in block", strings.Repeat(numbers, 5000) + "00000000\t123456.78\t完了\n", []string{"ltr", "ltr"}},
		{"first strong at block start", "مرحبا\t12\nشاي\t34\n", []string{"rtl", "rtl"}},
		{"first strong after block", numbers + numbers + "\nمرحبا", []string{"rtl", "ltr"}},
		{"first strong before block", "مرحبا\n" + numbers + "End\t12\t34\n", []string{"rtl", "ltr"}},
		{"different block directions", numbers + "00000000\t123456.78\tمرحبا\n\nEnd\t12\nOther\t34\n", []string{"rtl", "rtl", "ltr"}},
		{"CRLF positions", strings.ReplaceAll(numbers+"00000000\t123456.78\tمرحبا\n", "\n", "\r\n"), []string{"rtl", "rtl"}},
		{"no strong character", numbers + numbers, []string{"ltr", "ltr"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := plainMailHTML(tc.text)
			doc, err := html.Parse(strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			var dirs []string
			for node := range doc.Descendants() {
				if node.Type == html.ElementNode && (node.Data == "p" || node.Data == "span") {
					for _, attr := range node.Attr {
						if attr.Key == "dir" {
							dirs = append(dirs, attr.Val)
						}
					}
				}
			}
			if !slices.Equal(dirs, tc.dirs) {
				t.Errorf("block directions=%v, want %v", dirs, tc.dirs)
			}
			if got := mailHTMLText(body, false); got != strings.ReplaceAll(tc.text, "\r\n", "\n") {
				t.Error("rendered HTML changed report text")
			}
		})
	}
}

func BenchmarkPlainMailHTMLLateDirection(b *testing.B) {
	const numbers = "2027-01-02 12:30:45\t123456.78\t00123456\n"
	for _, tc := range []struct{ name, text string }{
		{"late LTR", strings.Repeat(numbers, 5000) + "00000000\t123456.78\t完了\n"},
		{"late RTL", strings.Repeat(numbers, 5000) + "00000000\t123456.78\tمرحبا\n"},
		{"early LTR", "Readings\n" + strings.Repeat(numbers, 5000)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				plainMailHTML(tc.text)
			}
		})
	}
}
