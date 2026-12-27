package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTestTranslateEndpointReportsAIProvider(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer sk-translate" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var payload translateAIChatRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		if payload.Thinking == nil || payload.Thinking.Type != "enabled" || !payload.Stream || payload.Model != "translate-model" {
			t.Errorf("unexpected chat request: %+v", payload)
		}
		if len(payload.Messages) != 2 || payload.Messages[0].Role != "system" ||
			!strings.Contains(payload.Messages[0].Content, "简体中文") || !strings.Contains(payload.Messages[0].Content, "只输出译文") ||
			payload.Messages[1] != (translateAIMessage{Role: "user", Content: "Hello"}) {
			t.Errorf("unexpected messages: %+v", payload.Messages)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"你好"}}]}`))
	}))
	defer srv.Close()

	a.updateConfig(func(cfg *Config) {
		cfg.TranslateProvider = translateProviderAI
		cfg.TranslateAIBaseURL = srv.URL
		cfg.TranslateAIKey = "sk-translate"
		cfg.TranslateAIModel = "translate-model"
		cfg.TranslateAIThinking = translateAIThinkingOn
	})

	var result translateProbeResponse
	if code := admin.do("POST", "/api/admin/settings/test-translate", map[string]any{"text": "Hello"}, &result); code != http.StatusOK {
		t.Fatalf("test-translate code=%d", code)
	}
	if !result.OK || result.Provider != translateProviderAI || result.TranslatedText != "你好" {
		t.Fatalf("result=%+v", result)
	}
}

func TestTestTranslateEndpointReportsBuiltinProvider(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)

	dict := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		_ = json.NewEncoder(w).Encode([]any{[]any{"你好", "en"}})
	}))
	defer dict.Close()
	overrideEndpoints(t, dict.URL, "http://127.0.0.1:1/unused", "http://127.0.0.1:1/unused")
	a.updateConfig(func(cfg *Config) { cfg.TranslateProvider = translateProviderBuiltin })

	var result translateProbeResponse
	if code := admin.do("POST", "/api/admin/settings/test-translate", map[string]any{"text": "Hello"}, &result); code != http.StatusOK {
		t.Fatalf("test-translate code=%d", code)
	}
	if !result.OK || result.Provider != translateProviderBuiltin || !strings.Contains(result.TranslatedText, "你好") {
		t.Fatalf("result=%+v", result)
	}
}

func TestTestTranslateEndpointRejectsOverridesForDelegatedAdmin(t *testing.T) {
	a, _, _ := newAdminPaginationTest(t)
	a.updateConfig(func(cfg *Config) { cfg.TranslateProvider = translateProviderBuiltin })
	dict := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("builtin endpoint should not be called for forbidden override")
		http.Error(w, "no", http.StatusTeapot)
	}))
	defer dict.Close()
	overrideEndpoints(t, dict.URL, "http://127.0.0.1:1/unused", "http://127.0.0.1:1/unused")

	// 普通用户没有 admin.settings.update 权限，必须直接被路由层拒绝。
	app := a
	server := httptest.NewServer(app.Router())
	defer server.Close()
	client := &testClient{t: t, server: server}
	if code := client.do("POST", "/api/admin/settings/test-translate", map[string]any{"provider": "ai"}, nil); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("anonymous override code=%d, want 401/403", code)
	}
}
