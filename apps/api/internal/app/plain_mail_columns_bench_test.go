package app

import (
	"strings"
	"testing"
)

var plainMailColumnBenchSink []plainMailBlock

func plainMailColumnBenchCases() []struct{ name, text string } {
	return []struct{ name, text string }{
		{"spaceReport5000", strings.Repeat(strings.Repeat("a", 100)+"    12345678901234567890\n", 5000)},
		{"tabReport5000", strings.Repeat(strings.Repeat("a", 100)+"\t12345678901234567890\n", 5000)},
		{"mixedReport5000", strings.Repeat(strings.Repeat("a", 100)+"    12345678901234567890\n", 4999) + "end\t20"},
		{"ordinaryProse", strings.Repeat("Ordinary message text with single spaces.\n", 5000)},
	}
}

func BenchmarkPlainMailColumns(b *testing.B) {
	for _, tc := range plainMailColumnBenchCases() {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.text)))
			for b.Loop() {
				plainMailColumnBenchSink = plainMailColumnBlocks(tc.text)
			}
		})
	}
}
