package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Mini App 的全局开关必须在读 initData 之前生效，否则关闭后还会先解析/查询
// 一遍绑定关系；公开设置也要把状态带给前端，避免页面白等一次 401。
func TestTelegramMiniAppSwitch(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.TelegramMiniAppEnabled = false })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}

	var body map[string]any
	if code := client.do("POST", "/api/telegram/miniapp/session", nil, &body); code != http.StatusForbidden {
		t.Fatalf("disabled mini app session=%d body=%v, want 403", code, body)
	}
	var public PublicSettings
	if code := client.do("GET", "/api/public/settings", nil, &public); code != http.StatusOK {
		t.Fatalf("public settings=%d", code)
	}
	if public.TelegramMiniAppEnabled {
		t.Fatal("public settings still reports mini app enabled")
	}
}

// 摘要的 AI 配置必须与翻译完全独立：翻译配置好了但摘要开关/密钥缺失时，
// 摘要按钮不能出现；摘要自己的 base URL、key、model 要分别落到请求上。
func TestTelegramSummarySettingsAreIndependent(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	a.updateConfig(func(cfg *Config) {
		cfg.TranslateAIKey = "sk-translate"
		cfg.TranslateAIModel = "translate-model"
		cfg.TelegramSummaryEnabled = false
	})
	if a.telegramSummaryConfigured() {
		t.Fatal("summary should stay disabled even when translation AI is configured")
	}

	var settings SystemSettings
	if code := admin.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("get settings=%d", code)
	}
	update := systemSettingsPayload(settings)
	update["telegramSummaryEnabled"] = true
	update["summaryAiModel"] = "summary-model"
	var body map[string]any
	if code := admin.do("POST", "/api/admin/settings", update, &body); code != http.StatusBadRequest {
		t.Fatalf("summary enabled without key: code=%d body=%v, want 400", code, body)
	}

	update = systemSettingsPayload(settings)
	update["telegramSummaryEnabled"] = true
	update["summaryAiBaseUrl"] = "https://summary.example.test/v1"
	update["summaryAiKey"] = "sk-summary"
	update["summaryAiModel"] = "summary-model"
	if code := admin.do("POST", "/api/admin/settings", update, &settings); code != http.StatusOK {
		t.Fatalf("save summary settings=%d", code)
	}
	if !settings.TelegramSummaryEnabled || !settings.SummaryAIKeySet || settings.SummaryAIKeyHint == "" {
		t.Fatalf("summary settings not persisted: %+v", settings)
	}
	if !a.telegramSummaryConfigured() {
		t.Fatal("summary should be configured after saving its own key and model")
	}
	if a.config().SummaryAIKey != "sk-summary" || a.config().SummaryAIModel != "summary-model" {
		t.Fatalf("running summary config=%q/%q", a.config().SummaryAIKey, a.config().SummaryAIModel)
	}

	// 只改站点标题的部分更新不能把摘要开关/配置写回默认值。
	if code := admin.do("POST", "/api/admin/settings", map[string]any{"siteTitle": "部分更新"}, &settings); code != http.StatusOK {
		t.Fatalf("partial update=%d", code)
	}
	if !settings.TelegramSummaryEnabled || !settings.SummaryAIKeySet || settings.SummaryAIModel != "summary-model" {
		t.Fatalf("partial update reset summary settings: %+v", settings)
	}

	// 摘要已启用时清掉密钥必须被拒，否则按钮还在但点下去只能报错。
	update = systemSettingsPayload(settings)
	update["clearSecrets"] = []string{"summaryAiKey"}
	if code := admin.do("POST", "/api/admin/settings", update, &body); code != http.StatusBadRequest {
		t.Fatalf("clear summary key while enabled: code=%d body=%v, want 400", code, body)
	}

	// 摘要请求要用自己的端点、key 和 model，不能偷偷复用翻译的那套。
	var gotAuth string
	var gotModel string
	var gotThinking any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		gotModel, _ = payload["model"].(string)
		gotThinking = payload["thinking"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"要点"}}]}`))
	}))
	defer srv.Close()

	a.updateConfig(func(cfg *Config) {
		cfg.TelegramSummaryEnabled = true
		cfg.SummaryAIBaseURL = srv.URL
		cfg.SummaryAIKey = "sk-summary"
		cfg.SummaryAIModel = "summary-model"
		cfg.SummaryAIThinking = "on"
	})
	got, err := a.telegramSummarize(context.Background(), "正文")
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if got != "要点" {
		t.Fatalf("summary=%q", got)
	}
	if gotAuth != "Bearer sk-summary" {
		t.Fatalf("summary auth=%q, want summary key", gotAuth)
	}
	if !strings.EqualFold(gotModel, "summary-model") {
		t.Fatalf("summary model=%q", gotModel)
	}
	thinking, _ := gotThinking.(map[string]any)
	if thinking == nil || thinking["type"] != "enabled" {
		t.Fatalf("summary thinking=%v, want enabled", gotThinking)
	}
}
