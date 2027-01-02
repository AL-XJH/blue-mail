package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aymerick/douceur/parser"
	"github.com/go-chi/chi/v5"
	"github.com/microcosm-cc/bluemonday"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// 三个上游按顺序尝试，第一个成功即返回。
//
//  1. clients5.google.com 的 dict-chrome-ex 接口——Chrome 划词翻译用的那个，
//     能一次带多个 q 批量翻，且数据中心 IP 上仍然可用（gtx 接口在云厂商 IP 上
//     一律返回 429，就是「点击翻译会翻译失败」的根因）。
//  2. translate.googleapis.com 的 gtx 接口——老接口，住宅 IP 上很稳，云上常 429。
//  3. MyMemory——完全独立的第三方，单次请求有长度限制，只用来兜底短文本。
var (
	googleDictEndpoint = "https://clients5.google.com/translate_a/t"
	googleGTXEndpoint  = "https://translate.googleapis.com/translate_a/single"
	myMemoryEndpoint   = "https://api.mymemory.translated.net/get"

	translateHTTPClient = &http.Client{Timeout: 12 * time.Second}
)

const (
	translateBatchTexts       = 16               // 一次批量请求最多带多少段文本
	translateBatchRunes       = 4000             // 一次批量请求最多多少字符（URL/表单都别撑爆）
	translateMyMemoryMax      = 450              // MyMemory 单次上限经验值
	translateMyMemoryMaxItems = 40               // 兜底逐条翻译的条数上限，别让一封 HTML 邮件打成几千次外呼
	translateGTXMaxItems      = 40               // gtx 逐条翻译同样要设上限，避免大量短节点串行外呼
	translateTotalBudget      = 60 * time.Second // 一次翻译调用的总时限，避免逐条回退长期占用请求
	translateCacheSize        = 2000             // 译文缓存条数
	translateCacheBytes       = 32 << 20         // 原文键、译文和源语言的总字节数
)

type translateMailMessageRequest struct {
	TargetLanguage string `json:"targetLanguage"`
}

type translateMailMessageResponse struct {
	TranslatedText string `json:"translatedText"`
	TranslatedHTML string `json:"translatedHtml,omitempty"`
	SourceLanguage string `json:"sourceLanguage,omitempty"`
	TargetLanguage string `json:"targetLanguage"`
	Truncated      bool   `json:"truncated"`
	// Provider 是本次译文实际使用的引擎：ai 或 builtin。AI 调用失败退回内置
	// 引擎时这里必须报 builtin，界面才能如实显示「谷歌翻译」。
	Provider string `json:"provider,omitempty"`
}

// 译文缓存：同一封邮件来回切原文/译文、或多人看同一封时不用重复打上游。
var translateCache = translationCache{items: make(map[string]translationResult)}

type translationResult struct {
	text, source string
}

type translationCache struct {
	sync.Mutex
	items map[string]translationResult
	keys  [translateCacheSize]string // 按写入顺序循环使用，命中不改队列。
	head  int
	bytes int
}

// 缓存跨越容量时只移除最旧的条目，不能让同一次批量翻译刚写入的前半批全部失效。
func (c *translationCache) evictOldest() {
	key := c.keys[c.head]
	value := c.items[key]
	c.bytes -= len(key) + len(value.text) + len(value.source)
	delete(c.items, key)
	c.keys[c.head] = ""
	c.head = (c.head + 1) % len(c.keys)
}

// 缓存键带引擎名：切换引擎后不能把上一个引擎的译文直接当成新引擎的结果。
func translateCacheKey(provider, target, text string) string {
	return provider + "\x00" + target + "\x00" + text
}

func (c *translationCache) get(provider, target, text string) (translationResult, bool) {
	c.Lock()
	defer c.Unlock()
	value, ok := c.items[translateCacheKey(provider, target, text)]
	return value, ok
}

func (c *translationCache) put(provider, target, text string, value translationResult) {
	if len(text)+len(value.text)+len(value.source)+len(provider)+len(target)+2 > translateCacheBytes {
		return
	}
	key := translateCacheKey(provider, target, text)
	c.Lock()
	defer c.Unlock()
	// 允许调用方在锁内清空 items，同时丢弃旧队列中的引用。
	if len(c.items) == 0 && c.bytes != 0 {
		clear(c.keys[:])
		c.head, c.bytes = 0, 0
	}
	if previous, ok := c.items[key]; ok {
		c.bytes -= len(previous.text) + len(previous.source)
	} else {
		if len(c.items) == len(c.keys) {
			c.evictOldest()
		}
		c.keys[(c.head+len(c.items))%len(c.keys)] = key
		c.bytes += len(key)
	}
	c.items[key] = value
	c.bytes += len(value.text) + len(value.source)
	for c.bytes > translateCacheBytes {
		c.evictOldest()
	}
}

