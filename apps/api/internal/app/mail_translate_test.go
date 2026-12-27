package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseGoogleTranslateResponse(t *testing.T) {
	raw := []any{
		[]any{
			[]any{"你好", "Hello", nil, nil, float64(3)},
			[]any{"，世界", ", world", nil, nil, float64(3)},
		},
		nil,
		"en",
	}
	translated, source := parseGoogleTranslateResponse(raw)
	if translated != "你好，世界" {
		t.Fatalf("translated = %q", translated)
	}
	if source != "en" {
		t.Fatalf("source = %q", source)
	}
}

func TestParseChromeDictResponseMulti(t *testing.T) {
	raw := []any{
		[]any{"你好", "en"},
		[]any{"世界", "en"},
	}
	out, source, err := parseChromeDictResponse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[0] != "你好" || out[1] != "世界" {
		t.Fatalf("out = %#v", out)
	}
	if source != "en" {
		t.Fatalf("source = %q", source)
	}
}

func TestParseChromeDictResponseFlat(t *testing.T) {
	out, source, err := parseChromeDictResponse([]any{"你好", "en"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0] != "你好" || source != "en" {
		t.Fatalf("out = %#v source = %q", out, source)
	}
}

// overrideEndpoints 把三个上游指到测试服务器，测试结束自动还原。
func overrideEndpoints(t *testing.T, dict, gtx, mymemory string) {
	t.Helper()
	oldDict, oldGTX, oldMy := googleDictEndpoint, googleGTXEndpoint, myMemoryEndpoint
	oldClient := translateHTTPClient
	translateHTTPClient = &http.Client{}
	t.Cleanup(func() {
		googleDictEndpoint, googleGTXEndpoint, myMemoryEndpoint = oldDict, oldGTX, oldMy
		translateHTTPClient = oldClient
	})
	googleDictEndpoint, googleGTXEndpoint, myMemoryEndpoint = dict, gtx, mymemory
}

func TestTranslateTextsUsesBatchProvider(t *testing.T) {
	var hits int32
	dict := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if got := len(r.Form["q"]); got != 2 {
			t.Errorf("q 参数个数 = %d, want 2", got)
		}
		_ = json.NewEncoder(w).Encode([]any{
			[]any{"你好", "en"},
			[]any{"世界", "en"},
		})
	}))
	defer dict.Close()
	overrideEndpoints(t, dict.URL, "http://127.0.0.1:1/unused", "http://127.0.0.1:1/unused")

	app := &App{}
	out, source, _, err := app.translateTexts(context.Background(), []string{"Hello", "World"}, "zh-CN")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[0] != "你好" || out[1] != "世界" {
		t.Fatalf("out = %#v", out)
	}
	if source != "en" {
		t.Fatalf("source = %q", source)
	}

	// 第二次同样的文本应该全部命缓存，不再打上游
	if _, _, _, err := app.translateTexts(context.Background(), []string{"Hello", "World"}, "zh-CN"); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("上游请求次数 = %d, want 1（第二次应命中缓存）", got)
	}
}

func TestTranslateTextsFallsBackWhenDictBlocked(t *testing.T) {
	dict := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Sorry...", http.StatusTooManyRequests) // 云厂商 IP 上的真实表现
	}))
	defer dict.Close()
	gtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{
			[]any{[]any{"节点离线", "Node offline", nil, nil, float64(3)}},
			nil,
			"en",
		})
	}))
	defer gtx.Close()
	overrideEndpoints(t, dict.URL, gtx.URL, "http://127.0.0.1:1/unused")

	app := &App{}
	out, source, _, err := app.translateTexts(context.Background(), []string{"Node offline"}, "zh-CN")
	if err != nil {
		t.Fatalf("应该退化到 gtx 成功，却报错: %v", err)
	}
	if out[0] != "节点离线" || source != "en" {
		t.Fatalf("out = %#v source = %q", out, source)
	}
}

func TestTranslateTextsReportsWhenAllProvidersFail(t *testing.T) {
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusTooManyRequests)
	}))
	defer blocked.Close()
	overrideEndpoints(t, blocked.URL, blocked.URL, blocked.URL)

	app := &App{}
	if _, _, _, err := app.translateTexts(context.Background(), []string{"Brand new sentence " + t.Name()}, "zh-CN"); err == nil {
		t.Fatal("三个上游全挂时必须返回错误，否则前端会显示一段没翻译的原文")
	} else if !strings.Contains(err.Error(), "status 429") {
		t.Fatalf("错误里应带上上游状态码，实际: %v", err)
	}
}

func TestTruncateRunes(t *testing.T) {
	got, truncated := truncateRunes("你好world", 4)
	if got != "你好wo" || !truncated {
		t.Fatalf("truncateRunes() = %q, %v", got, truncated)
	}
	got, truncated = truncateRunes("你好", 4)
	if got != "你好" || truncated {
		t.Fatalf("truncateRunes() = %q, %v", got, truncated)
	}
}

