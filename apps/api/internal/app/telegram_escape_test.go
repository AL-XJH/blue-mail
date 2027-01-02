package app

import (
	"strings"
	"testing"
)

func TestTelegramEscapeTextPreservesContent(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"empty", "", ""},
		{"plain", "build finished\nnext line\r\n", "build finished\nnext line\r\n"},
		{"mixed", "A&B <item>", "A&amp;B &lt;item&gt;"},
		{"existing entities", "&amp; &#60; &lt;", "&amp;amp; &amp;#60; &amp;lt;"},
		{"quotes", `"single ' double"`, `"single ' double"`},
		{"unicode", "构建 <完成> & café 👩‍💻", "构建 &lt;完成&gt; &amp; café 👩‍💻"},
		{"invalid UTF8", "\xff<&\x00>\xfe", "\xff&lt;&amp;\x00&gt;\xfe"},
		{"adjacent", "&&<<>>", "&amp;&amp;&lt;&lt;&gt;&gt;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := telegramEscapeText(tc.input); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTelegramEscapeTextMatchesPreviousReplacement(t *testing.T) {
	// Exercise every byte at every position, including invalid UTF-8, against
	// the previous implementation so only allocation behavior changes.
	input := make([]byte, 512)
	for shift := range 256 {
		for i := range input {
			input[i] = byte(i + shift)
		}
		value := string(input)
		want := strings.ReplaceAll(value, "&", "&amp;")
		want = strings.ReplaceAll(want, "<", "&lt;")
		want = strings.ReplaceAll(want, ">", "&gt;")
		if got := telegramEscapeText(value); got != want {
			t.Fatalf("shift %d: output differs from previous replacement", shift)
		}
	}
}

var telegramEscapeBenchmarkResult string

func BenchmarkTelegramEscapeText(b *testing.B) {
	for _, tc := range []struct {
		name, input string
	}{
		{"ShortPlain", "build finished successfully"},
		{"LongPlain", strings.Repeat("build completed without warnings\n", 96)},
		{"LongMixed", strings.Repeat("<step>build & test</step>\n", 125)},
		{"Ampersands", strings.Repeat("build & test\n", 240)},
		{"LessThan", strings.Repeat("1 < 2\n", 500)},
		{"GreaterThan", strings.Repeat("2 > 1\n", 500)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for _, impl := range []struct {
				name string
				run  func(string) string
			}{
				{"Previous", func(value string) string {
					value = strings.ReplaceAll(value, "&", "&amp;")
					value = strings.ReplaceAll(value, "<", "&lt;")
					return strings.ReplaceAll(value, ">", "&gt;")
				}},
				{"Current", telegramEscapeText},
			} {
				b.Run(impl.name, func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(int64(len(tc.input)))
					for b.Loop() {
						telegramEscapeBenchmarkResult = impl.run(tc.input)
					}
				})
			}
		})
	}
}