func (a *App) handleTranslateMailMessage(w http.ResponseWriter, r *http.Request) {
	if !a.config().MailTranslateEnabled {
		respondError(w, http.StatusForbidden, "mail translation is disabled")
		return
	}
	var req translateMailMessageRequest
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	target := normalizeTranslateTarget(req.TargetLanguage)
	if target == "" {
		respondError(w, http.StatusBadRequest, "unsupported target language")
		return
	}
	id := chi.URLParam(r, "id")
	access, err := a.localMessageReadAccess(r, id)
	if err != nil {
		respondStoredMailReadError(w, err)
		return
	}
	where, args := a.localMessageReadSQL(r, id, access)
	a.translateStoredMail(w, r, target, `SELECT m.body_text,m.body_html,m.snippet FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id`+where, args...)
}

// 翻译只消费正文和摘要。先在同一条查询内核验可见性，释放连接后再调用上游。
func (a *App) translateStoredMail(w http.ResponseWriter, r *http.Request, target, query string, args ...any) {
	var text, htmlBody, snippet string
	if err := a.db.QueryRowContext(r.Context(), query, args...).Scan(&text, &htmlBody, &snippet); err != nil {
		respondStoredMailReadError(w, err)
		return
	}
	a.translateMailContent(w, r, text, htmlBody, snippet, target)
}

func respondStoredMailReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	respondError(w, http.StatusInternalServerError, "failed to load message")
}

func (a *App) translateMailContent(w http.ResponseWriter, r *http.Request, bodyText, bodyHTML, snippet, target string) {
	maxChars := a.config().MailTranslateMaxChars
	if maxChars <= 0 {
		maxChars = 8000
	}
	fail := func(err error) {
		if a.log != nil {
			a.log.Warn("mail translation failed", "target", target, "error", err)
		}
		respondError(w, http.StatusBadGateway, "translation service unavailable, please retry later")
	}
	if strings.TrimSpace(bodyHTML) != "" {
		result, err := a.translateHTMLTextNodes(r.Context(), a.policy, bodyHTML, target, maxChars)
		if err != nil {
			fail(err)
			return
		}
		if result != nil {
			respondJSON(w, http.StatusOK, result)
			return
		}
	}

	// 仅在没有可翻译的 HTML 节点时使用纯文本正文或摘要。
	text := strings.TrimSpace(bodyText)
	if text == "" {
		text = strings.TrimSpace(snippet)
	}
	if text == "" {
		respondError(w, http.StatusBadRequest, "message has no translatable text")
		return
	}
	text, truncated := truncateRunes(text, maxChars)
	translated, source, provider, err := a.translateTexts(r.Context(), []string{text}, target)
	if err != nil {
		fail(err)
		return
	}
	respondJSON(w, http.StatusOK, translateMailMessageResponse{
		TranslatedText: translated[0],
		SourceLanguage: source,
		TargetLanguage: target,
		Truncated:      truncated,
		Provider:       provider,
	})
}

func (a *App) handleTranslateExternalIMAPMessage(w http.ResponseWriter, r *http.Request) {
	if !a.config().MailTranslateEnabled {
		respondError(w, http.StatusForbidden, "mail translation is disabled")
		return
	}
	var req translateMailMessageRequest
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	target := normalizeTranslateTarget(req.TargetLanguage)
	if target == "" {
		respondError(w, http.StatusBadRequest, "unsupported target language")
		return
	}
	account, ok := a.externalIMAPAccountForMailRequest(w, r)
	if !ok {
		return
	}
	if account.StorageMode == externalIMAPStorageLocal {
		messageID := chi.URLParam(r, "remoteId")
		a.translateStoredMail(w, r, target, `SELECT m.body_text,m.body_html,m.snippet
 FROM external_imap_messages em JOIN messages m ON m.id=em.local_message_id
 JOIN external_imap_accounts a ON a.id=em.account_id AND a.mailbox_id=m.mailbox_id
 WHERE em.account_id=? AND em.local_message_id=? AND m.mailbox_id=? AND a.user_id=? AND a.storage_mode=? AND `+externalIMAPActiveAccountSQL+` LIMIT 1`,
			account.ID, messageID, account.MailboxID, currentUser(r).ID, externalIMAPStorageLocal)
		return
	}
	folder, uid, ok := decodeExternalRemoteID(w, chi.URLParam(r, "remoteId"))
	if !ok {
		return
	}
	client, err := a.externalIMAP.openExternalIMAPClient(r.Context(), account)
	if err != nil {
		// R6 BUG-004：外部连接错误可能含内网主机/端口，只写日志。
		a.log.Warn("external imap connection failed", "handler", "translate", "error", err)
		respondError(w, http.StatusBadRequest, "外部邮箱连接失败，请稍后重试")
		return
	}
	defer client.Close()
	raw, remote, err := client.FetchRaw(r.Context(), folder, uid)
	if err != nil {
		respondError(w, http.StatusBadRequest, "failed to load remote message")
		return
	}
	stored, _, err := a.parseMaildirMessage(raw, account.Username)
	text := ""
	bodyHTML := ""
	if err == nil {
		text = strings.TrimSpace(stored.BodyText)
		if text == "" {
			text = strings.TrimSpace(stored.Snippet)
		}
		bodyHTML = stored.BodyHTML
	}
	if text == "" {
		text = strings.TrimSpace(remote.Snippet)
	}
	a.translateMailContent(w, r, text, bodyHTML, remote.Snippet, target)
}

