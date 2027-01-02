package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTelegramLegacyTextDoesNotSelectHTMLFromContent(t *testing.T) {
	const legacy = "<b>周报</b>\n-----------\nFrom\t:\tTeam <sender@example.test>\nA & B"
	card := telegramCardHTML(telegramMessageContent{Subject: "周报", From: "Team"}, false)
	for _, tc := range []struct {
		name    string
		payload telegramNotificationPayload
		mode    string
	}{
		{"legacy bold prefix", telegramNotificationPayload{Text: legacy}, ""},
		{"legacy ordinary text", telegramNotificationPayload{Text: "周报 <sender@example.test> & team"}, ""},
		{"generated HTML card", telegramNotificationPayload{Text: card, Parts: []string{card}}, "HTML"},
		{"existing plain parts", telegramNotificationPayload{Text: "plain", Parts: []string{"plain"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, _ := telegramWorkerBatchFixture(t, 1)
			requests := make(chan map[string]any, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				requests <- body
				mode, _ := body["parse_mode"].(string)
				if mode != tc.mode {
					w.WriteHeader(http.StatusBadRequest)
					io.WriteString(w, `{"ok":false,"description":"unexpected text format"}`)
					return
				}
				io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
			}))
			t.Cleanup(server.Close)
			a.telegramAPIBaseURL = server.URL
			if _, err := a.db.Exec(`UPDATE telegram_notification_outbox SET payload_json=?`, jsonEncode(tc.payload)); err != nil {
				t.Fatal(err)
			}
			if err := a.processDueTelegramNotifications(t.Context()); err != nil {
				t.Fatal(err)
			}
			var delivered, attempts, parts int
			var lastError string
			if err := a.db.QueryRow(`SELECT delivered_at IS NOT NULL,last_error,attempt_count,delivered_parts FROM telegram_notification_outbox`).Scan(&delivered, &lastError, &attempts, &parts); err != nil {
				t.Fatal(err)
			}
			if delivered != 1 || lastError != "" || attempts != 1 || parts != 1 {
				t.Errorf("delivered=%d error=%q attempts=%d parts=%d, want 1/empty/1/1", delivered, lastError, attempts, parts)
			}
			select {
			case body := <-requests:
				mode, _ := body["parse_mode"].(string)
				if mode != tc.mode || body["text"] != tc.payload.Text {
					t.Errorf("format=%q text preserved=%t, want format %q", mode, body["text"] == tc.payload.Text, tc.mode)
				}
			default:
				t.Fatal("worker did not send a request")
			}
			if err := a.processDueTelegramNotifications(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(requests) != 0 {
				t.Error("completed notification was sent again")
			}
		})
	}
}
