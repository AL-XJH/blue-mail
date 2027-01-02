package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTelegramTranslationKeepsOriginalOnIncompleteResults(t *testing.T) {
	for _, cached := range []string{"subject", "body"} {
		t.Run(cached, func(t *testing.T) {
			resetTranslateCache(t)
			t.Cleanup(func() { resetTranslateCache(t) })
			payload := telegramNotificationPayload{
				Subject: "Your monthly invoice is available",
				Body:    "Your monthly invoice is ready.\nPlease review the document.",
				Text:    "original card", Parts: []string{"original card", "second original part"},
			}
			text, translated := payload.Subject, "月度账单已生成"
			if cached == "body" {
				text, translated = payload.Body, "请查收本月账单，并在下个账期前核对附件。"
			}
			translateCache.put(translateProviderBuiltin, "zh-CN", text, translationResult{text: translated, source: "en"})
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer server.Close()
			oldDict, oldGTX, oldMemory := googleDictEndpoint, googleGTXEndpoint, myMemoryEndpoint
			googleDictEndpoint, googleGTXEndpoint, myMemoryEndpoint = server.URL, server.URL, server.URL
			t.Cleanup(func() { googleDictEndpoint, googleGTXEndpoint, myMemoryEndpoint = oldDict, oldGTX, oldMemory })
			a := &App{}
			a.updateConfig(func(cfg *Config) { cfg.MailTranslateEnabled, cfg.TelegramTranslateEnabled = true, true })
			got := a.translateTelegramPayload(t.Context(), payload)
			if !reflect.DeepEqual(got, payload) {
				t.Error("incomplete translation changed the original card")
			}
			if hits.Load() == 0 {
				t.Error("uncached text was not attempted")
			}
			// Mail translation keeps the existing partial-success behavior.
			out, _, _, err := a.translateTexts(t.Context(), []string{text, "uncached ordinary mail text"}, "zh-CN")
			if err != nil || out[0] != translated || out[1] != "uncached ordinary mail text" {
				t.Errorf("mail partial result changed: %v err=%v", out, err)
			}
			// Complete cached results can still be used after a failed attempt.
			missing := payload.Body
			if cached == "body" {
				missing = payload.Subject
			}
			translateCache.put(translateProviderBuiltin, "zh-CN", missing, translationResult{text: "完整译文", source: "en"})
			before := hits.Load()
			got = a.translateTelegramPayload(t.Context(), payload)
			if got.Subject == payload.Subject || got.Body == payload.Body || len(got.Parts) == 0 || hits.Load() != before {
				t.Error("complete cached translation was not applied together")
			}
		})
	}
}

func TestTelegramTranslationKeepsOriginalWhenOneUpstreamItemFails(t *testing.T) {
	resetTranslateCache(t)
	t.Cleanup(func() { resetTranslateCache(t) })
	payload := telegramNotificationPayload{Subject: "A monthly invoice is ready", Body: strings.Repeat("Please review the attached invoice. ", 3), Text: "original card"}
	var successes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.URL.Path != "/gtx" || r.Form.Get("q") != payload.Subject {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		successes.Add(1)
		json.NewEncoder(w).Encode([]any{[][]string{{"月度账单已生成", payload.Subject}}, nil, "en"})
	}))
	defer server.Close()
	oldDict, oldGTX, oldMemory := googleDictEndpoint, googleGTXEndpoint, myMemoryEndpoint
	googleDictEndpoint, googleGTXEndpoint, myMemoryEndpoint = server.URL+"/dict", server.URL+"/gtx", server.URL+"/memory"
	t.Cleanup(func() { googleDictEndpoint, googleGTXEndpoint, myMemoryEndpoint = oldDict, oldGTX, oldMemory })
	a := &App{}
	a.updateConfig(func(cfg *Config) { cfg.MailTranslateEnabled, cfg.TelegramTranslateEnabled = true, true })
	if got := a.translateTelegramPayload(t.Context(), payload); !reflect.DeepEqual(got, payload) {
		t.Error("one successful upstream item replaced part of the original card")
	}
	if successes.Load() != 1 {
		t.Fatalf("successful upstream items=%d, want 1", successes.Load())
	}
}