// translateTexts 批量翻译：返回与入参等长的切片（失败的位置保留原文）。
//
// 引擎由后台设置决定：ai 走 OpenAI 兼容接口，配不全或调用失败时自动退回
// 内置免费接口，翻译按钮不能因为模型配额用完就整站不可用。
func (a *App) translateTexts(ctx context.Context, texts []string, target string) ([]string, string, string, error) {
	return a.translateTextsWithCompletion(ctx, texts, target, false)
}

// Notifications require every requested item to complete before replacing a
// card. Mail bodies retain the existing partial-success behavior.
func (a *App) translateTextsWithCompletion(ctx context.Context, texts []string, target string, requireComplete bool) ([]string, string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, translateTotalBudget)
	defer cancel()

	out := make([]string, len(texts))
	copy(out, texts)

	// Settings may be replaced while a request is in flight. Keep the model,
	// upstream call, cached translations and failure window on one snapshot.
	cfg := a.config()
	provider, scope := translateProviderBuiltin, translateProviderBuiltin
	if normalizeTranslateProvider(cfg.TranslateProvider) == translateProviderAI && cfg.aiTranslateConfigured() {
		aiScope := cfg.translateAIScope()
		if !translateAIInCooldown(aiScope, a.now()) {
			provider, scope = translateProviderAI, aiScope
		}
	}

	// 同一封邮件里的重复节点共用一次缓存查找和上游请求。只有实际取得
	// 译文才覆盖对应位置，部分失败时保留各节点原有的空白和内容。
	pending := make([]int, 0, len(texts))
	first := make(map[string]int)
	duplicates := make(map[int][]int)
	for i, text := range texts {
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			continue
		}
		if j, ok := first[trimmed]; ok {
			duplicates[j] = append(duplicates[j], i)
			continue
		}
		first[trimmed] = i
		pending = append(pending, i)
	}
	sources := make([]string, len(texts))
	apply := func(i int, value translationResult) {
		out[i], sources[i] = value.text, value.source
		for _, j := range duplicates[i] {
			out[j], sources[j] = value.text, value.source
		}
	}
	// 按原文顺序选择已识别的源语言，首次请求、部分命中和全部命中保持一致。
	sourceLanguage := func() string {
		for _, source := range sources {
			if source != "" {
				return source
			}
		}
		return ""
	}
	loadCached := func() {
		remaining := pending[:0]
		for _, i := range pending {
			if cached, ok := translateCache.get(scope, target, strings.TrimSpace(texts[i])); ok {
				apply(i, cached)
				continue
			}
			remaining = append(remaining, i)
		}
		pending = remaining
	}
	save := func(i int, value translationResult) {
		apply(i, value)
		translateCache.put(scope, target, strings.TrimSpace(texts[i]), value)
	}
	loadCached()
	if len(pending) == 0 {
		return out, sourceLanguage(), provider, nil
	}

	if provider == translateProviderAI {
		translated, err := cfg.aiTranslateTexts(ctx, gather(texts, pending), target)
		if err == nil || err == errTranslateAIBudget {
			remaining := pending[:0]
			for n, i := range pending {
				if translated[n] == "" {
					remaining = append(remaining, i)
					continue
				}
				save(i, translationResult{text: translated[n]})
			}
			pending = remaining
			if len(pending) == 0 {
				return out, sourceLanguage(), translateProviderAI, nil
			}
		}
		// 退回内置引擎时用 builtin 的缓存键，别把免费接口的译文写进 AI 的缓存位。
		if a.log != nil {
			a.log.Warn("ai translate failed; falling back to builtin engines", "error", err)
		}
		// 冷却一小段时间：AI 端点挂了（密钥错、限流、网络不通）时不能让每个
		// 请求都白等 30 秒超时再退回免费接口。
		// 客户端断开或本地时限耗尽不代表上游异常。
		if ctx.Err() == nil && err != errTranslateAIBudget {
			translateAIStartCooldown(scope, a.now())
		}
		scope = translateProviderBuiltin
		// The response has one provider for the whole body. Rebuild the work
		// list from every distinct input so AI cache hits or completed jobs
		// cannot remain in a response attributed to the builtin engines.
		// Completed AI results stay in their own cache for a later retry.
		copy(out, texts)
		clear(sources)
		pending = pending[:0]
		for i, text := range texts {
			if trimmed := strings.TrimSpace(text); trimmed != "" && first[trimmed] == i {
				pending = append(pending, i)
			}
		}
		// 上次退回 builtin 时写入的是 builtin 键，这里要重新吃一遍缓存，否则
		// 同一封邮件每次打开都会再打一次免费接口。
		loadCached()
		if len(pending) == 0 {
			return out, sourceLanguage(), translateProviderBuiltin, nil
		}
	}

	// 一个 HTML 节点（或纯文本整封邮件）也可能超过单批上限。
	// 先统一分段，让所有回退引擎共享尝试次数和总时限。
	segments := make([]string, 0, len(pending))
	separators := make(map[int][]string)
	for _, i := range pending {
		text := strings.TrimSpace(texts[i])
		for {
			part, sep, rest := nextTranslationSegment(text)
			segments = append(segments, part)
			if rest == "" {
				break
			}
			separators[i] = append(separators[i], sep)
			text = rest
		}
	}
	translated, err := translateBuiltinSegments(ctx, segments, target)
	succeeded := len(first) - len(pending) // 包括已命中缓存的原文
	for _, i := range pending {
		seps := separators[i]
		count := len(seps) + 1
		value := joinTranslationSegments(translated[:count], seps)
		translated = translated[count:]
		if value.text != "" {
			save(i, value)
			succeeded++
		}
	}
	if succeeded == len(first) || succeeded > 0 && !requireComplete {
		err = nil
	} else if requireComplete && err == nil {
		err = errors.New("translation is incomplete")
	}
	return out, sourceLanguage(), translateProviderBuiltin, err
}