func TestTranslateHTMLReadingLanguage(t *testing.T) {
	app := &App{policy: NewHTMLPolicy()}
	const source = "<div lang='ar' dir='rtl'><h2 lang='ar'>أخبار</h2><p dir='rtl' lang='ar'>صباح الخير<br>اليوم</p><p>123</p><p lang='ar'>مثال<code>literal</code></p><table dir='rtl'><tr><td>المدينة</td></tr></table></div>"
	for src, dst := range map[string]string{"أخبار": "News", "صباح الخير": "Good morning!", "اليوم": "Today", "مثال": "Example", "المدينة": "City"} {
		translateCachePut(translateProviderBuiltin, "en", src, dst)
	}
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, source, "en", 100)
	if err != nil {
		t.Fatal(err)
	}
	out := result.TranslatedHTML
	for _, want := range []string{
		`<div lang="ar" dir="rtl">`,
		`<h2 lang="en" dir="ltr">News</h2>`,
		`<p dir="ltr" lang="en">Good morning!<br/>Today</p>`,
		"<p>123</p>",
		`<p lang="ar">Example<code>literal</code></p>`,
		`<table dir="rtl">`,
		`<td lang="en">City</td>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
}

func TestTranslateHTMLPreservesPartialLanguageAndEscaping(t *testing.T) {
	app := &App{policy: NewHTMLPolicy()}
	const source = "<p lang='en'>First heading</p><p lang='en'>Some more<br>Extra text</p>"
	translateCachePut(translateProviderBuiltin, "zh-TW", "First heading", "標題 <img src=x>")
	translateCachePut(translateProviderBuiltin, "zh-TW", "Some more", "更多")
	translateCachePut(translateProviderBuiltin, "zh-TW", "Extra", "附加")
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, source, "zh-TW", len("First headingSome moreExtra"))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Truncated {
		t.Error("expected truncated HTML translation")
	}
	out := result.TranslatedHTML
	if !strings.Contains(out, `<p lang="zh-TW" dir="ltr">標題 &lt;img src=x&gt;</p>`) || !strings.Contains(out, `<p lang="en">更多<br/>附加 text</p>`) || strings.Contains(out, "<img") {
		t.Errorf("unexpected translated markup: %s", out)
	}
}

func TestTranslateMailContentUsesOneBody(t *testing.T) {
	const skipped = "<script>script</script><style>style</style><pre>pre</pre><code>code</code><textarea>textarea</textarea>"
	for _, tc := range []struct {
		name, text, html, wantInput string
		wantHTML                    bool
	}{
		{"multipart", "plain mirror", "<p>Hello</p><p> Hello </p>" + skipped, "Hello", true},
		{"HTML only", "", "<p>Hello</p>", "Hello", true},
		{"no translatable nodes", "Plain body", skipped + "<p>123</p>", "Plain body", false},
		{"text only", "A\nB", "", "A\nB", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTranslateCache(t)
			defer resetTranslateCache(t)
			defer translateAICooldownUntil.Store(translateAICooldownUntil.Swap(0))
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				var req translateAIChatRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 || req.Messages[1].Content != tc.wantInput {
					t.Errorf("unexpected request: %+v, %v", req, err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"译"}}]}

data: {"choices":[{"delta":{"content":"文"}}]}

data: [DONE]

`))
			}))
			defer srv.Close()
			overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
			app := &App{policy: NewHTMLPolicy()}
			app.setConfig(Config{TranslateProvider: translateProviderAI, TranslateAIBaseURL: srv.URL, TranslateAIKey: "test", TranslateAIModel: "hy-mt3"})
			w := httptest.NewRecorder()
			app.translateMailContent(w, httptest.NewRequest(http.MethodPost, "/", nil), tc.text, tc.html, "", "zh-CN")
			var result translateMailMessageResponse
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Provider != translateProviderAI || hits.Load() != 1 {
				t.Fatalf("status=%d, hits=%d, response=%s", w.Code, hits.Load(), w.Body)
			}
			if tc.wantHTML {
				if !strings.Contains(result.TranslatedHTML, "译文") || result.TranslatedText != htmlToPlainText(result.TranslatedHTML) {
					t.Fatalf("expected plain text from translated HTML, got %+v", result)
				}
			} else if result.TranslatedHTML != "" || result.TranslatedText != "译文" {
				t.Fatalf("expected plain text only, got %+v", result)
			}
		})
	}
}

func TestTranslateMailContentHTMLFailureDoesNotRetryPlainText(t *testing.T) {
	resetTranslateCache(t)
	defer translateAICooldownUntil.Store(translateAICooldownUntil.Swap(0))
	var aiHits, builtinHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat/completions" {
			aiHits.Add(1)
		} else {
			builtinHits.Add(1)
			if text := r.FormValue("q"); text != "HTML node" {
				t.Errorf("unexpected fallback input %q", text)
			}
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
	app := &App{}
	app.setConfig(Config{TranslateProvider: translateProviderAI, TranslateAIBaseURL: srv.URL, TranslateAIKey: "test", TranslateAIModel: "hy-mt3"})
	w := httptest.NewRecorder()
	app.translateMailContent(w, httptest.NewRequest(http.MethodPost, "/", nil), "plain mirror", "<p>HTML node</p>", "", "zh-CN")
	if w.Code != http.StatusBadGateway || aiHits.Load() != 1 || builtinHits.Load() != 3 || !translateAIInCooldown(app.now()) {
		t.Fatalf("status=%d, AI hits=%d, builtin hits=%d, cooldown=%v", w.Code, aiHits.Load(), builtinHits.Load(), translateAIInCooldown(app.now()))
	}
}
