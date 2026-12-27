package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
	got, err := app.aiTranslateTexts(ctx, texts, "zh-CN")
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
	got, err := app.aiTranslateTexts(t.Context(), []string{"good", "bad"}, "zh-CN")
	if err == nil || got != nil {
		t.Fatalf("expected an error without partial results, got %q, %v", got, err)
	}
}