// 输入已去掉两端空白。优先在后半段的词界或句末切分，找不到时
// 按完整字符切。把分隔空白留在本地，防止上游裁掉换行或引入重复空格。
func nextTranslationSegment(text string) (part, separator, rest string) {
	prefix := clipRunes(text, translateBatchRunes)
	if len(prefix) == len(text) {
		return text, "", ""
	}
	cut := len(prefix)
	next, _ := utf8.DecodeRuneInString(text[cut:])
	if !unicode.IsSpace(next) {
		pos := cut
		for range translateBatchRunes / 2 {
			r, size := utf8.DecodeLastRuneInString(text[:pos])
			if unicode.IsSpace(r) || strings.ContainsRune("。！？!?", r) {
				cut = pos
				break
			}
			pos -= size
		}
	}
	part = strings.TrimRightFunc(text[:cut], unicode.IsSpace)
	rest = strings.TrimLeftFunc(text[cut:], unicode.IsSpace)
	return part, text[len(part) : len(text)-len(rest)], rest
}

// 缺一段就保留整个原始节点，避免半段译文被缓存或标注为完整译文。
func joinTranslationSegments(parts []translationResult, separators []string) translationResult {
	if len(parts) == 1 {
		return parts[0]
	}
	size := 0
	for i, part := range parts {
		if part.text == "" {
			return translationResult{}
		}
		if size >= 0 {
			n := uint(len(part.text))
			if i > 0 {
				n += uint(len(separators[i-1]))
			}
			if n > uint(int(^uint(0)>>1)-size) {
				size = -1
			} else {
				size += int(n)
			}
		}
	}
	var b strings.Builder
	if size > 0 {
		b.Grow(size)
	}
	var source string
	for i, part := range parts {
		if i > 0 {
			b.WriteString(separators[i-1])
		}
		b.WriteString(part.text)
		if source == "" {
			source = part.source
		}
	}
	return translationResult{text: b.String(), source: source}
}

// 返回与输入对齐的切片，未取得译文的位置为空。仅对失败批次及后续片段回退。
func translateBuiltinSegments(ctx context.Context, segments []string, target string) ([]translationResult, error) {
	translated, err := googleDictTranslate(ctx, segments, target)
	if err == nil {
		return translated, nil
	}
	failures := []string{"dict: " + err.Error()}
	out := make([]translationResult, len(segments))
	start := copy(out, translated)
	for n, text := range segments[start:] {
		if n >= translateGTXMaxItems {
			failures = append(failures, "gtx: attempt limit reached")
			break
		}
		value, src, gerr := googleGTXTranslate(ctx, text, target)
		if gerr != nil {
			failures = append(failures, "gtx: "+gerr.Error())
			var status gtxStatusError
			if errors.As(gerr, &status) && (status == http.StatusRequestEntityTooLarge || status == http.StatusRequestURITooLong || status == http.StatusUnprocessableEntity) {
				// A rejected segment may still be translated by MyMemory.
				// Keep trying GTX for the other segments within the same budget.
				continue
			}
			break
		}
		out[start+n] = translationResult{text: value, source: src}
	}
	// MyMemory 仅支持短文本。限制逐条回退次数，避免大量节点耗尽请求预算。
	attempted := 0
	for i, text := range segments[start:] {
		if attempted >= translateMyMemoryMaxItems {
			break
		}
		if out[start+i].text != "" || utf8.RuneCountInString(text) > translateMyMemoryMax {
			continue
		}
		attempted++
		value, merr := myMemoryTranslate(ctx, text, target)
		if merr != nil {
			failures = append(failures, "mymemory: "+merr.Error())
			continue
		}
		out[start+i] = translationResult{text: value}
	}
	return out, errors.New(strings.Join(failures, "; "))
}

func gather(texts []string, indexes []int) []string {
	out := make([]string, 0, len(indexes))
	for _, i := range indexes {
		out = append(out, strings.TrimSpace(texts[i]))
	}
	return out
}

