package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// Text-only cache fixtures used by the translation tests.
func translateCacheGet(provider, target, text string) (string, bool) {
	value, ok := translateCache.get(provider, target, text)
	return value.text, ok
}

func translateCachePut(provider, target, text, translated string) {
	translateCache.put(provider, target, text, translationResult{text: translated})
}

func TestTranslateMailSourceLanguageReplay(t *testing.T) {
	for _, tc := range []struct {
		name, engine, source string
		warmBuiltin          bool
		wantHits             [4]int32 // AI, dict, GTX, MyMemory.
	}{
		{"dict", "dict", "en", false, [4]int32{0, 1, 0, 0}},
		{"gtx", "gtx", "en", false, [4]int32{0, 1, 1, 0}},
		{"mymemory", "mymemory", "", false, [4]int32{0, 1, 1, 1}},
		{"ai", "ai", "", false, [4]int32{1, 0, 0, 0}},
		{"ai-fallback", "ai-fallback", "en", false, [4]int32{1, 1, 0, 0}},
		{"ai-fallback-cached", "ai-fallback", "en", true, [4]int32{1, 1, 0, 0}},
	} {
		for _, htmlBody := range []bool{false, true} {
			name := tc.name + "/plain"
			if htmlBody {
				name = tc.name + "/html"
			}
			t.Run(name, func(t *testing.T) {
				resetTranslateCache(t)
				t.Cleanup(func() { resetTranslateCache(t) })
				var hits [4]atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/ai/chat/completions":
						hits[0].Add(1)
						if tc.engine != "ai" {
							http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
							return
						}
						_ = json.NewEncoder(w).Encode(map[string]any{
							"choices": []any{map[string]any{"message": map[string]string{"content": "发票已就绪"}}},
						})
					case "/dict":
						hits[1].Add(1)
						if tc.engine == "gtx" || tc.engine == "mymemory" {
							http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
							return
						}
						_ = json.NewEncoder(w).Encode([][]string{{"发票已就绪", "en"}})
					case "/gtx":
						hits[2].Add(1)
						if tc.engine != "gtx" {
							http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
							return
						}
						_ = json.NewEncoder(w).Encode([]any{[]any{[]any{"发票已就绪", "Invoice ready"}}, nil, "en"})
					case "/memory":
						hits[3].Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"responseStatus": 200, "responseData": map[string]string{"translatedText": "发票已就绪"},
						})
					default:
						t.Errorf("unexpected upstream path %q", r.URL.Path)
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()
				overrideEndpoints(t, srv.URL+"/dict", srv.URL+"/gtx", srv.URL+"/memory")
				a, _, _ := seedSharedLabels(t)
				a.updateConfig(func(c *Config) { c.MailTranslateEnabled = true; c.TranslateProvider = translateProviderBuiltin })
				if tc.warmBuiltin {
					if _, source, _, err := a.translateTexts(t.Context(), []string{"Invoice ready"}, "zh-CN"); err != nil || source != "en" {
						t.Fatalf("warm builtin cache: source=%q err=%v", source, err)
					}
				}
				if strings.HasPrefix(tc.engine, "ai") {
					a.updateConfig(func(c *Config) {
						c.TranslateProvider = translateProviderAI
						c.TranslateAIBaseURL = srv.URL + "/ai"
						c.TranslateAIKey = "test"
						c.TranslateAIModel = t.Name()
					})
				}
				body := ""
				if htmlBody {
					body = "<p>Invoice ready</p>"
				}
				if _, err := a.db.Exec("UPDATE messages SET body_text=?,body_html=? WHERE id='bench-msg-0'", "Invoice ready", body); err != nil {
					t.Fatal(err)
				}
				owner := benchUser(t, a)
				wantProvider := translateProviderBuiltin
				if tc.engine == "ai" {
					wantProvider = translateProviderAI
				}
				var first translateMailMessageResponse
				for request := range 2 {
					w := translateRequest(a, owner, "", "bench-msg-0")
					var got translateMailMessageResponse
					if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
						t.Fatalf("request %d: status=%d err=%v", request, w.Code, err)
					}
					if got.SourceLanguage != tc.source || got.Provider != wantProvider || got.TargetLanguage != "zh-CN" || got.TranslatedText != "发票已就绪" || got.Truncated {
						t.Errorf("request %d: result=%+v, want source=%q provider=%q", request, got, tc.source, wantProvider)
					}
					if (got.TranslatedHTML != "") != htmlBody {
						t.Errorf("request %d: unexpected HTML result %q", request, got.TranslatedHTML)
					}
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil {
						t.Fatal(err)
					}
					if _, present := fields["sourceLanguage"]; present != (tc.source != "") {
						t.Errorf("request %d: sourceLanguage presence=%t", request, present)
					}
					if request == 0 {
						first = got
					} else if got != first {
						t.Errorf("cached result=%+v, first=%+v", got, first)
					}
				}
				for i, want := range tc.wantHits {
					if got := hits[i].Load(); got != want {
						t.Errorf("upstream %d: requests=%d, want %d", i, got, want)
					}
				}
			})
		}
	}
}

