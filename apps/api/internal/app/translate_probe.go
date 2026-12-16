package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const (
	translateProbeDefaultText = "Hello, this is a translation test from BlueMail."
	translateProbeMaxRunes    = 500
)

type translateProbeRequest struct {
	// 可选自定义文本；留空用固定测试句。
	Text *string `json:"text,omitempty"`
	// 以下覆盖项只在设置页有未保存改动时传：留 nil 用已保存配置；
	// 空串是有效覆盖（例如清空自定义提示词回到内置提示词）。
	Provider *string `json:"provider,omitempty"`
	BaseURL  *string `json:"translateAiBaseUrl,omitempty"`
	APIKey   *string `json:"translateAiKey,omitempty"`
	Model    *string `json:"translateAiModel,omitempty"`
	Prompt   *string `json:"translateAiPrompt,omitempty"`
	Thinking *string `json:"translateAiThinking,omitempty"`
}

func (r translateProbeRequest) hasOverrides() bool {
	return r.Provider != nil || r.BaseURL != nil || r.APIKey != nil ||
		r.Model != nil || r.Prompt != nil || r.Thinking != nil
}

type translateProbeResponse struct {
	OK             bool   `json:"ok"`
	Provider       string `json:"provider"`
	TranslatedText string `json:"translatedText"`
}

func (a *App) handleTestTranslate(w http.ResponseWriter, r *http.Request) {
	var req translateProbeRequest
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	cfg := *a.config()
	if req.hasOverrides() {
		// 覆盖接口地址/密钥等于让服务端带着已存凭据打任意端点，只允许超管测试。
		if actor := currentUser(r); actor == nil || actor.Role != "admin" {
			respondError(w, http.StatusForbidden, "只有超级管理员可以测试未保存的翻译配置")
			return
		}
		if req.Provider != nil {
			cfg.TranslateProvider = normalizeTranslateProvider(*req.Provider)
		}
		if req.BaseURL != nil {
			cfg.TranslateAIBaseURL = strings.TrimSpace(*req.BaseURL)
		}
		if req.APIKey != nil && strings.TrimSpace(*req.APIKey) != "" {
			cfg.TranslateAIKey = strings.TrimSpace(*req.APIKey)
		}
		if req.Model != nil {
			cfg.TranslateAIModel = strings.TrimSpace(*req.Model)
		}
		if req.Prompt != nil {
			cfg.TranslateAIPrompt = *req.Prompt
		}
		if req.Thinking != nil {
			cfg.TranslateAIThinking = normalizeTranslateAIThinking(*req.Thinking)
		}
	}
	text := translateProbeDefaultText
	if req.Text != nil {
		if trimmed := strings.TrimSpace(*req.Text); trimmed != "" {
			text = trimmed
		}
	}
	text, _ = truncateRunes(text, translateProbeMaxRunes)

	ctx, cancel := context.WithTimeout(r.Context(), translateAITimeout)
	defer cancel()

	provider := normalizeTranslateProvider(cfg.TranslateProvider)
	if provider == translateProviderAI {
		if strings.TrimSpace(cfg.TranslateAIKey) == "" || strings.TrimSpace(cfg.TranslateAIModel) == "" {
			badRequest(w, errors.New("AI 翻译需要 API Key 和模型名"))
			return
		}
		translated, err := a.aiTranslateChunk(
			ctx,
			translateAIEndpoint(cfg.TranslateAIBaseURL),
			cfg.TranslateAIKey,
			cfg.TranslateAIModel,
			translateAISystemPrompt(cfg.TranslateAIPrompt, "zh-CN"),
			cfg.TranslateAIThinking,
			[]string{text},
		)
		if err != nil {
			respondError(w, http.StatusBadGateway, "AI 翻译失败："+err.Error())
			return
		}
		if len(translated) == 0 || strings.TrimSpace(translated[0]) == "" {
			respondError(w, http.StatusBadGateway, "AI 翻译返回空结果")
			return
		}
		respondJSON(w, http.StatusOK, translateProbeResponse{OK: true, Provider: translateProviderAI, TranslatedText: translated[0]})
		return
	}

	translated, err := probeBuiltinTranslate(ctx, text, "zh-CN")
	if err != nil {
		respondError(w, http.StatusBadGateway, "内置翻译失败："+err.Error())
		return
	}
	respondJSON(w, http.StatusOK, translateProbeResponse{OK: true, Provider: translateProviderBuiltin, TranslatedText: translated})
}

// probeBuiltinTranslate 按网页翻译的同一顺序试内置接口，只翻一段短文本。
func probeBuiltinTranslate(ctx context.Context, text, target string) (string, error) {
	var failures []string
	if values, _, err := googleDictTranslate(ctx, []string{text}, target); err == nil && len(values) > 0 && strings.TrimSpace(values[0]) != "" {
		return values[0], nil
	} else if err != nil {
		failures = append(failures, "dict: "+err.Error())
	}
	if value, _, err := googleGTXTranslate(ctx, text, target); err == nil && strings.TrimSpace(value) != "" {
		return value, nil
	} else if err != nil {
		failures = append(failures, "gtx: "+err.Error())
	}
	if value, err := myMemoryTranslate(ctx, text, target); err == nil && strings.TrimSpace(value) != "" {
		return value, nil
	} else if err != nil {
		failures = append(failures, "mymemory: "+err.Error())
	}
	if len(failures) == 0 {
		return "", fmt.Errorf("all builtin engines returned empty translations")
	}
	return "", errors.New(strings.Join(failures, "; "))
}
