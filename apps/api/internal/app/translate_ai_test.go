package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type translationTransport func(*http.Request) (*http.Response, error)

func (f translationTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	return f(r)
}

func TestTranslateHTMLAIBudgetPreservesCompletedNodes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resetTranslateCache(t)
		defer resetTranslateCache(t)
		app := &App{}
		app.setConfig(Config{TranslateProvider: translateProviderAI, TranslateAIBaseURL: "https://ai.test", TranslateAIKey: "test", TranslateAIModel: "test"})
		var aiHits atomic.Int32
		var fallback []string
		transport := translationTransport(func(r *http.Request) (*http.Response, error) {
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
			var body string
			if r.URL.Path == "/chat/completions" {
				var req translateAIChatRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					return nil, err
				}
				aiHits.Add(1)
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-time.After(16 * time.Second):
				}
				body = fmt.Sprintf(`{"choices":[{"message":{"content":"译%s"}}]}`, req.Messages[1].Content)
			} else {
				if err := r.ParseForm(); err != nil {
					return nil, err
				}
				fallback = append(fallback, r.PostForm["q"]...)
				values := make([][]string, len(r.PostForm["q"]))
				for i := range values {
					values[i] = []string{"内置译文", "en"}
				}
				encoded, err := json.Marshal(values)
				if err != nil {
					return nil, err
				}
				body = string(encoded)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		oldAI, oldBuiltin := translateAIHTTPClient, translateHTTPClient
		defer func() { translateAIHTTPClient, translateHTTPClient = oldAI, oldBuiltin }()
		translateAIHTTPClient = &http.Client{Transport: transport, Timeout: translateAITimeout}
		translateHTTPClient = &http.Client{Transport: transport}

		var html strings.Builder
		for i := 1; i <= 25; i++ {
			fmt.Fprintf(&html, "<p>Part%02d</p>", i)
		}
		html.WriteString("<p>Part01</p><p>Part25</p>")
		start := time.Now()
		translate := func() translateMailMessageResponse {
			t.Helper()
			w := httptest.NewRecorder()
			app.translateMailContent(w, httptest.NewRequest(http.MethodPost, "/", nil), "", html.String(), "", "zh-CN")
			var result translateMailMessageResponse
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
				t.Fatalf("status=%d, elapsed=%v, AI calls=%d, fallback=%v", w.Code, time.Since(start), aiHits.Load(), fallback)
			}
			return result
		}
		first := translate()
		wantFallback := make([]string, 25)
		for i := range wantFallback {
			wantFallback[i] = fmt.Sprintf("Part%02d", i+1)
		}
		if time.Since(start) >= translateTotalBudget || aiHits.Load() != 25 || !slices.Equal(fallback, wantFallback) {
			t.Fatalf("elapsed=%v, AI calls=%d, fallback=%v", time.Since(start), aiHits.Load(), fallback)
		}
		if strings.Contains(first.TranslatedHTML, "译Part") || strings.Count(first.TranslatedHTML, "内置译文") != 27 || first.Provider != translateProviderBuiltin {
			t.Fatalf("unexpected translation: %+v", first)
		}
		scope := app.config().translateAIScope()
		for _, text := range wantFallback[:24] {
			if got, ok := translateCacheGet(scope, "zh-CN", text); !ok || got != "译"+text {
				t.Fatalf("completed AI result %q was lost: %q, cached=%t", text, got, ok)
			}
		}
		if _, ok := translateCacheGet(scope, "zh-CN", "Part25"); ok || translateAIInCooldown(scope, app.now()) {
			t.Fatal("batch deadline cached an unfinished AI result or triggered cooldown")
		}
		if got, ok := translateCacheGet(translateProviderBuiltin, "zh-CN", "Part25"); !ok || got != "内置译文" {
			t.Fatal("missing builtin cache entry")
		}
		second := translate()
		if aiHits.Load() != 26 || len(fallback) != 25 || strings.Count(second.TranslatedHTML, "译Part") != 27 || second.Provider != translateProviderAI {
			t.Fatalf("retry: AI calls=%d, fallback=%v, result=%+v", aiHits.Load(), fallback, second)
		}
	})
}

func TestAITranslateTextsDeduplicatesAndPreservesOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var hits, active atomic.Int32
	ready := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		var req translateAIChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 {
			t.Errorf("invalid request: %+v, %v", req, err)
			return
		}
		if n := active.Add(1); n > 8 {
			t.Errorf("too many concurrent requests: %d", n)
		}
		defer active.Add(-1)
		// 等到 8 个请求同时在途才响应，避免依赖固定延时。
		if hits.Add(1) == 8 {
			close(ready)
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, "译"+req.Messages[1].Content)
	}))
	defer srv.Close()
	app := &App{}
	app.setConfig(Config{TranslateAIBaseURL: srv.URL + "/v1/chat/completions"})
	texts := []string{"A", " B ", "C", "A\n", "D", "E", "F", "G", "B", "H", "I"}
	want := []string{"译A", "译B", "译C", "译A", "译D", "译E", "译F", "译G", "译B", "译H", "译I"}
	got, err := app.config().aiTranslateTexts(ctx, texts, "zh-CN")
	if err != nil || !slices.Equal(got, want) || hits.Load() != 9 {
		t.Fatalf("got %q, hits=%d, err=%v", got, hits.Load(), err)
	}
}

