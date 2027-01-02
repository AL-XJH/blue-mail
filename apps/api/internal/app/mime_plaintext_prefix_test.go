package app

import (
	"fmt"
	"strings"
	"testing"
)

func TestPlainMailHTMLLateEntitiesMatchFullEscape(t *testing.T) {
	for _, prefixSize := range []int{0, 63, 4095, 4096, 4097, 256 << 10} {
		for _, tail := range []string{"&a=1&b=2\n\n", "<value\n", ">value\n", "&amp; <value>\n中文 & مرحبا"} {
			t.Run(fmt.Sprintf("%d/%q", prefixSize, tail[:1]), func(t *testing.T) {
				// No report, quote, or signature blocks: only ordinary lines.
				prefix := strings.Repeat("a", prefixSize)
				if prefixSize > 0 {
					prefix = prefix[:prefixSize-1] + "\n"
				}
				input := prefix + tail
				got := plainMailHTML(input)
				if strings.Contains(got, "<span") {
					t.Fatal("ordinary text unexpectedly became a block")
				}
				start := strings.IndexByte(got, '>')
				if start < 0 || got[start+1:] != htmlEscape(input)+"</p>" {
					t.Fatalf("HTML differs from full escaping for %d-byte prefix", prefixSize)
				}
			})
		}
	}
	input := strings.Repeat("ordinary log entry\r\n", 1024) + "\r\nhttps://example.test/?a=1&b=2\r"
	normalized := strings.ReplaceAll(strings.ReplaceAll(input, "\r\n", "\n"), "\r", "\n")
	got := plainMailHTML(input)
	if start := strings.IndexByte(got, '>'); start < 0 || got[start+1:] != htmlEscape(normalized)+"</p>" {
		t.Fatal("line endings or blank lines changed before late entities")
	}
}

func BenchmarkPlainMailHTMLLateEntities(b *testing.B) {
	for _, size := range []int{4 << 10, 256 << 10} {
		line := strings.Repeat("a", 255) + "\n"
		prefix := strings.Repeat(line, size/len(line))
		for _, position := range []string{"late", "early", "none"} {
			b.Run(fmt.Sprintf("%d/%s", size, position), func(b *testing.B) {
				input := prefix
				switch position {
				case "late":
					input += "https://example.test/?a=1&b=2&c=3"
				case "early":
					input = "&start=1\n" + input
				}
				b.SetBytes(int64(len(input)))
				for b.Loop() {
					if got := plainMailHTML(input); len(got) < len(input) {
						b.Fatal("short HTML")
					}
				}
			})
		}
	}
}
