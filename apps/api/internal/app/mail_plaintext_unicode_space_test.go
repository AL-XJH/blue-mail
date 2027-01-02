package app

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestNormalizedPlainBodyChecksEveryUnicodeSpace(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		value := "甲" + string(r) + "乙"
		want := r == ' ' || r == '\n' || !unicode.IsSpace(r)
		if got := isNormalizedPlainBody(value); got != want {
			t.Fatalf("rune U+%04X: normalized=%t, want %t", r, got, want)
		}
	}
	for _, value := range []string{"甲\xff乙", "甲\xfe\xff乙", string(utf8.RuneError), "甲\U0001f600乙", "\U0010ffff"} {
		if !isNormalizedPlainBody(value) || normalizePlainBody(value) != value {
			t.Fatalf("non-whitespace text changed: %q", value)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"甲\u3000乙", "甲 乙"},
		{"甲\u00a0乙\u2028丙", "甲 乙 丙"},
		{"\u3000甲\u3000", "甲"},
		{"甲\n\n• 乙", "甲\n• 乙"},
	} {
		if got := normalizePlainBody(tc.input); got != tc.want {
			t.Fatalf("normalized %q=%q, want %q", tc.input, got, tc.want)
		}
	}
}

func plainBodyUnicodeBenchCases() []struct{ name, text string } {
	return []struct{ name, text string }{
		{"cjk20000", strings.Repeat("这是每日库存报表", 2500)},
		{"cjkParagraphs", strings.TrimSuffix(strings.Repeat("物料数量已核对\n", 2500), "\n")},
		{"asciiLong", strings.Repeat("Current inventory has been checked. ", 2500) + "Done"},
		{"asciiShort", "Inventory checked"},
		{"requiresNormalization", "中文\u3000报告"},
	}
}

var normalizedPlainBodyBenchSink bool

func BenchmarkNormalizedPlainBodyUnicode(b *testing.B) {
	for _, tc := range plainBodyUnicodeBenchCases() {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.text)))
			for b.Loop() {
				normalizedPlainBodyBenchSink = isNormalizedPlainBody(tc.text)
			}
		})
	}
}
