package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTranslateTelegramPayloadUsesVisiblePreview(t *testing.T) {
	const line = "Please review invoice details."
	for _, tc := range []struct {
		name, body, input, want string
	}{
		{"more than 200 characters", strings.Repeat(line+"\n", 8), strings.TrimSpace(strings.Repeat(line+"\n", 8)), "译文"},
		{"twelve lines with omitted remainder", strings.Repeat(line+"\n", 12) + strings.Repeat("Original remainder. ", 1000), strings.TrimSpace(strings.Repeat(line+"\n", 12)), "译文\n…"},
		{"space at character 200", strings.Repeat("word ", 40) + "please check details", strings.Repeat("word word word word word word\n", 6) + "word word word word please check\ndetails", "译文"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTranslateCache(t)
			t.Cleanup(func() { resetTranslateCache(t) })
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if err := r.ParseForm(); err != nil || len(r.Form["q"]) != 1 || r.Form.Get("q") != tc.input {
					t.Errorf("translation input=%q, want %q, err=%v", r.Form["q"], tc.input, err)
				}
				_ = json.NewEncoder(w).Encode([][]string{{"译文", "en"}})
			}))
			defer server.Close()
			overrideEndpoints(t, server.URL, server.URL, server.URL)
			a := &App{}
			a.updateConfig(func(cfg *Config) { cfg.MailTranslateEnabled, cfg.TelegramTranslateEnabled = true, true })
			payload := telegramNotificationPayload{Body: tc.body, Subject: "账单", Text: "original card"}
			got := a.translateTelegramPayload(t.Context(), payload)
			if hits.Load() != 1 || got.Body != tc.want || len(got.Parts) != 1 || strings.Contains(got.Text, "word") || strings.Contains(got.Text, "Original") || strings.Contains(got.Text, "Please") {
				t.Fatalf("requests=%d translated body=%.160q card=%.500q", hits.Load(), got.Body, got.Text)
			}
			if strings.Contains(got.Text, "…") != strings.Contains(tc.want, "…") {
				t.Errorf("card omission marker=%q", got.Text)
			}
		})
	}
}