// googleDictTranslate 批量调用 dict-chrome-ex，发生错误时仅返回此前完整批次的有序译文。
func googleDictTranslate(ctx context.Context, texts []string, target string) ([]translationResult, error) {
	if len(texts) == 0 {
		return nil, errors.New("empty input")
	}
	results := make([]translationResult, 0, len(texts))
	for start := 0; start < len(texts); {
		end, runes := start, 0
		for end < len(texts) {
			n := utf8.RuneCountInString(texts[end])
			if n > translateBatchRunes {
				return results, errors.New("dict segment too long")
			}
			if end > start && (end-start >= translateBatchTexts || runes+n > translateBatchRunes) {
				break
			}
			runes += n
			end++
		}
		part, err := googleDictBatch(ctx, texts[start:end], target)
		if err != nil {
			return results, err
		}
		if len(part) != end-start {
			return results, fmt.Errorf("dict response item count %d, want %d", len(part), end-start)
		}
		for index, value := range part {
			if strings.TrimSpace(value.text) == "" {
				return results, fmt.Errorf("empty dict response item %d", index)
			}
		}
		results = append(results, part...)
		start = end
	}
	return results, nil
}

func googleDictBatch(ctx context.Context, texts []string, target string) ([]translationResult, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	endpoint := googleDictEndpoint + "?" + url.Values{
		"client": {"dict-chrome-ex"},
		"sl":     {"auto"},
		"tl":     {target},
	}.Encode()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, strings.NewReader(encodeGoogleDictForm(texts)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "application/json,text/plain,*/*")

	res, err := translateHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 512))
		return nil, fmt.Errorf("dict endpoint status %d", res.StatusCode)
	}
	var raw any
	if err := json.NewDecoder(io.LimitReader(res.Body, 8*1024*1024)).Decode(&raw); err != nil {
		return nil, err
	}
	return parseChromeDictResponse(raw)
}

// parseChromeDictResponse 解析 [["译文","源语言"], ...]；单条时也可能是 ["译文","源语言"]。
func parseChromeDictResponse(raw any) ([]translationResult, error) {
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("unexpected response type")
	}
	// 扁平形态：["译文","en"]
	if len(items) == 2 {
		if first, ok := items[0].(string); ok {
			if lang, ok := items[1].(string); ok {
				return []translationResult{{text: first, source: lang}}, nil
			}
		}
	}
	out := make([]translationResult, 0, len(items))
	for index, item := range items {
		pair, ok := item.([]any)
		if !ok || len(pair) == 0 {
			// 跳过坏项会让后面的译文整体错位（第 n 条译文对到第 n+1 个节点），
			// 宁可整批失败退回下一个引擎。
			return nil, fmt.Errorf("malformed dict response item %d", index)
		}
		text, ok := pair[0].(string)
		if !ok {
			return nil, fmt.Errorf("malformed dict response item %d", index)
		}
		value := translationResult{text: text}
		if len(pair) > 1 {
			value.source, _ = pair[1].(string)
		}
		out = append(out, value)
	}
	if len(out) == 0 {
		return nil, errors.New("empty dict response")
	}
	return out, nil
}

type gtxStatusError int

func (status gtxStatusError) Error() string {
	return fmt.Sprintf("gtx status %d", int(status))
}

func googleGTXTranslate(ctx context.Context, text, target string) (string, string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	params := url.Values{}
	params.Set("client", "gtx")
	params.Set("sl", "auto")
	params.Set("tl", target)
	params.Set("dt", "t")
	params.Set("q", text)
	// 走 POST 表单而不是把正文塞 GET 的 q：8000 rune 的正文百分号编码后能到
	// 几十 KB，URL 一长就被 414/431 或中间层静默截断，这一级回退等于只对小段有效。
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, googleGTXEndpoint, strings.NewReader(params.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	res, err := translateHTTPClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1024))
		return "", "", gtxStatusError(res.StatusCode)
	}
	var raw any
	if err := json.NewDecoder(io.LimitReader(res.Body, 8*1024*1024)).Decode(&raw); err != nil {
		return "", "", err
	}
	translated, source := parseGoogleTranslateResponse(raw)
	translated = strings.TrimSpace(translated)
	if translated == "" {
		return "", source, errors.New("empty translation")
	}
	return translated, source, nil
}