func TestAITranslateCachesCompleteSSE(t *testing.T) {
	const first = `data: {"choices":[{"delta":{"content":"订单"}}]}`
	const rest = `data: {"choices":[{"delta":{"content":"已发送"}}]}

data: [DONE]

`
	for _, tc := range []struct{ name, prefix, ending string }{
		{"BOM", "\ufeff" + first, "\n"},
		{"multiline", `data: {"choices":[
: keep-alive
data: {"delta":{"content":"订单"}}]}`, "\n"},
		{"CR", first, "\r"},
		{"CRLF", first, "\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTranslateCache(t)
			defer resetTranslateCache(t)
			var aiHits, fallbackHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/chat/completions" {
					fallbackHits.Add(1)
					_ = json.NewEncoder(w).Encode([]any{[]any{"备用译文", "en"}})
					return
				}
				aiHits.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, strings.ReplaceAll(tc.prefix+"\n\n"+rest, "\n", tc.ending))
			}))
			defer srv.Close()
			overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
			app := &App{}
			app.setConfig(Config{TranslateProvider: translateProviderAI, TranslateAIBaseURL: srv.URL, TranslateAIKey: "test", TranslateAIModel: "test"})
			for i := 1; i <= 2; i++ {
				got, _, provider, err := app.translateTexts(t.Context(), []string{"Order sent"}, "zh-CN")
				if err != nil || provider != translateProviderAI || !slices.Equal(got, []string{"订单已发送"}) {
					t.Errorf("request %d: got %q, provider=%s, err=%v", i, got, provider, err)
				}
			}
			if aiHits.Load() != 1 || fallbackHits.Load() != 0 || translateAIInCooldown(app.config().translateAIScope(), app.now()) {
				t.Errorf("AI hits=%d, fallback hits=%d, want one AI request and no fallback or cooldown", aiHits.Load(), fallbackHits.Load())
			}
		})
	}
}

func TestAITranslateTextsFailsAsAWhole(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req translateAIChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 {
			t.Errorf("invalid request: %+v, %v", req, err)
			return
		}
		if req.Messages[1].Content == "bad" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"译文"}}]}`))
	}))
	defer srv.Close()
	app := &App{}
	app.setConfig(Config{TranslateAIBaseURL: srv.URL})
	got, err := app.config().aiTranslateTexts(t.Context(), []string{"good", "bad"}, "zh-CN")
	if err == nil || got != nil {
		t.Fatalf("expected an error without partial results, got %q, %v", got, err)
	}
}

func TestAITranslationErrorOmitsUpstreamBody(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusOK} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":{"message":"echoed test mail body"}}`))
		}))
		got, err := aiTranslateSegment(t.Context(), &Config{TranslateAIBaseURL: srv.URL}, "test mail body", "en")
		srv.Close()
		if got != "" || err == nil || strings.Contains(err.Error(), "test mail body") {
			t.Errorf("status %d: upstream response leaked or succeeded", code)
		}
	}
}

func TestAITranslationStopsAtConfiguredEndpoint(t *testing.T) {
	var redirected atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		http.Error(w, "unexpected redirect", http.StatusBadRequest)
	}))
	defer peer.Close()
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, peer.URL, http.StatusTemporaryRedirect)
	}))
	defer endpoint.Close()
	got, err := aiTranslateSegment(t.Context(), &Config{TranslateAIBaseURL: endpoint.URL, TranslateAIKey: "test-key"}, "test message", "en")
	if got != "" || err == nil || err.Error() != "ai translate: http 307" || redirected.Load() != 0 {
		t.Fatalf("translation returned content=%t, error=%v, redirected requests=%d", got != "", err, redirected.Load())
	}
}

func TestAITranslationTransportErrorsOmitConfiguredURL(t *testing.T) {
	for _, base := range []string{"invalid://test-config-value.example.test", "://test-config-value"} {
		got, err := aiTranslateSegment(t.Context(), &Config{TranslateAIBaseURL: base}, "test message", "en")
		if got != "" || err == nil || strings.Contains(err.Error(), "test-config-value") {
			t.Fatal("request succeeded or its error disclosed the configured URL")
		}
	}
}

func TestAITranslationInFlightConfigChange(t *testing.T) {
	for _, failOld := range []bool{false, true} {
		t.Run(fmt.Sprintf("oldFailure=%t", failOld), func(t *testing.T) {
			resetTranslateCache(t)
			defer resetTranslateCache(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			started, release := make(chan struct{}), make(chan struct{})
			var currentHits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/chat/completions" {
					http.Error(w, "offline", http.StatusServiceUnavailable)
					return
				}
				var req translateAIChatRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				if req.Model == "old" {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
						return
					}
					if failOld {
						http.Error(w, "offline", http.StatusServiceUnavailable)
						return
					}
				} else {
					currentHits.Add(1)
				}
				fmt.Fprintf(w, "{\"choices\":[{\"message\":{\"content\":%q}}]}", req.Model)
			}))
			defer server.Close()
			defer cancel()
			overrideEndpoints(t, server.URL, server.URL, server.URL)
			a := &App{}
			a.setConfig(Config{TranslateProvider: translateProviderAI, TranslateAIBaseURL: server.URL, TranslateAIKey: "test", TranslateAIModel: "old"})
			call := func() (string, error) {
				out, _, provider, err := a.translateTexts(ctx, []string{"same paragraph"}, "en")
				if err != nil {
					return "", err
				}
				return provider + "/" + out[0], nil
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				if got, err := call(); (err != nil) != failOld || (!failOld && got != "ai/old") {
					t.Errorf("old request got %q err=%v", got, err)
				}
			}()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			a.updateConfig(func(c *Config) { c.TranslateAIModel = "current" })
			got, err := call()
			close(release)
			<-done
			if err != nil || got != "ai/current" {
				t.Fatalf("current request got %q err=%v", got, err)
			}
			if got, err := call(); err != nil || got != "ai/current" || currentHits.Load() != 1 {
				t.Fatalf("after late response got %q err=%v current hits=%d", got, err, currentHits.Load())
			}
		})
	}
}
