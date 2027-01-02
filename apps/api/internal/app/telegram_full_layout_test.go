package app

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func telegramFullBodyForTest(t *testing.T, card string) string {
	t.Helper()
	for _, tag := range []string{"pre", "blockquote"} {
		if _, body, ok := strings.Cut(card, "<"+tag+">"); ok {
			content, _, closed := strings.Cut(body, "</"+tag+">")
			if !closed {
				t.Fatalf("unclosed %s body", tag)
			}
			return html.UnescapeString(content)
		}
	}
	t.Fatal("full card has no body")
	return ""
}

func TestTelegramFullPreviewPreservesLayoutAcrossPages(t *testing.T) {
	body := strings.Repeat("    项目  A&B      数量\n\t子项 <one>\t12\n\n\n", 180) + "    末项  结束  "
	payload := telegramNotificationPayload{Subject: "Report", From: "Sender", Body: body}
	_, pages := telegramPreviewPage(payload, 1)
	if pages < 2 {
		t.Fatalf("page count=%d, want multiple pages", pages)
	}
	var rebuilt strings.Builder
	for page := 1; page <= pages; page++ {
		card, count := telegramPreviewPage(payload, page)
		if count != pages || telegramVisibleRuneLen(card) > 4096 {
			t.Fatalf("page %d: count=%d visible length=%d", page, count, telegramVisibleRuneLen(card))
		}
		if !strings.Contains(card, "<pre>") {
			t.Errorf("page %d: formatted body needs a preformatted block", page)
		}
		rebuilt.WriteString(telegramFullBodyForTest(t, card))
	}
	if rebuilt.String() != body {
		t.Errorf("full pages changed whitespace: got %d bytes, want %d", rebuilt.Len(), len(body))
	}
	if card, count := telegramPreviewPage(payload, pages+1); card != "" || count != pages {
		t.Errorf("out-of-range page returned content or changed count")
	}
}

func TestTelegramFullChunksKeepDisplayCells(t *testing.T) {
	for _, cell := range []string{"e\u0301", "👍🏽", "🇨🇳", "✈️", "1️⃣", "👩‍👩‍👧‍👦"} {
		prefix := "  " + strings.Repeat("a", telegramPreviewBodyMaxRunes-3)
		tail := cell + "\t  tail  "
		chunk, rest := takeTelegramFullChunk(prefix + tail)
		if chunk != prefix || rest != tail {
			t.Errorf("full chunk split %q or discarded layout", cell)
		}
	}
	input := "  e" + strings.Repeat("\u0301", telegramPreviewBodyMaxRunes*3+17) + "  tail  "
	var rebuilt strings.Builder
	for remaining := input; remaining != ""; {
		chunk, rest := takeTelegramFullChunk(remaining)
		if chunk == "" || len(rest) >= len(remaining) {
			t.Fatal("full chunk made no progress")
		}
		rebuilt.WriteString(chunk)
		remaining = rest
	}
	if rebuilt.String() != input {
		t.Error("oversized cell changed full body")
	}
}

func TestTelegramQueuedFullPreviewPreservesLayout(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mailbox, id := seedTelegramBackfill(t, a)
	want := "    Parent  Qty\n\tChild A  12\n\n\n    Child <B> & C  34  "
	calls := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Text string `json:"text"`
			Mode string `json:"parse_mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request.Mode != "HTML" || !strings.HasSuffix(r.URL.Path, "/editMessageText") {
			t.Error("unexpected full preview request")
		}
		calls <- request.Text
		io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	for _, tc := range []struct{ name, text, rich string }{
		{"plain CRLF", strings.ReplaceAll(want, "\n", "\r\n"), ""},
		{"independent alternatives", want, `<p>Another body <a href="https://example.test/">link</a></p>`},
		{"HTML pre", "", "<pre>" + html.EscapeString(want) + "</pre>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := a.db.Exec(`UPDATE messages SET subject='Report',from_name='Sender',body_text=?,body_html=?,received_at=? WHERE id=?`, tc.text, tc.rich, queueTimestamp(a.now()), id); err != nil {
				t.Fatal(err)
			}
			if added, err := a.enqueueTelegramNotification(t.Context(), user, mailbox, id, tc.name, false); !added || err != nil {
				t.Fatalf("enqueue added=%t err=%v", added, err)
			}
			var raw string
			if err := a.db.QueryRow(`SELECT payload_json FROM telegram_notification_outbox WHERE message_id=? AND rule_id=?`, id, tc.name).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var payload telegramNotificationPayload
			if err := json.Unmarshal([]byte(raw), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Body != want {
				t.Errorf("queued body changed layout: got %q want %q", payload.Body, want)
			}
			compact := telegramCardHTML(telegramMessageContent{Subject: payload.Subject, From: payload.From, FromAddress: payload.FromAddress, Body: normalizePlainBody(want), ReceivedAt: payload.SentAt}, false)
			if payload.Text != compact || len(payload.Parts) != 1 || payload.Parts[0] != compact {
				t.Error("compact preview changed")
			}
			card, pages := telegramPreviewPage(payload, 1)
			if pages != 1 {
				t.Fatalf("short body has %d pages", pages)
			}
			if err := a.editTelegramMessage(t.Context(), testTelegramBotToken, "123", 1, card, true, nil); err != nil {
				t.Fatal(err)
			}
			if got := telegramFullBodyForTest(t, <-calls); got != want {
				t.Errorf("delivered full body=%q, want %q", got, want)
			}
		})
	}
}
