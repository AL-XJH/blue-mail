package app

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Keep the previous extraction algorithm as a differential test and benchmark.
func extractEmailStylesBeforeScan(value string) ([]string, string) {
	styles := []string{}
	withoutStyles := emailStyleTagRe.ReplaceAllStringFunc(value, func(tag string) string {
		match := emailStyleTagRe.FindStringSubmatch(tag)
		if len(match) != 3 {
			return ""
		}
		attrs, css := strings.ToLower(strings.TrimSpace(match[1])), match[2]
		if attrs != "" && !regexp.MustCompile(`^\s*type\s*=\s*["']?text/css["']?\s*$`).MatchString(attrs) || !safeEmailCSSBlock(css) {
			return ""
		}
		styles = append(styles, `<style type="text/css">`+css+`</style>`)
		return ""
	})
	return styles, withoutStyles
}

func sanitizeEmailStylesBeforeScan(policy *HTMLPolicy, value string) string {
	styles, body := extractEmailStylesBeforeScan(value)
	clean := policy.policy.Sanitize(body)
	if len(styles) == 0 {
		return clean
	}
	return strings.Join(styles, "") + clean
}

func TestEmailStyleExtractionMatchesPreviousLayout(t *testing.T) {
	policy := NewHTMLPolicy()
	for _, value := range []string{
		"", "plain 中文 text", "<p>Mail without styles</p>",
		"<style>.first{color:red}</style>",
		"before<style>\n.container{max-width:600px;margin:0 auto}\n</style>after",
		`<STYLE TYPE = 'TEXT/CSS'>.first{color:red}</STYLE><p>Between</p><style type=text/css>.last{color:blue}</style>tail`,
		`<style type="text/plain">ignored</style><p>Body</p><style type="text/css">.last{color:blue}</style>`,
		"<style></style><style>   </style>\n<p>Empty styles</p>",
		"<style>" + standardMailStyle + "</style><div class=\"container\">Card</div>",
		"<style>unterminated\n<p>Body</p>",
		"<style>.outer{}<style>.inner{}</style>tail</style>",
		strings.Repeat("<p>中文正文</p>", 1500) + "<style>" + standardMailStyle + "</style>",
		"<style type=\"text/css\">" + strings.Repeat("/* CSS */\n", 6000) + standardMailStyle + "</style>",
	} {
		wantStyles, wantBody := extractEmailStylesBeforeScan(value)
		gotStyles, gotBody := extractSafeEmailStyles(value)
		if !slices.Equal(gotStyles, wantStyles) || gotBody != wantBody {
			t.Errorf("style extraction changed layout for %d-byte input", len(value))
		}
		if got, want := policy.Sanitize(value), sanitizeEmailStylesBeforeScan(policy, value); got != want {
			t.Errorf("sanitized layout changed for %d-byte input", len(value))
		}
	}
}

var extractedMailStyleSink []string
var extractedMailBodySink string

func BenchmarkExtractEmailStyles(b *testing.B) {
	for _, tc := range []struct{ name, html string }{
		{"NoStyles", "<div>Mail body without a style block</div>"},
		{"FourTypedStyles", strings.Repeat(`<style type="text/css">`+standardMailStyle+`</style><p>Mail body</p>`, 4)},
		{"FourBareStyles", strings.Repeat(`<style>`+standardMailStyle+`</style><p>Mail body</p>`, 4)},
		{"LargeTypedBlock", `<style type="text/css">` + strings.Repeat("/* CSS */\n", 6000) + standardMailStyle + `</style><p>Mail body</p>`},
	} {
		for _, implementation := range []struct {
			name string
			run  func(string) ([]string, string)
		}{{"before", extractEmailStylesBeforeScan}, {"after", extractSafeEmailStyles}} {
			b.Run(tc.name+"/"+implementation.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					extractedMailStyleSink, extractedMailBodySink = implementation.run(tc.html)
				}
			})
		}
	}
}

func BenchmarkSanitizeEmailStandardStyles(b *testing.B) {
	policy := NewHTMLPolicy()
	value := strings.Repeat(`<style type="text/css">`+standardMailStyle+`</style><div class="container"><p>Mail body</p></div>`, 4)
	for _, implementation := range []struct {
		name string
		run  func(string) string
	}{{"before", func(s string) string { return sanitizeEmailStylesBeforeScan(policy, s) }}, {"after", policy.Sanitize}} {
		b.Run(implementation.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				extractedMailBodySink = implementation.run(value)
			}
		})
	}
}