func myMemoryTranslate(ctx context.Context, text, target string) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	params := url.Values{}
	params.Set("q", text)
	params.Set("langpair", "autodetect|"+myMemoryLang(target))
	params.Set("de", "blue-mail@localhost")
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, myMemoryEndpoint+"?"+params.Encode(), nil)
	if err != nil {
		// 请求 URL 包含原文，不能将 url.Error 传给日志或管理页。
		if reqCtx.Err() != nil {
			return "", reqCtx.Err()
		}
		return "", errors.New("mymemory request failed")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	res, err := translateHTTPClient.Do(req)
	if err != nil {
		// 请求 URL 包含原文，不能将 url.Error 传给日志或管理页。
		if reqCtx.Err() != nil {
			return "", reqCtx.Err()
		}
		return "", errors.New("mymemory request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1024))
		return "", fmt.Errorf("mymemory status %d", res.StatusCode)
	}
	var payload struct {
		ResponseData struct {
			TranslatedText string `json:"translatedText"`
		} `json:"responseData"`
		ResponseStatus any `json:"responseStatus"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2*1024*1024)).Decode(&payload); err != nil {
		return "", err
	}
	// 免费额度用尽时 MyMemory 仍回 HTTP 200，正文是
	// "MYMEMORY WARNING: YOU USED ALL AVAILABLE FREE TRANSLATIONS FOR TODAY..."。
	// 不查 responseStatus 就会把这句警告当成译文写进缓存。
	switch code := payload.ResponseStatus.(type) {
	case nil: // Older responses can omit the status.
	case float64:
		if code != http.StatusOK {
			return "", errors.New("mymemory returned an error status")
		}
	case string:
		if strings.TrimSpace(code) != "200" {
			return "", errors.New("mymemory returned an error status")
		}
	default:
		return "", errors.New("invalid mymemory response status")
	}
	value := strings.TrimSpace(payload.ResponseData.TranslatedText)
	if value == "" {
		return "", errors.New("empty mymemory translation")
	}
	if strings.HasPrefix(strings.ToUpper(value), "MYMEMORY WARNING") {
		return "", errors.New("mymemory quota exhausted")
	}
	return value, nil
}

func myMemoryLang(target string) string {
	switch target {
	case "zh-CN":
		return "zh-CN"
	case "zh-TW":
		return "zh-TW"
	default:
		return target
	}
}

// translateHTMLTextNodes 从译后 HTML 生成纯文本。没有可译节点时返回 nil, nil。
func (a *App) translateHTMLTextNodes(ctx context.Context, policy *HTMLPolicy, bodyHTML, target string, maxChars int) (*translateMailMessageResponse, error) {
	nodes, err := html.ParseFragment(strings.NewReader(bodyHTML), nil)
	if err != nil {
		return nil, err
	}
	remaining := maxChars
	truncated := false
	type translationTarget struct {
		node *html.Node
		text *string
	}
	var targets []translationTarget
	var containers []*html.Node
	var snippets []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && (shouldSkipHTMLTranslationElement(n.Data) || mailTextHidden(n)) {
			return
		}
		// 图片关闭加载时 alt 是读者能看到的正文。只翻译该属性，
		// 不读取图片，也不将图片地址或其他属性发送给翻译服务。
		var content *string
		if n.Type == html.TextNode {
			content = &n.Data
		} else if n.Type == html.ElementNode && n.Data == "img" {
			for i, attr := range n.Attr {
				if attr.Namespace == "" && attr.Key == "alt" {
					content = &n.Attr[i].Val
					break
				}
			}
		}
		if content != nil {
			text := strings.TrimSpace(*content)
			if containsTranslatableLetter(text) {
				if remaining <= 0 {
					truncated = true
					return
				}
				limited, cut := truncateRunes(text, remaining)
				if cut {
					truncated = true
				} else {
					remaining -= utf8.RuneCountInString(limited)
				}
				targets = append(targets, translationTarget{n, content})
				snippets = append(snippets, limited)
			}
		}
		before := len(targets)
		for c := n.FirstChild; c != nil && !truncated; c = c.NextSibling {
			walk(c)
		}
		// 只记录含翻译目标的祖先，按从内到外的顺序处理嵌套的行内格式。
		if len(targets) > before && n.Type == html.ElementNode {
			containers = append(containers, n)
		}
	}
	for _, n := range nodes {
		walk(n)
		if truncated {
			break
		}
	}
	if len(snippets) == 0 {
		return nil, nil
	}
	translated, source, provider, err := a.translateTexts(ctx, snippets, target)
	if err != nil {
		return nil, err
	}
	fullyTranslated := make(map[*html.Node]bool, len(targets))
	for i, item := range targets {
		value := translated[i]
		if strings.TrimSpace(value) == "" {
			continue
		}
		updated := strings.Replace(*item.text, snippets[i], value, 1)
		image := item.node.Type == html.ElementNode
		// UGCPolicy 会删除不符合 Paragraph 的整个 alt。保留原说明，
		// 不能因为译文含有不支持的符号而让图片失去替代文字。
		if image && policy != nil && !bluemonday.Paragraph.MatchString(updated) {
			continue
		}
		complete := strings.TrimSpace(*item.text) == snippets[i] && strings.TrimSpace(value) != snippets[i] && containsTranslatableLetter(value)
		*item.text = updated
		if complete {
			if image {
				setTranslatedMailAttribute(item.node, "lang", target)
				setTranslatedMailAttribute(item.node, "dir", "ltr")
			} else {
				fullyTranslated[item.node] = true
			}
		}
	}
	isolationNodes := translatedMailIsolationNodes{batch: len(targets) >= 64}
	for _, n := range containers {
		markTranslatedMailLanguage(n, target, fullyTranslated, &isolationNodes)
	}
	var b strings.Builder
	for _, n := range nodes {
		if err := html.Render(&b, n); err != nil {
			return nil, err
		}
	}
	out := b.String()
	if policy != nil {
		out = policy.Sanitize(out)
	}
	plain := htmlToPlainText(out)
	if strings.TrimSpace(plain) == "" {
		return nil, errors.New("translated HTML has no visible text")
	}
	return &translateMailMessageResponse{
		TranslatedText: plain,
		TranslatedHTML: out,
		SourceLanguage: source,
		TargetLanguage: target,
		Truncated:      truncated,
		Provider:       provider,
	}, nil
}

// 仅给整段已翻译的文本标注朗读语言。保留混排、截断及含代码或图片的
// 容器原有语言，不改变表格列序、列表标记或未翻译的双向文本。
type translatedMailIsolationSlot struct {
	node html.Node
	attr [1]html.Attribute
}

type translatedMailIsolationNodes struct {
	batch bool
	free  []translatedMailIsolationSlot
}

func (nodes *translatedMailIsolationNodes) next() *html.Node {
	// Small messages keep their existing allocation cost. Larger tables share
	// fixed backing blocks, so appending more cells cannot move prior nodes.
	if !nodes.batch {
		return &html.Node{Type: html.ElementNode, DataAtom: atom.Bdi, Data: "bdi", Attr: []html.Attribute{{Key: "dir", Val: "ltr"}}}
	}
	if len(nodes.free) == 0 {
		nodes.free = make([]translatedMailIsolationSlot, 40)
	}
	slot := &nodes.free[0]
	nodes.free = nodes.free[1:]
	slot.attr[0] = html.Attribute{Key: "dir", Val: "ltr"}
	slot.node.Type = html.ElementNode
	slot.node.DataAtom = atom.Bdi
	slot.node.Data = "bdi"
	slot.node.Attr = slot.attr[:]
	return &slot.node
}

func markTranslatedMailLanguage(n *html.Node, target string, fullyTranslated map[*html.Node]bool, isolationNodes *translatedMailIsolationNodes) {
	paragraph, inline := false, false
	switch n.Data {
	case "body", "article", "aside", "section", "summary", "center",
		"p", "div", "h1", "h2", "h3", "h4", "h5", "h6",
		"blockquote", "caption", "figure", "figcaption", "dt", "dd":
		paragraph = true
	case "span", "font", "strike", "tt", "strong", "em", "a", "b", "i", "u", "s", "small", "mark", "sub", "sup",
		"q", "cite", "abbr", "acronym", "dfn", "del", "ins", "time", "bdi", "bdo":
		inline = true
	case "li", "td", "th":
	default:
		return
	}
	hasTranslation := false
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if fullyTranslated[child] {
			hasTranslation = true
			continue
		}
		switch child.Type {
		case html.ElementNode:
			if child.Data != "br" && child.Data != "wbr" {
				return
			}
		case html.TextNode:
			if containsTranslatableLetter(child.Data) {
				return
			}
		}
	}
	if !hasTranslation {
		return
	}
	// 只把已完整翻译的行内内容计入父段落。块级元素仍是独立的布局边界。
	if inline {
		fullyTranslated[n] = true
	}
	setTranslatedMailAttribute(n, "lang", target)
	// 短按钮或表头翻译后可能长达一整句。只放开完整译文自身的
	// nowrap 和链接的固定高度，保留周围邮件的布局设置。
	for i, attr := range n.Attr {
		if attr.Namespace == "" && attr.Key == "style" {
			n.Attr[i].Val = wrapTranslatedMailStyle(attr.Val, n.DataAtom == atom.A)
		}
	}
	// 目前支持的目标语言（简繁中文、英文）均为从左至右。bdo 会强制反转
	// 译文字符，bdi 则独立于父段落决定方向，两者都需要单独更新。
	if paragraph || n.Data == "bdo" || n.Data == "bdi" {
		setTranslatedMailAttribute(n, "dir", "ltr")
	} else if inline {
		// 显式 rtl 会把英文句末标点移到开头。未指定方向的行内文字仍随父段落，
		// 避免把相邻的单词切成多个独立的双向文本片段。
		for i, attr := range n.Attr {
			if attr.Namespace == "" && attr.Key == "dir" && strings.EqualFold(attr.Val, "rtl") {
				n.Attr[i].Val = "ltr"
			}
		}
	} else if translatedMailDirection(n) == "rtl" {
		// 单独设置单元格或列表项的方向会移动对齐和标记。只隔离内部译文，
		// 使句末标点留在右侧，同时保留容器的布局和列序。
		if child := n.FirstChild; child != nil && child == n.LastChild && child.DataAtom == atom.Bdi && translatedMailDirection(child) == "ltr" {
			return
		}
		text := isolationNodes.next()
		for n.FirstChild != nil {
			child := n.FirstChild
			n.RemoveChild(child)
			text.AppendChild(child)
		}
		n.AppendChild(text)
	}
}

func translatedMailDirection(n *html.Node) string {
	for ; n != nil; n = n.Parent {
		for _, attr := range n.Attr {
			if attr.Namespace != "" || attr.Key != "dir" {
				continue
			}
			switch dir := strings.ToLower(attr.Val); dir {
			case "rtl", "ltr", "auto":
				return dir
			}
		}
	}
	return ""
}

var translatedLinkHeight = regexp.MustCompile(`(?i)^(?:[0-9]*[1-9][0-9]*(?:\.[0-9]*)?|[0-9]*\.[0-9]*[1-9][0-9]*)(?:px|em|rem|pt|pc|cm|mm|in|ex|ch)$`)

func translatedMailStyleNoWrap(style string) bool {
	const word = "nowrap"
	for i := 0; i < len(style); i++ {
		if style[i] >= utf8.RuneSelf {
			return strings.Contains(strings.ToLower(style), word)
		}
		if style[i]|0x20 != word[0] || len(style)-i < len(word) {
			continue
		}
		matched := true
		for j := 1; j < len(word); j++ {
			if style[i+j]|0x20 != word[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func wrapTranslatedMailStyle(style string, link bool) string {
	if link {
		lower := strings.ToLower(style)
		if !strings.Contains(lower, "nowrap") && !strings.Contains(lower, "height") {
			return style
		}
	} else if !translatedMailStyleNoWrap(style) {
		return style
	}
	// Use the same declaration parser as the HTML policy to preserve quoted
	// values and distinguish height from line-height and other properties.
	input := strings.TrimRightFunc(style, unicode.IsSpace)
	if !strings.HasSuffix(input, ";") {
		input += ";"
	}
	declarations, err := parser.ParseDeclarations(input)
	if err != nil {
		return style
	}
	changed := false
	for _, declaration := range declarations {
		switch strings.ToLower(declaration.Property) {
		case "white-space":
			if strings.EqualFold(declaration.Value, "nowrap") {
				declaration.Value, changed = "normal", true
			}
		case "height":
			// Fixed-height links can overlap the next paragraph when translated
			// text wraps. Keep zero and percentage heights used by the sender.
			if link && translatedLinkHeight.MatchString(declaration.Value) {
				declaration.Value, changed = "auto", true
			}
		}
	}
	if !changed {
		return style
	}
	var result strings.Builder
	for _, declaration := range declarations {
		result.WriteString(declaration.String())
	}
	return result.String()
}

func setTranslatedMailAttribute(n *html.Node, key, value string) {
	for i, attr := range n.Attr {
		if attr.Key == key && attr.Namespace == "" {
			n.Attr[i].Val = value
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: value})
}

func shouldSkipHTMLTranslationElement(tag string) bool {
	switch strings.ToLower(tag) {
	case "script", "style", "code", "pre", "textarea":
		return true
	default:
		return false
	}
}

func containsTranslatableLetter(value string) bool {
	for _, r := range value {
		// 用 unicode 的字母类而不是 ASCII+CJK 白名单：以前俄语、希腊语、日文
		// 假名、韩文、阿拉伯语的整封邮件都被判成「没有可译内容」。
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func normalizeTranslateTarget(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "zh", "zh-cn", "zh-hans", "zh_cn":
		return "zh-CN"
	case "zh-tw", "zh-hant", "zh_hk", "zh-hk", "zh-mo":
		return "zh-TW"
	case "en", "en-us", "en-gb":
		return "en"
	default:
		return ""
	}
}

func truncateRunes(value string, max int) (string, bool) {
	if max <= 0 {
		return value, false
	}
	// 只扫描到预算后的第一个字符。未截断时保留原始字节，截断时沿用
	// 原先 []rune 转换对无效 UTF-8 的替换行为。
	prefix := clipRunes(value, max)
	if len(prefix) == len(value) {
		return value, false
	}
	if !utf8.ValidString(prefix) {
		return string([]rune(prefix)), true
	}
	return prefix, true
}

func parseGoogleTranslateResponse(raw any) (string, string) {
	root, _ := raw.([]any)
	if len(root) == 0 {
		return "", ""
	}
	sentences, _ := root[0].([]any)
	var b strings.Builder
	for _, item := range sentences {
		// A missing segment would silently join unrelated text and cache it.
		parts, ok := item.([]any)
		if !ok || len(parts) == 0 {
			return "", ""
		}
		text, ok := parts[0].(string)
		if !ok {
			return "", ""
		}
		// GTX may return line breaks as separate entries. A blank translation
		// is safe only when the corresponding source is itself a separator.
		if strings.TrimSpace(text) == "" {
			if len(parts) < 2 {
				return "", ""
			}
			original, ok := parts[1].(string)
			if !ok || strings.TrimSpace(original) != "" {
				return "", ""
			}
			text = original
		}
		b.WriteString(text)
	}
	source := ""
	if len(root) > 2 {
		if s, ok := root[2].(string); ok {
			source = s
		}
	}
	return b.String(), source
}
