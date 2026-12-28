package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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
