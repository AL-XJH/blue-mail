package app

import (
	"strings"
	"testing"
)

func TestNormalizeMailTextPartKeepsBoundaryBytes(t *testing.T) {
	for _, text := range []string{
		"", "x", "xx", " \t\r\n", " A  B ", "\n\n A\tB \n\n\n",
		"\u3000正文\u00a0  内容\u3000", " a\xff  b ", "\n•  A\n\n• B\n",
		strings.Repeat("普通正文 ", 4096),
	} {
		for _, before := range []bool{false, true} {
			for _, after := range []bool{false, true} {
				left, right := "", ""
				if before {
					left = "x"
				}
				if after {
					right = "x"
				}
				// The boundary context must reach the normalizer unchanged.
				want := normalizePlainBody(left + text + right)
				want = want[len(left) : len(want)-len(right)]
				if got := normalizeMailTextPart(text, before, after); got != want {
					t.Fatalf("len=%d before=%t after=%t: normalized bytes changed", len(text), before, after)
				}
			}
		}
	}
}

func TestMailTextBetweenPreservedBlocksKeepsLayout(t *testing.T) {
	const rich = "<pre>  first\tvalue</pre><p>  正文  A\t B </p><pre>  last\tvalue</pre>"
	const want = "  first\tvalue\n\n正文 A B\n\n  last\tvalue"
	if got := mailHTMLText(rich, false); got != want {
		t.Fatalf("text=%q, want=%q", got, want)
	}
}

func BenchmarkMailTextPartBetweenPreservedBlocks(b *testing.B) {
	for _, tc := range []struct{ name, text string }{
		{"ASCII256KiB", strings.Repeat("message text ", 20164)},
		{"CJK256KiB", strings.Repeat("普通正文", 21845)},
		{"Whitespace256KiB", strings.Repeat("  message\t text\n", 16384)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.text)))
			for b.Loop() {
				if normalizeMailTextPart(tc.text, true, true) == "" {
					b.Fatal("empty text")
				}
			}
		})
	}
}