func TestTranslateTextsSourceLanguageCacheOrder(t *testing.T) {
	resetTranslateCache(t)
	t.Cleanup(func() { resetTranslateCache(t) })
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			return
		}
		var out [][]string
		for _, text := range r.PostForm["q"] {
			source := "en"
			if text == "Bonjour" {
				source = "fr"
			}
			out = append(out, []string{"译" + text, source})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
	a := &App{}
	for _, tc := range []struct {
		name, source string
		texts, want  []string
		wantHits     int32
	}{
		{"warm-fr", "fr", []string{"Bonjour"}, []string{"译Bonjour"}, 1},
		{"mixed", "en", []string{"Hello", "Bonjour", " Hello "}, []string{"译Hello", "译Bonjour", "译Hello"}, 2},
		{"replay", "en", []string{"Hello", "Bonjour", " Hello "}, []string{"译Hello", "译Bonjour", "译Hello"}, 2},
		{"reordered", "fr", []string{"Bonjour", "Hello"}, []string{"译Bonjour", "译Hello"}, 2},
		{"whitespace", "", []string{"  "}, []string{"  "}, 2},
		{"empty", "", nil, nil, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, source, provider, err := a.translateTexts(t.Context(), tc.texts, "zh-CN")
			if err != nil || source != tc.source || provider != translateProviderBuiltin || !slices.Equal(got, tc.want) || hits.Load() != tc.wantHits {
				t.Fatalf("result=%q source=%q provider=%q hits=%d err=%v", got, source, provider, hits.Load(), err)
			}
		})
	}
	t.Run("cold-mixed-batch", func(t *testing.T) {
		resetTranslateCache(t)
		before := hits.Load()
		for _, tc := range []struct {
			texts  []string
			source string
		}{
			{[]string{"Hello", "Bonjour"}, "en"},
			{[]string{"Bonjour"}, "fr"},
			{[]string{"Bonjour", "Hello"}, "fr"},
		} {
			if _, source, _, err := a.translateTexts(t.Context(), tc.texts, "zh-CN"); err != nil || source != tc.source {
				t.Errorf("texts=%q source=%q, want %q; err=%v", tc.texts, source, tc.source, err)
			}
		}
		if got := hits.Load() - before; got != 1 {
			t.Errorf("upstream requests=%d, want 1", got)
		}
	})
}

func TestTranslateSourceLanguageKeepsCachedResultDuringOutage(t *testing.T) {
	resetTranslateCache(t)
	t.Cleanup(func() { resetTranslateCache(t) })
	var offline atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode([][]string{{"你好", "en"}})
	}))
	defer srv.Close()
	overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
	a := &App{}
	if _, _, _, err := a.translateTexts(t.Context(), []string{"Hello"}, "zh-CN"); err != nil {
		t.Fatal(err)
	}
	offline.Store(true)
	got, source, provider, err := a.translateTexts(t.Context(), []string{" missing ", "Hello", " Hello "}, "zh-CN")
	if err != nil || source != "en" || provider != translateProviderBuiltin || !slices.Equal(got, []string{" missing ", "你好", "你好"}) {
		t.Fatalf("result=%q source=%q provider=%q err=%v", got, source, provider, err)
	}
}

func TestTranslateTextsSourceLanguageFallbacks(t *testing.T) {
	resetTranslateCache(t)
	t.Cleanup(func() { resetTranslateCache(t) })
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/dict":
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		case "/gtx":
			if err := r.ParseForm(); err != nil {
				t.Error(err)
				return
			}
			text := r.PostForm.Get("q")
			if text == "Unknown" {
				http.Error(w, "try another engine", http.StatusUnprocessableEntity)
				return
			}
			source := "en"
			if text == "Bonjour" {
				source = "fr"
			}
			_ = json.NewEncoder(w).Encode([]any{[]any{[]any{"译" + text, text}}, nil, source})
		case "/memory":
			if got := r.URL.Query().Get("q"); got != "Unknown" {
				t.Errorf("unexpected fallback text %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"responseStatus": 200, "responseData": map[string]string{"translatedText": "译Unknown"},
			})
		default:
			t.Errorf("unexpected upstream path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	overrideEndpoints(t, srv.URL+"/dict", srv.URL+"/gtx", srv.URL+"/memory")
	a := &App{}
	got, source, provider, err := a.translateTexts(t.Context(), []string{"Unknown", "Hello", "Bonjour"}, "zh-CN")
	if err != nil || source != "en" || provider != translateProviderBuiltin || !slices.Equal(got, []string{"译Unknown", "译Hello", "译Bonjour"}) {
		t.Fatalf("result=%q source=%q provider=%q err=%v", got, source, provider, err)
	}
	for _, tc := range []struct {
		text, source string
	}{
		{"Unknown", ""},
		{"Hello", "en"},
		{"Bonjour", "fr"},
	} {
		if _, source, _, err := a.translateTexts(t.Context(), []string{tc.text}, "zh-CN"); err != nil || source != tc.source {
			t.Errorf("text=%q cached source=%q, want %q; err=%v", tc.text, source, tc.source, err)
		}
	}
	if got := hits.Load(); got != 5 {
		t.Errorf("upstream requests=%d, want 5", got)
	}
}

func TestTranslationCacheSourceLanguageBudget(t *testing.T) {
	c := translationCache{items: make(map[string]translationResult)}
	const provider, target = translateProviderBuiltin, "zh-CN"
	value := translationResult{text: strings.Repeat("x", translateCacheBytes/2-64), source: "en"}
	c.put(provider, target, "first", value)
	c.put(provider, target, "second", value)
	// Replacing metadata must release the previous metadata's byte budget.
	for range 20 {
		value.source = strings.Repeat("s", 64)
		c.put(provider, target, "second", value)
	}
	if got, ok := c.get(provider, target, "first"); !ok || got.source != "en" {
		t.Fatal("metadata replacements evicted a live translation")
	}
	// The translated text still fits, but the larger source metadata does not.
	value.source = strings.Repeat("s", 256)
	c.put(provider, target, "second", value)
	if _, ok := c.get(provider, target, "first"); ok {
		t.Fatal("source metadata exceeded the shared cache byte budget")
	}
	if got, ok := c.get(provider, target, "second"); !ok || got != value {
		t.Fatal("updated translation lost its source metadata")
	}
}
