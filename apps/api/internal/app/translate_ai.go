package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 翻译引擎：内置免费接口（Google dict/gtx + MyMemory 兜底）或 AI（OpenAI 兼容）。
// 网页翻译按钮和 Telegram 推送共用同一套引擎选择，避免两边译文风格不一致。
const (
	translateProviderBuiltin = "builtin"
	translateProviderAI      = "ai"

	translateAIDefaultBaseURL = "https://api.openai.com/v1"
	translateAIConcurrency    = 8
	translateAITimeout        = 30 * time.Second

	translateAIMaxResponseBytes = 1 << 20

	translateAIThinkingDefault = "default"
	translateAIThinkingOn      = "on"
	translateAIThinkingOff     = "off"
)

const translateAIDefaultPrompt = "将邮件原文翻译成目标语言，只输出译文。保留链接、邮箱地址、验证码、订单号和占位符，已是目标语言的内容保持原样。"

var translateAIHTTPClient = &http.Client{Timeout: translateAITimeout}

// 冷却窗口：AI 端点失败（密钥错、限流、网络不通）后的一段时间里直接走内置
// 免费接口。没有这个冷却，每个请求都要先白等 translateAITimeout 才退回。
const translateAICooldownWindow = 5 * time.Minute

var translateAICooldownUntil atomic.Int64 // unix nano

func translateAIStartCooldown(now time.Time) {
	translateAICooldownUntil.Store(now.Add(translateAICooldownWindow).UnixNano())
}

func translateAIInCooldown(now time.Time) bool {
	until := translateAICooldownUntil.Load()
	return until > 0 && now.UnixNano() < until
}

type translateAIChatRequest struct {
	Model       string               `json:"model"`
	Temperature float64              `json:"temperature"`
	Messages    []translateAIMessage `json:"messages"`
	Stream      bool                 `json:"stream,omitempty"`
	// Thinking 只在显式开/关时出现：不带这个字段就是「接口默认」。
	Thinking *translateAIThinking `json:"thinking,omitempty"`
}

type translateAIThinking struct {
	Type string `json:"type"`
}

type translateAIMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type translateAIChatResponse struct {
	Choices []struct {
		Message translateAIMessage `json:"message"`
		Delta   translateAIMessage `json:"delta"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// normalizeTranslateProvider 把前端/环境变量的写法收敛成两个已知值。
// 未知值一律退回内置引擎：配错模型名不该让整站翻译直接不可用。
func normalizeTranslateProvider(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case translateProviderAI, "openai", "llm", "ai-translate":
		return translateProviderAI
	default:
		return translateProviderBuiltin
	}
}

// normalizeTranslateAIThinking 收敛思考模式写法，未知值按「接口默认」处理：
// 网关不认某个写法时，宁可交给上游默认，也不要给每封邮件都塞一个坏参数。
func normalizeTranslateAIThinking(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case translateAIThinkingOn, "enabled", "enable", "true", "thinking":
		return translateAIThinkingOn
	case translateAIThinkingOff, "disabled", "disable", "false", "no-thinking":
		return translateAIThinkingOff
	default:
		return translateAIThinkingDefault
	}
}

func translateAIThinkingPayload(mode string) *translateAIThinking {
	switch normalizeTranslateAIThinking(mode) {
	case translateAIThinkingOn:
		return &translateAIThinking{Type: "enabled"}
	case translateAIThinkingOff:
		return &translateAIThinking{Type: "disabled"}
	default:
		return nil
	}
}

func translateTargetName(target string) string {
	switch strings.ToLower(strings.TrimSpace(target)) {
	case "zh-cn", "zh", "zh-hans":
		return "简体中文"
	case "zh-tw", "zh-hant":
		return "繁体中文"
	case "en", "en-us", "en-gb":
		return "English"
	case "ja":
		return "日本語"
	case "ko":
		return "한국어"
	default:
		return target
	}
}

// aiTranslateConfigured 判断 AI 引擎是否可用：缺密钥或模型名时静默退回内置引擎。
func (a *App) aiTranslateConfigured() bool {
	cfg := a.config()
	return strings.TrimSpace(cfg.TranslateAIKey) != "" && strings.TrimSpace(cfg.TranslateAIModel) != ""
}

func translateAIEndpoint(baseURL string) string {
	endpoint := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if endpoint == "" {
		endpoint = translateAIDefaultBaseURL
	}
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	return endpoint
}

func translateAISystemPrompt(prompt, target string) string {
	system := strings.TrimSpace(prompt)
	if system == "" {
		system = translateAIDefaultPrompt
	}
	return system + "\n目标语言：" + translateTargetName(target)
}

// 同一封邮件内相同的原文只发一次请求，按原下标写回所有重复节点。
func (a *App) aiTranslateTexts(ctx context.Context, texts []string, target string) ([]string, error) {
	positions := make(map[string][]int)
	jobs := make(chan string, len(texts))
	for i, text := range texts {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		if _, seen := positions[text]; !seen {
			jobs <- text
		}
		positions[text] = append(positions[text], i)
	}
	close(jobs)

	cfg := a.config()
	out := slices.Clone(texts)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	for range min(translateAIConcurrency, len(positions)) {
		wg.Go(func() {
			for text := range jobs {
				if ctx.Err() != nil {
					return
				}
				translated, err := aiTranslateSegment(ctx, cfg, text, target)
				if err != nil {
					cancel(err)
					return
				}
				for _, i := range positions[text] {
					out[i] = translated
				}
			}
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

func aiTranslateSegment(ctx context.Context, cfg *Config, text, target string) (string, error) {
	body, err := json.Marshal(translateAIChatRequest{
		Model:       cfg.TranslateAIModel,
		Temperature: 0,
		Messages: []translateAIMessage{
			{Role: "system", Content: translateAISystemPrompt(cfg.TranslateAIPrompt, target)},
			{Role: "user", Content: text},
		},
		Stream:   true,
		Thinking: translateAIThinkingPayload(cfg.TranslateAIThinking),
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, translateAIEndpoint(cfg.TranslateAIBaseURL), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.TranslateAIKey))
	resp, err := translateAIHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	limited := &io.LimitedReader{R: resp.Body, N: translateAIMaxResponseBytes + 1}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, err := io.ReadAll(limited)
		if err != nil {
			return "", err
		}
		var parsed translateAIChatResponse
		if json.Unmarshal(raw, &parsed) == nil && parsed.Error != nil && parsed.Error.Message != "" {
			raw = []byte(parsed.Error.Message)
		}
		return "", fmt.Errorf("ai translate: http %d: %s", resp.StatusCode, truncateForError(raw))
	}
	content, err := parseTranslateAIChatContent(limited)
	if limited.N == 0 {
		return "", fmt.Errorf("ai translate: response too large (> %d bytes)", translateAIMaxResponseBytes)
	}
	return content, err
}

// 按 data: 增量读取 SSE。部分兼容端点忽略 stream，直接返回一个 JSON 对象。
func parseTranslateAIChatContent(body io.Reader) (string, error) {
	reader := bufio.NewReader(body)
	var text strings.Builder
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return "", err
		}
		if len(line) == 0 {
			break
		}
		line = bytes.TrimSpace(line)
		payload, stream := bytes.CutPrefix(line, []byte("data:"))
		if stream {
			payload = bytes.TrimSpace(payload)
			if bytes.Equal(payload, []byte("[DONE]")) {
				break
			}
			if len(payload) == 0 {
				continue
			}
		} else if bytes.HasPrefix(line, []byte("{")) {
			rest, err := io.ReadAll(reader)
			if err != nil {
				return "", err
			}
			payload = append(line, rest...)
		} else {
			continue
		}

		var chunk translateAIChatResponse
		if err := json.Unmarshal(payload, &chunk); err != nil {
			return "", fmt.Errorf("ai translate: invalid response: %w", err)
		}
		if chunk.Error != nil {
			return "", fmt.Errorf("ai translate: %s", chunk.Error.Message)
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		if !stream {
			text.WriteString(chunk.Choices[0].Message.Content)
			break
		}
		text.WriteString(chunk.Choices[0].Delta.Content)
	}
	content := strings.TrimSpace(text.String())
	if content == "" {
		return "", errors.New("ai translate: empty response")
	}
	return content, nil
}

func truncateForError(raw []byte) string {
	value := strings.Join(strings.Fields(string(raw)), " ")
	if runes := []rune(value); len(runes) > 200 {
		return string(runes[:200]) + "…"
	}
	return value
}
