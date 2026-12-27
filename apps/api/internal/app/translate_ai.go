package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	translateAIBatchItems     = 8
	// 逐行纯文本协议每次可带更多分段（无 JSON 数组结构开销），减少请求数。
	translateAILineBatchItems = 20
	translateAIBatchRunes     = 3000
	translateAITimeout        = 30 * time.Second

	translateAIMaxResponseBytes = 1 << 20

	translateAIThinkingDefault = "default"
	translateAIThinkingOn      = "on"
	translateAIThinkingOff     = "off"
)

const translateAIDefaultPrompt = `你是邮件翻译引擎。用户会给你一个 JSON 字符串数组，请把每个元素翻译成目标语言。
要求：
1. 只输出一个 JSON 字符串数组，长度和顺序与输入完全一致，不要输出任何解释或代码块标记。
2. 链接、邮箱地址、验证码、订单号、占位符（如 {{name}}、%s）保持原样。
3. 已经是目标语言的元素原样返回，不要改写。`

var translateAIHTTPClient = &http.Client{Timeout: translateAITimeout}

// 冷却窗口：AI 端点失败（密钥错、限流、网络不通）后的一段时间里直接走内置
// 免费接口。没有这个冷却，每个请求都要先白等 translateAITimeout 才退回。
const translateAICooldownWindow = 5 * time.Minute

var translateAICooldownUntil atomic.Int64 // unix nano

// 某些专用翻译模型（如混元 hy-mt3）无视「只输出 JSON 数组」的指令，
// 首次解析失败后记住该 endpoint+model，后续批次直接用逐行纯文本协议。
var translateAILineMode sync.Map // endpoint+"\x00"+model -> struct{}

// 逐行协议也不可靠时（模型会插空行/拆句），记住该 endpoint+model 走逐段并发请求。
var translateAISingleMode sync.Map // endpoint+"\x00"+model -> struct{}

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
	// MT3 等翻译模型按行协议流式输出：开 stream 能更早拿到结果/逐段返回。
	Stream bool `json:"stream,omitempty"`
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
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type translateAIChatStreamChunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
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

func (a *App) aiTranslateTexts(ctx context.Context, texts []string, target string) ([]string, error) {
	cfg := a.config()
	endpoint := translateAIEndpoint(cfg.TranslateAIBaseURL)
	system := translateAISystemPrompt(cfg.TranslateAIPrompt, target)
	modeKey := endpoint + "\x00" + cfg.TranslateAIModel
	if _, ok := translateAISingleMode.Load(modeKey); ok {
		return a.aiTranslateSegmentsIndividually(ctx, endpoint, cfg.TranslateAIKey, cfg.TranslateAIModel, translateAISimpleSystemPrompt(target), cfg.TranslateAIThinking, texts)
	}
	_, preferLines := translateAILineMode.Load(modeKey)

	out := make([]string, len(texts))
	for start := 0; start < len(texts); {
		maxItems := translateAIBatchItems
		if preferLines {
			maxItems = translateAILineBatchItems
		}
		end := translateAIBatchEnd(texts, start, maxItems)
		chunk := texts[start:end]
		var translated []string
		var err error
		if preferLines {
			translated, err = a.aiTranslateChunkLines(ctx, endpoint, cfg.TranslateAIKey, cfg.TranslateAIModel, target, cfg.TranslateAIThinking, chunk)
			if err != nil && isTranslateAIParseError(err) {
				translated, err = a.aiTranslateChunk(ctx, endpoint, cfg.TranslateAIKey, cfg.TranslateAIModel, system, cfg.TranslateAIThinking, chunk)
			}
		} else {
			translated, err = a.aiTranslateChunk(ctx, endpoint, cfg.TranslateAIKey, cfg.TranslateAIModel, system, cfg.TranslateAIThinking, chunk)
			if err != nil && isTranslateAIParseError(err) {
				// 翻译专用模型常不遵守「输出 JSON 数组」，改发逐行纯文本协议（每行一段）。
				if lineRes, lineErr := a.aiTranslateChunkLines(ctx, endpoint, cfg.TranslateAIKey, cfg.TranslateAIModel, target, cfg.TranslateAIThinking, chunk); lineErr == nil {
					translated, err = lineRes, nil
					translateAILineMode.Store(modeKey, struct{}{})
					preferLines = true
				}
			}
		}
		if err != nil && isTranslateAIParseError(err) {
			// 最后兜底：剩余全部分段一次性并发逐段请求；成功后记住该端点走单段模式。
			single, singleErr := a.aiTranslateSegmentsIndividually(ctx, endpoint, cfg.TranslateAIKey, cfg.TranslateAIModel, translateAISimpleSystemPrompt(target), cfg.TranslateAIThinking, texts[start:])
			if singleErr == nil {
				copy(out[start:], single)
				translateAISingleMode.Store(modeKey, struct{}{})
				start = len(texts)
				continue
			}
		}
		if err != nil {
			// 保留本次调用已完成的批次，调用方回退内置引擎时只需补失败及后续批次。
			return out, err
		}
		copy(out[start:end], translated)
		start = end
	}
	return out, nil
}

