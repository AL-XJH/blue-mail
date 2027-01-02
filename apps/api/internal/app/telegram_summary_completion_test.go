package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestTelegramSummaryRequiresCompletedResponse(t *testing.T) {
	for _, tc := range []struct {
		name, response, want string
	}{
		{"stop", `{"choices":[{"message":{"content":" completed summary "},"finish_reason":"stop"}]}`, "completed summary"},
		{"omitted reason", `{"choices":[{"message":{"content":"completed summary"}}]}`, "completed summary"},
		{"length", `{"choices":[{"message":{"content":"Payment before 2027-01-"},"finish_reason":"length"}]}`, ""},
		{"filtered", `{"choices":[{"message":{"content":"unfinished"},"finish_reason":"content_filter"}]}`, ""},
		{"tool call", `{"choices":[{"message":{"content":"unfinished"},"finish_reason":"tool_calls"}]}`, ""},
		{"response error", `{"error":{"message":"temporary failure"},"choices":[{"message":{"content":"unfinished"},"finish_reason":"stop"}]}`, ""},
		{"empty", `{"choices":[{"message":{"content":"  "},"finish_reason":"stop"}]}`, ""},
		{"no choice", `{"choices":[]}`, ""},
		{"invalid JSON", `{"choices":`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.response))
			}))
			t.Cleanup(server.Close)
			a := &App{}
			a.setConfig(Config{TelegramSummaryEnabled: true, SummaryAIBaseURL: server.URL, SummaryAIKey: "test", SummaryAIModel: "test"})
			got, err := a.telegramSummarize(t.Context(), "Payment deadline in the message")
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("summary=%q err=%v, want %q, error=%t", got, err, tc.want, tc.want == "")
			}
		})
	}
}

func TestTelegramSummaryIncompleteKeepsCardAndCanRetry(t *testing.T) {
	for _, reason := range []string{"length", "content_filter", "response error"} {
		t.Run(reason, func(t *testing.T) {
			f := newTelegramCallbackReadFixture(t)
			var recovered atomic.Bool
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				finish, content := reason, "Payment before 2027-01-"
				if recovered.Load() {
					finish, content = "stop", "completed summary"
				}
				payload := map[string]any{"choices": []any{map[string]any{
					"message": map[string]string{"content": content}, "finish_reason": finish,
				}}}
				if finish == "response error" {
					payload["error"] = map[string]string{"message": "temporary failure"}
				}
				_ = json.NewEncoder(w).Encode(payload)
			}))
			t.Cleanup(server.Close)
			f.app.updateConfig(func(cfg *Config) { cfg.SummaryAIBaseURL = server.URL })
			var original string
			if err := f.app.db.QueryRow("SELECT payload_json FROM telegram_notification_outbox WHERE id='notice'").Scan(&original); err != nil {
				t.Fatal(err)
			}
			f.callback.Data = "s:notice"
			f.app.handleTelegramCallback(t.Context(), f.settings, &f.callback)
			f.result(t, "sendMessage", "摘要失败，请稍后再试。")
			var after string
			if err := f.app.db.QueryRow("SELECT payload_json FROM telegram_notification_outbox WHERE id='notice'").Scan(&after); err != nil || after != original {
				t.Fatalf("summary failure changed the saved card: err=%v", err)
			}
			recovered.Store(true)
			f.app.handleTelegramCallback(t.Context(), f.settings, &f.callback)
			f.result(t, "editMessageText", "completed summary")
			if hits.Load() != 2 {
				t.Fatalf("summary requests=%d, want failed attempt and retry", hits.Load())
			}
		})
	}
}
