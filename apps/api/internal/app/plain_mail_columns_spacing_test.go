package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestPlainMailColumnsSpacingPreservesLayout(t *testing.T) {
	for _, tc := range []struct {
		name, report string
		aligned      bool
	}{
		{"wide separator", "A" + strings.Repeat(" ", 32) + "1\nBETA" + strings.Repeat(" ", 29) + "2", true},
		{"leading tabs", "\tA" + strings.Repeat(" ", 32) + "1\n \tBETA" + strings.Repeat(" ", 29) + "2", true},
		{"leading spaces", "  A" + strings.Repeat(" ", 32) + "1\nBETA" + strings.Repeat(" ", 31) + "2", true},
		{"wide characters", "物料甲" + strings.Repeat(" ", 32) + "1\n品乙" + strings.Repeat(" ", 34) + "2", true},
		{"combining character", "e\u0301" + strings.Repeat(" ", 32) + "1\nlong" + strings.Repeat(" ", 29) + "2", true},
		{"right aligned field", "Alpha  7\nBeta  99", true},
		{"wide second field", "A  订单\nBETA  X", true},
		{"separator row", "A  1\n--------------------\nB  2", true},
		{"tab priority", "A  first\t1\nBBBB  next\t2", true},
		{"long separator", "A" + strings.Repeat(" ", 1024) + "1\nBBB" + strings.Repeat(" ", 1022) + "2", true},
		{"unaligned", "A  1\nBBB  2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const intro, outro = "Hello\n", "\nDone"
			text := intro + tc.report + outro
			var want []plainMailBlock
			if tc.aligned {
				want = []plainMailBlock{{start: len(intro), end: len(intro) + len(tc.report), kind: plainReport}}
			}
			if got := plainMailColumnBlocks(text); !slices.Equal(got, want) {
				t.Fatalf("blocks=%+v, want %+v", got, want)
			}
			if got := mailHTMLText(NewHTMLPolicy().Sanitize(plainMailHTML(text)), false); got != text {
				t.Fatalf("HTML text=%q, want %q", got, text)
			}
		})
	}
}

func plainMailSpacedInventory(rows int) string {
	var text strings.Builder
	for i := range rows {
		fmt.Fprintf(&text, "Item%06d%s%03d\n", i, strings.Repeat(" ", 32), i%1000)
	}
	return text.String()
}

func BenchmarkPlainMailColumnsWideSpacing(b *testing.B) {
	text := plainMailSpacedInventory(5000)
	b.ReportAllocs()
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		plainMailColumnBenchSink = plainMailColumnBlocks(text)
	}
}