func translateAISimpleSystemPrompt(target string) string {
	return "把下面的内容翻译成" + translateTargetName(target) + "，只输出译文，不要解释；链接、邮箱地址、验证码、订单号、占位符保持原样。"
}

func isTranslateAIParseError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "response is not a string array") ||
		strings.Contains(msg, "line response does not match") ||
		strings.Contains(msg, "expected ") && strings.Contains(msg, " segments, got ")
}

// translateAILineSystemPrompt 逐行纯文本协议：一行一个分段，避免模型自由发挥破坏结构。
func translateAILineSystemPrompt(target string) string {
	return "把下面每一行分别翻译成" + translateTargetName(target) +
		"。要求：保持行数、顺序和行对应关系完全一致；只输出译文，每行一条，不要编号、不要解释；空行保持为空行；链接、邮箱地址、验证码、订单号、占位符保持原样。"
}

// aiTranslateChunkLines 把一批分段按每行一段发给模型；段内换行按 HTML 语义压成空格。
func (a *App) aiTranslateChunkLines(ctx context.Context, endpoint, key, model, target, thinking string, chunk []string) ([]string, error) {
	lines := make([]string, len(chunk))
	for i, s := range chunk {
		s = strings.ReplaceAll(s, "\r\n", " ")
		s = strings.ReplaceAll(s, "\n", " ")
		s = strings.ReplaceAll(s, "\r", " ")
		lines[i] = s
	}
	content, err := a.aiTranslateCall(ctx, endpoint, key, model, translateAILineSystemPrompt(target), thinking, strings.Join(lines, "\n"))
	if err != nil {
		return nil, err
	}
	return parseTranslateAIArray(content, chunk)
}

// aiTranslateSegmentsIndividually 把一批分段逐个发给模型，有限并发，顺序保持不变。
func (a *App) aiTranslateSegmentsIndividually(ctx context.Context, endpoint, key, model, system, thinking string, chunk []string) ([]string, error) {
	out := make([]string, len(chunk))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	const workers = 8
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	for i := range chunk {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-runCtx.Done():
				return
			}
			defer func() { <-sem }()
			if runCtx.Err() != nil {
				return
			}
			res, err := a.aiTranslateChunk(runCtx, endpoint, key, model, system, thinking, []string{chunk[i]})
			if err != nil {
				errOnce.Do(func() {
					firstErr = err
					cancel()
				})
				return
			}
			out[i] = res[0]
		}(i)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// translateAIBatchEnd 按条数和字符数切批：一封 HTML 邮件能切出上千个文本节点，
// 一次全塞给模型既超上下文也慢；超过单批上限的单个节点仍然单独一批发。
func translateAIBatchEnd(texts []string, start, maxItems int) int {
	end := start
	runes := 0
	for end < len(texts) {
		size := len([]rune(texts[end]))
		if end > start && (end-start >= maxItems || runes+size > translateAIBatchRunes) {
			break
		}
		runes += size
		end++
	}
	return end
}

func (a *App) aiTranslateChunk(ctx context.Context, endpoint, key, model, system, thinking string, chunk []string) ([]string, error) {
	payloadBytes, err := json.Marshal(chunk)
	if err != nil {
		return nil, err
	}
	content, err := a.aiTranslateCall(ctx, endpoint, key, model, system, thinking, string(payloadBytes))
	if err != nil {
		return nil, err
	}
	return parseTranslateAIArray(content, chunk)
}

// aiTranslateCall 发一次 chat/completions 请求，返回 choices[0].message.content。
func (a *App) aiTranslateCall(ctx context.Context, endpoint, key, model, system, thinking, userContent string) (string, error) {
	body, err := json.Marshal(translateAIChatRequest{
		Model:       model,
		Temperature: 0,
		Messages: []translateAIMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: userContent},
		},
		Stream:   true,
		Thinking: translateAIThinkingPayload(thinking),
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(key))
	resp, err := translateAIHTTPClient.Do(req)
	if err != nil {
		// 调用方请求上下文结束（客户端断开、总预算耗尽）不代表上游故障。
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("ai translate: request context done: %w", ctxErr)
		}
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, translateAIMaxResponseBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > translateAIMaxResponseBytes {
		// 超限时连接反正要丢弃，不再无界排空剩余 body。
		return "", fmt.Errorf("ai translate: response too large (> %d bytes)", translateAIMaxResponseBytes)
	}
	// 读完剩余 body，保持 keep-alive 连接可复用；超过上限的部分不再解析。
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := strings.TrimSpace(string(raw))
		var parsedErr translateAIChatResponse
		if json.Unmarshal(raw, &parsedErr) == nil && parsedErr.Error != nil && strings.TrimSpace(parsedErr.Error.Message) != "" {
			message = parsedErr.Error.Message
		}
		return "", fmt.Errorf("ai translate: http %d: %s", resp.StatusCode, truncateForError([]byte(message)))
	}
	content, err := parseTranslateAIChatContent(raw)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(content), nil
}

