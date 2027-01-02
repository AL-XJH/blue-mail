package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTranslateFallbackKeepsProviderAndAllParagraphsConsistent(t *testing.T) {
	for _, cached := range []int{0, 1, 2} {
		t.Run(string(rune('0'+cached))+" builtin cached", func(t *testing.T) {
			resetTranslateCache(t)
			t.Cleanup(func() { resetTranslateCache(t) })
			var failed atomic.Bool
			var aiCalls atomic.Int32
			requests := make(chan []string, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/chat/completions" {
					aiCalls.Add(1)
					if failed.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "AI cached paragraph"}}}})
					return
				}
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				values := r.PostForm["q"]
				requests <- slices.Clone(values)
				out := make([][]string, len(values))
				for i, text := range values {
					out[i] = []string{"builtin " + text, "en"}
				}
				json.NewEncoder(w).Encode(out)
			}))
			t.Cleanup(server.Close)
			overrideEndpoints(t, server.URL, server.URL, server.URL)
			a := &App{}
			a.setConfig(Config{TranslateProvider: translateProviderAI, TranslateAIBaseURL: server.URL, TranslateAIKey: "test", TranslateAIModel: "test"})
			first, _, provider, err := a.translateTexts(t.Context(), []string{"Hello"}, "zh-CN")
			if err != nil || provider != translateProviderAI || !slices.Equal(first, []string{"AI cached paragraph"}) {
				t.Fatalf("initial translation=%q provider=%s err=%v", first, provider, err)
			}
			for _, text := range []string{"New", "Hello"}[:cached] {
				translateCache.put(translateProviderBuiltin, "zh-CN", text, translationResult{text: "builtin " + text, source: "en"})
			}
			failed.Store(true)
			texts := []string{" Hello ", "New", "Hello", "  "}
			got, source, provider, err := a.translateTextsWithCompletion(t.Context(), texts, "zh-CN", true)
			want := []string{"builtin Hello", "builtin New", "builtin Hello", "  "}
			if err != nil || source != "en" || provider != translateProviderBuiltin || !slices.Equal(got, want) {
				t.Errorf("fallback=%q source=%q provider=%s err=%v, want %q/en/builtin/nil", got, source, provider, err, want)
			}
			if cached == 2 {
				if len(requests) != 0 {
					t.Error("fully cached builtin fallback made a request")
				}
			} else {
				select {
				case values := <-requests:
					expected := []string{"Hello", "New"}
					if cached == 1 {
						expected = expected[:1]
					}
					if !slices.Equal(values, expected) {
						t.Errorf("builtin request=%q, want %q", values, expected)
					}
				default:
					t.Error("missing builtin request")
				}
			}
			scope := a.config().translateAIScope()
			if value, ok := translateCacheGet(scope, "zh-CN", "Hello"); !ok || value != "AI cached paragraph" {
				t.Error("fallback changed the AI cache")
			}
			w := httptest.NewRecorder()
			a.translateMailContent(w, httptest.NewRequest(http.MethodPost, "/", nil), "", "<p>Hello</p><p>New</p><p>Hello</p>", "", "zh-CN")
			var response translateMailMessageResponse
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK || response.Provider != translateProviderBuiltin ||
				strings.Contains(response.TranslatedHTML, "AI cached") || strings.Count(response.TranslatedHTML, "builtin Hello") != 2 || !strings.Contains(response.TranslatedHTML, "builtin New") {
				t.Errorf("HTTP=%d result=%+v err=%v", w.Code, response, err)
			}
			if aiCalls.Load() != 2 || len(requests) != 0 {
				t.Errorf("AI calls=%d remaining builtin calls=%d, want 2/0", aiCalls.Load(), len(requests))
			}
		})
	}
}

func TestTranslateFallbackIncompleteBuiltinKeepsOriginalText(t *testing.T) {
	for _, cachedBuiltin := range []bool{false, true} {
		for _, requireComplete := range []bool{false, true} {
			t.Run(fmt.Sprintf("cached=%t/complete=%t", cachedBuiltin, requireComplete), func(t *testing.T) {
				resetTranslateCache(t)
				t.Cleanup(func() { resetTranslateCache(t) })
				var aiCalls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/chat/completions" {
						aiCalls.Add(1)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				t.Cleanup(server.Close)
				overrideEndpoints(t, server.URL, server.URL, server.URL)
				a := &App{}
				a.setConfig(Config{TranslateProvider: translateProviderAI, TranslateAIBaseURL: server.URL, TranslateAIKey: "test", TranslateAIModel: "test"})
				scope := a.config().translateAIScope()
				translateCache.put(scope, "zh-CN", "Hello", translationResult{text: "AI paragraph", source: "fr"})
				if cachedBuiltin {
					translateCache.put(translateProviderBuiltin, "zh-CN", "New", translationResult{text: "builtin New", source: "en"})
				}
				texts := []string{" Hello ", "New", "Hello", "  "}
				want := slices.Clone(texts)
				wantSource := ""
				if cachedBuiltin {
					want[1], wantSource = "builtin New", "en"
				}
				got, source, provider, err := a.translateTextsWithCompletion(t.Context(), texts, "zh-CN", requireComplete)
				wantError := requireComplete || !cachedBuiltin
				if (err != nil) != wantError || source != wantSource || provider != translateProviderBuiltin || !slices.Equal(got, want) || aiCalls.Load() != 1 {
					t.Fatalf("fallback=%q source=%q provider=%s err=%v calls=%d; want %q/%q/builtin error=%t/1", got, source, provider, err, aiCalls.Load(), want, wantSource, wantError)
				}
				if value, ok := translateCacheGet(scope, "zh-CN", "Hello"); !ok || value != "AI paragraph" {
					t.Fatal("fallback changed the AI cache")
				}
			})
		}
	}
}
