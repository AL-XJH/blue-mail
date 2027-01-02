package app

import (
	"strings"
	"testing"
)

func TestNormalizeContentIDPreservesLengthAndHeaderRules(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"empty", "", ""},
		{"whitespace", " \t\r\n", ""},
		{"brackets", " \t< logo@example.test >\r\n", "logo@example.test"},
		{"first token", "logo@example.test second", "logo@example.test"},
		{"trailing token", "<logo@example.test> second", "logo@example.test"},
		{"unclosed bracket", "<logo@example.test second", "<logo@example.test second"},
		{"empty brackets", "< >", ""},
		{"ascii boundary", "<" + strings.Repeat("a", 512) + ">", strings.Repeat("a", 512)},
		{"ascii truncation", "<" + strings.Repeat("a", 513) + ">", strings.Repeat("a", 512)},
		{"two byte boundary", "<" + strings.Repeat("é", 256) + ">", strings.Repeat("é", 256)},
		{"over byte boundary", "<" + strings.Repeat("字", 171) + ">", strings.Repeat("字", 171)},
		{"unicode rune boundary", "<" + strings.Repeat("字", 512) + ">", strings.Repeat("字", 512)},
		{"unicode truncation", "<" + strings.Repeat("字", 513) + ">", strings.Repeat("字", 512)},
		{"invalid short", "<x\xff\xfe>", "x\xff\xfe"},
		{"invalid over byte boundary", "<" + strings.Repeat("é", 255) + "x\xff\xfe>", strings.Repeat("é", 255) + "x\xff\xfe"},
		{"invalid long", "<" + strings.Repeat("\xff", 513) + ">", strings.Repeat("\ufffd", 512)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeContentID(tc.input); got != tc.want {
				t.Fatalf("normalized=%q, want %q", got, tc.want)
			}
		})
	}
}

func contentIDNormalizationBenchCases() []struct{ name, input string } {
	return []struct{ name, input string }{
		{"ascii48", "<" + strings.Repeat("a", 35) + "@example.test>"},
		{"ascii512", "<" + strings.Repeat("a", 512) + ">"},
		{"unicode128", "<" + strings.Repeat("字", 128) + "@example.test>"},
		{"ascii1024", "<" + strings.Repeat("a", 1024) + ">"},
	}
}

var normalizedContentIDBenchSink string

func BenchmarkNormalizeContentID(b *testing.B) {
	for _, tc := range contentIDNormalizationBenchCases() {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				normalizedContentIDBenchSink = normalizeContentID(tc.input)
			}
		})
	}
}
