package app

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTelegramChunksKeepDisplayCells(t *testing.T) {
	for name, cell := range map[string]string{
		"accent":    "e\u0301",
		"skin-tone": "👍🏽",
		"flag":      "🇨🇳",
		"variation": "✈️",
		"keycap":    "1️⃣",
		"family":    "👩‍👩‍👧‍👦",
	} {
		t.Run(name, func(t *testing.T) {
			prefix := strings.Repeat("a", telegramPreviewBodyMaxRunes-1)
			chunk, rest := takeTelegramChunk(prefix + cell + "tail")
			if chunk != prefix || rest != cell+"tail" {
				t.Fatalf("display cell split: chunk tail=%q rest=%q", chunk[max(0, len(chunk)-32):], rest)
			}
			payload := telegramNotificationPayload{Body: prefix + cell + "tail"}
			first, pages := telegramPreviewPage(payload, 1)
			second, _ := telegramPreviewPage(payload, 2)
			if pages != 2 || first != prefix+"\n1 / 2" || second != cell+"tail\n2 / 2" {
				t.Fatalf("preview pages=%d first runes=%d second=%q", pages, utf8.RuneCountInString(first), second)
			}
			prefix = strings.Repeat("a", telegramPreviewBodyMaxRunes-utf8.RuneCountInString(cell))
			chunk, rest = takeTelegramChunk(prefix + cell + "tail")
			if chunk != prefix+cell || rest != "tail" {
				t.Fatalf("cell ending at limit moved: chunk runes=%d rest=%q", utf8.RuneCountInString(chunk), rest)
			}
		})
	}
}

func TestTelegramChunksMakeProgressOnOversizedCell(t *testing.T) {
	input := "e" + strings.Repeat("\u0301", telegramPreviewBodyMaxRunes*3+17) + "tail"
	var output strings.Builder
	pages := 0
	for rest := input; rest != ""; {
		chunk, next := takeTelegramChunk(rest)
		if chunk == "" || len(next) >= len(rest) || utf8.RuneCountInString(chunk) > telegramPreviewBodyMaxRunes || !utf8.ValidString(chunk) {
			t.Fatalf("pagination failed: chunk bytes=%d rest bytes=%d next bytes=%d", len(chunk), len(rest), len(next))
		}
		output.WriteString(chunk)
		rest = next
		pages++
	}
	if output.String() != input || pages != 4 {
		t.Fatalf("page contents changed: pages=%d bytes=%d want=%d", pages, output.Len(), len(input))
	}
}
