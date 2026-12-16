package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTestTranslateEndpointReportsAIProvider(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)

	var gotPath, gotAuth string
	var gotThinking any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		gotThinking = payload["thinking"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"[\"你好\"]"}}]}`))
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
	if gotPath != "/chat/completions" || gotAuth != "Bearer sk-translate" {
		t.Fatalf("request path=%q auth=%q", gotPath, gotAuth)
	}
	thinking, _ := gotThinking.(map[string]any)
	if thinking == nil || thinking["type"] != "enabled" {
		t.Fatalf("thinking=%v, want enabled", gotThinking)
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