// parseTranslateAIChatContent 解析流式 SSE（data: {...}）或普通 JSON 响应。
func parseTranslateAIChatContent(raw []byte) (string, error) {
	var parsed translateAIChatResponse
	if err := json.Unmarshal(raw, &parsed); err == nil {
		if parsed.Error != nil && strings.TrimSpace(parsed.Error.Message) != "" {
			return "", fmt.Errorf("ai translate: %s", parsed.Error.Message)
		}
		if len(parsed.Choices) > 0 {
			return parsed.Choices[0].Message.Content, nil
		}
	}
	var sb strings.Builder
	sawEvent := false
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}
		sawEvent = true
		var chunk translateAIChatStreamChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		if chunk.Error != nil && strings.TrimSpace(chunk.Error.Message) != "" {
			return "", fmt.Errorf("ai translate: %s", chunk.Error.Message)
		}
		for _, c := range chunk.Choices {
			if c.Delta.Content != "" {
				sb.WriteString(c.Delta.Content)
			} else if c.Message.Content != "" {
				sb.WriteString(c.Message.Content)
			}
		}
	}
	if sawEvent {
		return sb.String(), nil
	}
	return "", fmt.Errorf("ai translate: invalid response: %s", truncateForError(raw))
}

// stripTranslateAICodeFence 去掉模型偶尔包在外面的 ```json ... ``` 围栏。
func stripTranslateAICodeFence(content string) string {
	content = strings.TrimSpace(content)
	if !strings.HasPrefix(content, "```") {
		return content
	}
	if nl := strings.IndexByte(content, '\n'); nl >= 0 {
		content = content[nl+1:]
	} else {
		content = strings.TrimPrefix(content, "```json")
		content = strings.TrimPrefix(content, "```")
	}
	content = strings.TrimSpace(content)
	if strings.HasSuffix(content, "```") {
		content = strings.TrimSpace(strings.TrimSuffix(content, "```"))
	}
	return content
}

// parseTranslateAIArray 把 AI 返回的译文集映射回输入分段。
// 首选严格 JSON 字符串数组；部分翻译模型（如混元 hy-mt3）会忽略
// "只输出 JSON 数组" 的指令、直接逐行返回纯文本，这里做兼容兜底：
// 单段直接返回全文；多段按换行拆分且行数必须与分段数一致。
func parseTranslateAIArray(content string, chunk []string) ([]string, error) {
	content = stripTranslateAICodeFence(content)
	want := len(chunk)
	var arr []string
	jsonErr := json.Unmarshal([]byte(content), &arr)
	if jsonErr == nil {
		if len(arr) != want {
			return nil, fmt.Errorf("ai translate: expected %d segments, got %d", want, len(arr))
		}
		return fillTranslateAIFallbacks(arr, chunk), nil
	}
	// 兼容数组前后夹带说明文字：截取第一个 '[' 到最后一个 ']' 再试。
	if start := strings.IndexByte(content, '['); start >= 0 {
		if end := strings.LastIndexByte(content, ']'); end > start {
			var inner []string
			if err := json.Unmarshal([]byte(content[start:end+1]), &inner); err == nil {
				if len(inner) != want {
					return nil, fmt.Errorf("ai translate: expected %d segments, got %d", want, len(inner))
				}
				return fillTranslateAIFallbacks(inner, chunk), nil
			}
		}
	}
	// 纯文本兜底（单段：整段就是译文）。
	if want == 1 {
		text := strings.TrimSpace(content)
		if strings.HasPrefix(text, `"`) {
			var s string
			if err := json.Unmarshal([]byte(text), &s); err == nil && strings.TrimSpace(s) != "" {
				return []string{s}, nil
			}
		}
		if text == "" {
			return nil, errors.New("ai translate: empty response")
		}
		return []string{text}, nil
	}
	// 多段纯文本：模型逐行输出，每行对应一个分段。
	lines := strings.Split(content, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], "\r")
	}
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == want {
		return fillTranslateAIFallbacks(lines, chunk), nil
	}
	return nil, fmt.Errorf("ai translate: response is not a string array (content length %d bytes)", len(content))
}

func fillTranslateAIFallbacks(translated, chunk []string) []string {
	for i := range translated {
		if strings.TrimSpace(translated[i]) == "" {
			translated[i] = chunk[i]
		}
	}
	return translated
}

func truncateForError(raw []byte) string {
	value := strings.Join(strings.Fields(string(raw)), " ")
	if runes := []rune(value); len(runes) > 200 {
		return string(runes[:200]) + "…"
	}
	return value
}
