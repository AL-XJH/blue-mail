package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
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
		`<td lang="en"><bdi dir="ltr">City</bdi></td>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
}

func TestTranslateHTMLInlineReadingLanguage(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	app := &App{policy: NewHTMLPolicy()}
	for src, dst := range map[string]string{"مرحبا": "Hello", "بكم": "there", "تفاصيل": "Details", "ثابت": "ثابت"} {
		translateCachePut(translateProviderBuiltin, "en", src, dst)
	}
	const source = `<div lang="ar" dir="rtl"><p>مرحبا <strong><em>بكم</em></strong>!<br><a href="https://example.test">تفاصيل</a></p>` +
		`<h2 dir="rtl"><b>تفاصيل</b></h2><p>مرحبا <i>ثابت</i></p><p><strong>بكم</strong><code>item</code></p>` +
		`<table dir="rtl"><tr><td><span>تفاصيل</span></td></tr></table></div>`
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, source, "en", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<div lang="ar" dir="rtl"><p lang="en" dir="ltr">Hello <strong lang="en"><em lang="en">there</em></strong>!<br/>`,
		`href="https://example.test"`, `>Details</a></p>`,
		`<h2 dir="ltr" lang="en"><b lang="en">Details</b></h2>`,
		`<p>Hello <i>ثابت</i></p>`, `<p><strong lang="en">there</strong><code>item</code></p>`,
		`<table dir="rtl">`, `<td lang="en"><bdi dir="ltr"><span lang="en">Details</span></bdi></td>`,
	} {
		if !strings.Contains(result.TranslatedHTML, want) {
			t.Errorf("missing %s in %s", want, result.TranslatedHTML)
		}
	}
}

func TestTranslateHTMLSemanticReadingDirection(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	app := &App{policy: NewHTMLPolicy()}
	for src, dst := range map[string]string{"اليوم": "Today", "خبر": "News", "ثابت": "ثابت"} {
		translateCachePut(translateProviderBuiltin, "en", src, dst)
	}
	const body = `<div lang="ar" dir="rtl"><blockquote><q><bdo dir="rtl">خبر</bdo></q></blockquote>` +
		`<table dir="rtl"><caption><time>اليوم</time></caption><tr><td><bdi dir="rtl">خبر</bdi></td></tr></table>` +
		`<dl><dt><dfn>خبر</dfn></dt><dd><ins>اليوم</ins></dd></dl><figcaption><cite>خبر</cite></figcaption>` +
		`<p><bdo dir="rtl">ثابت</bdo> <bdi dir="rtl">123</bdi></p>` +
		`<img src="cid:news" dir="rtl" alt="خبر"><img src="cid:logo" dir="rtl" alt="ثابت"></div>`
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, app.policy.Sanitize(body), "en", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<div lang="ar" dir="rtl">`,
		`<blockquote lang="en" dir="ltr"><q lang="en"><bdo dir="ltr" lang="en">News</bdo>`,
		`<table dir="rtl"><caption lang="en" dir="ltr"><time lang="en">Today</time></caption>`,
		`<td lang="en"><bdi dir="ltr" lang="en">News</bdi></td>`,
		`<dt lang="en" dir="ltr"><dfn lang="en">News</dfn></dt>`,
		`<dd lang="en" dir="ltr"><ins lang="en">Today</ins></dd>`,
		`<figcaption lang="en" dir="ltr"><cite lang="en">News</cite></figcaption>`,
		`<p><bdo dir="rtl">ثابت</bdo> <bdi dir="rtl">123</bdi></p>`,
		`src="cid:news" dir="ltr" alt="News" lang="en"`,
		`src="cid:logo" dir="rtl" alt="ثابت"`,
	} {
		if !strings.Contains(result.TranslatedHTML, want) {
			t.Errorf("missing %s in %s", want, result.TranslatedHTML)
		}
	}
}

func TestTranslateHTMLInlineBudgetPreservesDirection(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	app := &App{policy: NewHTMLPolicy()}
	translateCachePut(translateProviderBuiltin, "en", "مرحبا", "Hello")
	const source = `<p dir="rtl" lang="ar"><strong>مرحبا</strong> <span lang="en">بكم</span></p>`
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, source, "en", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Truncated || !strings.Contains(result.TranslatedHTML, `<p dir="rtl" lang="ar"><strong lang="en">Hello</strong> <span lang="en">بكم</span></p>`) {
		t.Fatalf("unexpected partial translation: %+v", result)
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
	if w.Code != http.StatusBadGateway || aiHits.Load() != 1 || builtinHits.Load() != 3 || !translateAIInCooldown(app.config().translateAIScope(), app.now()) {
		t.Fatalf("status=%d, AI hits=%d, builtin hits=%d, cooldown=%v", w.Code, aiHits.Load(), builtinHits.Load(), translateAIInCooldown(app.config().translateAIScope(), app.now()))
	}
}

func TestTranslateMailImageDescriptions(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if got := strings.Join(r.Form["q"], "|"); got != "Summary|Weekly chart" {
			t.Errorf("unexpected translation input %q", got)
		}
		_ = json.NewEncoder(w).Encode([]any{[]any{"总结", "en"}, []any{"每周图表", "en"}})
	}))
	defer srv.Close()
	overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
	app := &App{policy: NewHTMLPolicy()}
	source := app.policy.Sanitize(`<p>Summary</p><img src="cid:summary" alt="Summary"><img src="https://example.test/image" alt=" Weekly chart "><img src="cid:empty" alt=""><img src="cid:digits" alt="123">`)
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, source, "zh-CN", 100)
	if err != nil || result == nil || result.Truncated || hits.Load() != 1 {
		t.Fatalf("result=%+v err=%v calls=%d", result, err, hits.Load())
	}
	for _, want := range []string{`src="cid:summary"`, `alt="总结"`, `src="https://example.test/image"`, `alt=" 每周图表 "`, `alt="123"`} {
		if !strings.Contains(result.TranslatedHTML, want) {
			t.Errorf("missing %s in %s", want, result.TranslatedHTML)
		}
	}
	if strings.Count(result.TranslatedText, "总结") != 2 || !strings.Contains(result.TranslatedText, "每周图表") {
		t.Errorf("plain=%q", result.TranslatedText)
	}
}

func TestTranslateImageOnlyMailBudgetAndSanitization(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	app := &App{policy: NewHTMLPolicy()}
	translateCachePut(translateProviderBuiltin, "en", "今日", "Today")
	translateCachePut(translateProviderBuiltin, "en", "促销", `bad" onerror="bad`)
	for _, tc := range []struct {
		source    string
		budget    int
		want      string
		truncated bool
	}{
		{"今日", 2, "Today", false},
		{"今日新闻", 2, "Today新闻", true},
		{"促销", 2, "促销", false},
	} {
		source := `<img src="cid:notice" alt="` + tc.source + `">`
		result, err := app.translateHTMLTextNodes(t.Context(), app.policy, source, "en", tc.budget)
		if err != nil || result == nil || result.Truncated != tc.truncated || result.TranslatedText != tc.want || !strings.Contains(result.TranslatedHTML, `alt="`+tc.want+`"`) || strings.Contains(result.TranslatedHTML, "onerror") {
			t.Errorf("source=%s result=%+v err=%v", source, result, err)
		}
	}
}

func TestTranslateFallbackRejectsProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		ok           bool
	}{
		{"number error", "429", false}, {"string error", `"403"`, false}, {"malformed", "true", false},
		{"number success", "200", true}, {"string success", `"200"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTranslateCache(t)
			defer resetTranslateCache(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/dict":
					w.WriteHeader(http.StatusTooManyRequests)
				case "/gtx":
					_, _ = w.Write([]byte(`[[["incomplete"],null,["text"]],null,"en"]`))
				case "/memory":
					_, _ = w.Write([]byte(`{"responseData":{"translatedText":"fallback"},"responseStatus":` + tc.status + `}`))
				}
			}))
			defer srv.Close()
			overrideEndpoints(t, srv.URL+"/dict", srv.URL+"/gtx", srv.URL+"/memory")
			app := &App{}
			out, _, _, err := app.translateTexts(t.Context(), []string{"source"}, "en")
			cached, found := translateCacheGet(translateProviderBuiltin, "en", "source")
			if tc.ok {
				if err != nil || out[0] != "fallback" || cached != "fallback" {
					t.Errorf("out=%q cached=%q err=%v", out, cached, err)
				}
			} else if err == nil || found || out[0] != "source" {
				t.Errorf("bad response accepted: out=%q found=%v err=%v", out, found, err)
			}
		})
	}
}

func TestTranslateKeepsCachedNodesDuringOutage(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer srv.Close()
	overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
	translateCachePut(translateProviderBuiltin, "en", "缓存", "cached")
	app := &App{}
	out, _, _, err := app.translateTexts(t.Context(), []string{"缓存", " missing ", "缓存"}, "en")
	if err != nil || strings.Join(out, "|") != "cached| missing |cached" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if _, ok := translateCacheGet(translateProviderBuiltin, "en", "missing"); ok {
		t.Error("failed node cached")
	}
}

func TestTranslateGTXMissingSentence(t *testing.T) {
	for _, tc := range []struct {
		name, middle, original, want string
		fallback                     bool
	}{
		{"missing", "", "重要", "complete", true},
		{"whitespace", "  ", "重要", "complete", true},
		{"separator", "\n", "\n", "First\nLast", false},
		{"omitted separator", "", "\n", "First\nLast", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTranslateCache(t)
			defer resetTranslateCache(t)
			var fallback atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/dict":
					w.WriteHeader(http.StatusTooManyRequests)
				case "/gtx":
					_ = json.NewEncoder(w).Encode([]any{[][]string{{"First", "首"}, {tc.middle, tc.original}, {"Last", "尾"}}, nil, "zh"})
				case "/memory":
					fallback.Store(true)
					_, _ = w.Write([]byte(`{"responseData":{"translatedText":"complete"},"responseStatus":200}`))
				}
			}))
			defer srv.Close()
			overrideEndpoints(t, srv.URL+"/dict", srv.URL+"/gtx", srv.URL+"/memory")
			input := "首" + tc.original + "尾"
			out, _, _, err := (&App{}).translateTexts(t.Context(), []string{input}, "en")
			cached, _ := translateCacheGet(translateProviderBuiltin, "en", input)
			if err != nil || out[0] != tc.want || cached != tc.want || fallback.Load() != tc.fallback {
				t.Fatalf("out=%q cached=%q fallback=%v err=%v", out, cached, fallback.Load(), err)
			}
		})
	}
}

func TestTranslateGTXContinuesAfterSegmentRejection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		gtxCalls    int32
		memoryCalls int32
	}{
		{"oversized segment", http.StatusRequestEntityTooLarge, 2, 1},
		{"service outage", http.StatusServiceUnavailable, 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTranslateCache(t)
			t.Cleanup(func() { resetTranslateCache(t) })
			var gtx, memory atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.FormValue("q")
				switch r.URL.Path {
				case "/dict":
					w.WriteHeader(http.StatusTooManyRequests)
				case "/gtx":
					gtx.Add(1)
					if q == "first segment" || tc.status == http.StatusServiceUnavailable {
						w.WriteHeader(tc.status)
						return
					}
					if q != "second segment" {
						t.Errorf("unexpected GTX input %q", q)
					}
					_, _ = w.Write([]byte(`[[["second translation"]],null,"en"]`))
				case "/memory":
					memory.Add(1)
					if q != "first segment" && tc.status != http.StatusServiceUnavailable {
						t.Errorf("translated segment sent to fallback: %q", q)
					}
					if q == "first segment" {
						_, _ = w.Write([]byte(`{"responseData":{"translatedText":"first translation"},"responseStatus":200}`))
						return
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}))
			defer srv.Close()
			overrideEndpoints(t, srv.URL+"/dict", srv.URL+"/gtx", srv.URL+"/memory")
			app := &App{}
			want := "first translation|second translation"
			if tc.status == http.StatusServiceUnavailable {
				want = "first translation|second segment"
			}
			out, _, _, err := app.translateTexts(t.Context(), []string{"first segment", "second segment"}, "zh-CN")
			if err != nil || strings.Join(out, "|") != want || gtx.Load() != tc.gtxCalls || memory.Load() != tc.memoryCalls {
				t.Fatalf("out=%q err=%v GTX=%d MyMemory=%d", out, err, gtx.Load(), memory.Load())
			}
		})
	}
}

func TestMyMemoryNetworkErrorOmitsMailText(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
	_, err := myMemoryTranslate(t.Context(), "synthetic-test-sentence", "en")
	if err == nil || strings.Contains(err.Error(), "synthetic-test-sentence") {
		t.Error("network error must omit the query string")
	}
}

func TestTranslateLongBuiltinParagraphs(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	first := strings.Repeat("内", translateBatchRunes-3)
	last := strings.Repeat("容", 50)
	paragraph := first + " \r\n\t" + last
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			return
		}
		var pairs [][]string
		total := 0
		for _, q := range r.PostForm["q"] {
			total += utf8.RuneCountInString(q)
			value := map[string]string{first: "First", last: "Last", "标题": "Title"}[q]
			if value == "" || total > translateBatchRunes {
				t.Errorf("unexpected batch size=%d segment=%d", total, len(q))
				w.WriteHeader(413)
				return
			}
			pairs = append(pairs, []string{value, "zh"})
		}
		_ = json.NewEncoder(w).Encode(pairs)
	}))
	defer srv.Close()
	overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
	app := &App{}
	want := "First \r\n\tLast"
	for range 2 {
		out, _, _, err := app.translateTexts(t.Context(), []string{"标题", paragraph, paragraph}, "en")
		if err != nil || out[0] != "Title" || out[1] != want || out[2] != want || requests.Load() != 2 {
			t.Fatalf("requests=%d lengths=%d,%d,%d err=%v", requests.Load(), len(out[0]), len(out[1]), len(out[2]), err)
		}
	}
}

func TestTranslateLongNodeFallbackIsAtomic(t *testing.T) {
	for _, recoverTail := range []bool{false, true} {
		resetTranslateCache(t)
		defer resetTranslateCache(t)
		first := strings.Repeat("中", translateBatchRunes)
		tail := strings.Repeat("文", translateMyMemoryMax+1)
		var dict, gtx atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.FormValue("q")
			switch r.URL.Path {
			case "/dict":
				dict.Add(1)
				if q == first {
					_, _ = w.Write([]byte("[\"First\",\"zh\"]"))
					return
				}
			case "/gtx":
				gtx.Add(1)
				if q != tail {
					t.Errorf("fallback segment length=%d", len(q))
				}
				if recoverTail {
					_, _ = w.Write([]byte("[[[\"Last\"]],null,\"zh\"]"))
					return
				}
			default:
				t.Error("oversized segment sent to short-text provider")
			}
			w.WriteHeader(503)
		}))
		overrideEndpoints(t, srv.URL+"/dict", srv.URL+"/gtx", srv.URL+"/memory")
		app := &App{policy: NewHTMLPolicy()}
		body := "<p>" + first + tail + "</p>"
		result, err := app.translateHTMLTextNodes(t.Context(), app.policy, body, "en", 8000)
		srv.Close()
		cached, hit := translateCacheGet(translateProviderBuiltin, "en", first+tail)
		if dict.Load() != 2 || gtx.Load() != 1 {
			t.Fatalf("dict=%d gtx=%d", dict.Load(), gtx.Load())
		}
		if recoverTail {
			if err != nil || result == nil || result.TranslatedText != "FirstLast" || result.Truncated || cached != "FirstLast" {
				t.Errorf("incomplete translation, cached=%v err=%v", hit, err)
			}
		} else if err == nil || result != nil || hit {
			t.Error("accepted partial paragraph")
		}
	}
}

func TestTranslateHTMLInlineDirectionAndLegacyLayout(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	app := &App{policy: NewHTMLPolicy()}
	for src, dst := range map[string]string{"عنوان": "Heading!", "المزيد": "More...", "ثابت": "ثابت"} {
		translateCachePut(translateProviderBuiltin, "en", src, dst)
	}
	const source = `<body lang="ar" dir="rtl"><center><font dir="rtl" color="#112233">عنوان</font></center>` +
		`<article><span dir="rtl">عنوان</span><wbr><a dir="rtl" href="https://example.test/">المزيد</a></article>` +
		`<section><strike>عنوان</strike></section><aside>المزيد</aside><details><summary>عنوان</summary></details>` +
		`<p dir="rtl"><span dir="rtl">عنوان <strong>ثابت</strong></span></p>` +
		`<table dir="rtl"><tr><td dir="rtl">عنوان</td></tr></table></body>`
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, app.policy.Sanitize(source), "en", 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<body lang="ar" dir="rtl">`, `<center lang="en" dir="ltr"><font color="#112233" dir="ltr" lang="en">Heading!`,
		`<article lang="en" dir="ltr"><span dir="ltr" lang="en">Heading!</span><wbr/><a dir="ltr"`,
		`href="https://example.test/"`, `>More...</a>`, `<section lang="en" dir="ltr"><strike lang="en">Heading!</strike>`,
		`<aside lang="en" dir="ltr">More...</aside>`, `<summary lang="en" dir="ltr">Heading!</summary>`,
		`<p dir="rtl"><span dir="rtl">Heading! <strong>ثابت</strong></span></p>`,
		`<table dir="rtl"><tbody><tr><td dir="rtl" lang="en"><bdi dir="ltr">Heading!</bdi></td>`,
	} {
		if !strings.Contains(result.TranslatedHTML, want) {
			t.Fatalf("missing %s in %s", want, result.TranslatedHTML)
		}
	}
}

func TestTranslateHTMLWrapsCompleteLabels(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	app := &App{policy: NewHTMLPolicy()}
	const label = "View the full delivery schedule for your upcoming order"
	translateCachePut(translateProviderBuiltin, "en", "详情", label)
	translateCachePut(translateProviderBuiltin, "en", "原文", "原文")
	const source = `<p style="white-space:nowrap;line-height:1.6">详情</p>` +
		`<table dir="rtl"><tr><th style="white-space: nowrap"><strong>详情</strong></th></tr></table>` +
		`<a href="https://example.test/" style="display:inline-block;white-space:NOWRAP;color:white;padding:6px 12px">详情</a>` +
		`<p style="white-space:nowrap">详情 <i>原文</i></p><pre style="white-space:pre">详情</pre>` +
		`<p style="white-space:pre-wrap">详情</p><p style="white-space:nowrap">详情后缀</p>`
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, app.policy.Sanitize(source), "en", 14)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`white-space: normal; line-height: 1.6`, `<table dir="rtl">`, `<th style="white-space: normal" lang="en"><bdi dir="ltr"><strong`,
		`href="https://example.test/"`, `display: inline-block; white-space: normal; color: white; padding: 6px 12px`,
		`<p style="white-space: nowrap">` + label + ` <i>原文</i>`, `<pre style="white-space: pre">详情</pre>`,
		`<p style="white-space: pre-wrap"`, `<p style="white-space: nowrap">` + label + `后缀</p>`,
	} {
		if !strings.Contains(result.TranslatedHTML, want) {
			t.Errorf("missing %s in %s", want, result.TranslatedHTML)
		}
	}
	if !result.Truncated || strings.Count(result.TranslatedText, label) != 6 {
		t.Fatalf("unexpected translation: %+v", result)
	}
}

func TestTranslateHTMLIsolatesLTRTextInRTLListsAndCells(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	app := &App{policy: NewHTMLPolicy()}
	translateCachePut(translateProviderBuiltin, "en", "خبر", "News!")
	translateCachePut(translateProviderBuiltin, "en", "ثابت", "ثابت")
	const source = `<div dir="rtl" lang="ar"><ol dir="rtl"><li>خبر</li><li>خبر <i>ثابت</i></li></ol>` +
		`<table dir="rtl"><tr><th>خبر</th><td dir="rtl" align="right"><strong>خبر</strong></td><td dir="ltr">خبر</td></tr></table></div>`
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, app.policy.Sanitize(source), "en", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<ol dir="rtl"><li lang="en"><bdi dir="ltr">News!</bdi></li><li>News! <i>ثابت</i></li></ol>`,
		`<table dir="rtl"><tbody><tr><th lang="en"><bdi dir="ltr">News!</bdi></th><td dir="rtl" align="right" lang="en"><bdi dir="ltr"><strong lang="en">News!</strong></bdi></td><td dir="ltr" lang="en">News!</td></tr></tbody></table>`,
	} {
		if !strings.Contains(result.TranslatedHTML, want) {
			t.Errorf("missing %s in %s", want, result.TranslatedHTML)
		}
	}
	if want := `1. News!
2. News! ثابت

News! News! News!`; result.TranslatedText != want {
		t.Errorf("translated text = %q, want %q", result.TranslatedText, want)
	}
}

func TestTranslateHTMLLetsFixedHeightLinksGrow(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	app := &App{policy: NewHTMLPolicy()}
	const label = "View the full delivery schedule for your upcoming order and update your delivery preferences"
	translateCachePut(translateProviderBuiltin, "en", "详情", label)
	translateCachePut(translateProviderBuiltin, "en", "原文", "原文")
	const source = `<a href="https://example.test/" style="display:block;width:180px;height:24px;min-height:24px;line-height:20px;white-space:nowrap">详情</a>` +
		`<div>123</div><a href="https://example.test/" style="display:block;height:24px;white-space:nowrap">详情 <i>原文</i></a>` +
		`<a href="https://example.test/" style="display:block;height:24px;white-space:nowrap;font-family:'Arial'">详情</a>`
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, app.policy.Sanitize(source), "en", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`display: block; width: 180px; height: auto; line-height: 20px; white-space: normal`,
		`>` + label + `</a><div>123</div>`,
		`display: block; height: 24px; white-space: nowrap`,
		`display: block; height: auto; white-space: normal; font-family: &#39;Arial&#39;`,
	} {
		if !strings.Contains(result.TranslatedHTML, want) {
			t.Errorf("missing %s in %s", want, result.TranslatedHTML)
		}
	}
}

func TestTranslateHTMLPreservesNamesAndAddresses(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if got := strings.Join(r.Form["q"], "|"); got != "Contact|Details|Open" {
			t.Errorf("unexpected provider input %q", got)
		}
		var rows [][]string
		for _, input := range r.Form["q"] {
			rows = append(rows, []string{"译" + input, "en"})
		}
		_ = json.NewEncoder(w).Encode(rows)
	}))
	defer srv.Close()
	overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
	app := &App{policy: NewHTMLPolicy()}
	const link = "https://example.test/order?ref=AB42"
	raw := "From: shop@example.test\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" +
		`<p lang="en">Contact <span class="brand notranslate logo"><strong>Blue Mail</strong><img alt="Blue Logo" src="cid:logo"></span></p>` +
		`<p>user+list@example.test</p><a href="` + link + `">` + link + `</a><div class="notranslated">Details</div><a href="` + link + `">Open</a>`
	msg, _, err := app.parseMaildirMessage([]byte(raw), "reader@example.test")
	if err != nil {
		t.Fatal(err)
	}
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, msg.BodyHTML, "zh-CN", len("ContactDetailsOpen"))
	if err != nil || result == nil || result.Truncated || hits.Load() != 1 {
		t.Fatalf("result=%+v err=%v hits=%d", result, err, hits.Load())
	}
	for _, want := range []string{`<p lang="en">译Contact`, `<strong>Blue Mail</strong>`, `alt="Blue Logo"`, "user+list@example.test", ">" + link + "</a>", "译Details", "译Open"} {
		if !strings.Contains(result.TranslatedHTML, want) {
			t.Errorf("missing %q in %s", want, result.TranslatedHTML)
		}
	}
}

func TestTranslateMailProtectedOnlySkipsFallback(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode([]any{[]any{"译文", "en"}})
	}))
	defer srv.Close()
	overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
	app := &App{policy: NewHTMLPolicy()}
	for _, text := range []string{"User@Example.TEST", "HTTPS://example.test/report"} {
		w := httptest.NewRecorder()
		app.translateMailContent(w, httptest.NewRequest(http.MethodPost, "/", nil), text, "", "", "zh-CN")
		if w.Code != http.StatusBadRequest || hits.Load() != 0 {
			t.Errorf("plain address status=%d requests=%d", w.Code, hits.Load())
		}
	}
	for _, rich := range []string{`<p class="notranslate">Blue Mail</p>`, `<p translate="no">Order AB42</p>`, `<img class="notranslate" src="cid:logo" alt="Blue Logo">`, `<p>https://example.test/only</p>`, "<p>user@example.test</p>"} {
		for _, text := range []string{"", mailHTMLText(rich, false)} {
			w := httptest.NewRecorder()
			app.translateMailContent(w, httptest.NewRequest(http.MethodPost, "/", nil), text, rich, "fallback", "zh-CN")
			if w.Code != http.StatusBadRequest || hits.Load() != 0 {
				t.Errorf("html=%q status=%d requests=%d", rich, w.Code, hits.Load())
			}
		}
	}
}

func TestTranslateHTMLNestedOptIn(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	translateCachePut(translateProviderBuiltin, "en", "查看", "View")
	translateCachePut(translateProviderBuiltin, "en", "更多", "More")
	app := &App{policy: NewHTMLPolicy()}
	const source = `<p translate="NO">品牌<span translate="yes">查看</span>系列</p><p>更多</p>`
	result, err := app.translateHTMLTextNodes(t.Context(), app.policy, source, "en", 4)
	if err != nil || result == nil || result.Truncated || result.TranslatedText != "品牌View系列\n\nMore" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestTranslateRejectsIncompleteBuiltinResponses(t *testing.T) {
	for _, tc := range []struct {
		name, source, tail string
		wantFailure        bool
	}{
		{"second JSON value", "dict", "\n{}", false},
		{"invalid UTF-8", "gtx", "", false},
		{"short HTTP body", "memory", "", true},
		{"over response limit", "memory", strings.Repeat(" ", 2<<20), true},
		{"trailing whitespace", "memory", "\r\n ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTranslateCache(t)
			defer resetTranslateCache(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/dict":
					if tc.source == "dict" {
						_, _ = w.Write([]byte("[[\"incomplete\",\"en\"]]" + tc.tail))
						return
					}
				case "/gtx":
					if tc.source == "gtx" {
						_, _ = w.Write([]byte("[[[\"broken\xff\",\"source\"]],null,\"en\"]"))
						return
					}
				case "/memory":
					tail := ""
					if tc.source == "memory" {
						tail = tc.tail
						if tail == "" {
							w.Header().Set("Content-Length", "500")
						}
					}
					_, _ = w.Write([]byte("{\"responseData\":{\"translatedText\":\"complete\"}}" + tail))
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer server.Close()
			overrideEndpoints(t, server.URL+"/dict", server.URL+"/gtx", server.URL+"/memory")
			out, _, _, err := (&App{}).translateTexts(t.Context(), []string{"source"}, "en")
			cached, found := translateCacheGet(translateProviderBuiltin, "en", "source")
			if tc.wantFailure {
				if err == nil || found || out[0] != "source" {
					t.Fatalf("incomplete response accepted: out=%q cached=%t err=%v", out, found, err)
				}
			} else if err != nil || out[0] != "complete" || cached != "complete" {
				t.Fatalf("out=%q cache=%q err=%v", out, cached, err)
			}
		})
	}
}

func TestTranslateHTMLRepeatedStyleSeparatesLinks(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	a := &App{policy: NewHTMLPolicy()}
	translateCachePut(translateProviderBuiltin, "en", "详情", "Details")
	const style = ` style="height:24px;white-space:nowrap"`
	const link = `<a href="https://example.test/"` + style + `>详情</a>`
	const span = `<span` + style + `>详情</span>`
	for _, src := range []string{link + span + link, span + link + span} {
		result, err := a.translateHTMLTextNodes(t.Context(), a.policy, a.policy.Sanitize(src), "en", 100)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(result.TranslatedHTML, "height: auto; white-space: normal") != strings.Count(src, "<a ") || strings.Count(result.TranslatedHTML, "height: 24px; white-space: normal") != strings.Count(src, "<span ") {
			t.Fatal(result.TranslatedHTML)
		}
	}
}

func TestTranslateHTMLExpandsTextBlocks(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	a := &App{policy: NewHTMLPolicy()}
	const title = "View the full delivery schedule for your upcoming order"
	translateCachePut(translateProviderBuiltin, "en", "详情", title)
	translateCachePut(translateProviderBuiltin, "en", "原文", "原文")
	const fixed = ` style="height:24px;line-height:20px;white-space:nowrap"`
	const label = ` style="height:24px;display:inline-block;line-height:20px"`
	for _, src := range []string{
		`<h2` + fixed + `><strong>详情</strong></h2><span` + fixed + `>详情</span>`,
		`<span` + fixed + `>详情</span><p` + fixed + `>详情</p>`,
		`<a href="https://example.test/"><span` + label + `>详情</span></a><table><tr><td` + label + `>详情</td></tr></table>`,
	} {
		r, err := a.translateHTMLTextNodes(t.Context(), a.policy, a.policy.Sanitize(src), "en", 100)
		if err != nil {
			t.Fatal(err)
		}
		clean := a.policy.Sanitize(r.TranslatedHTML)
		if strings.Count(clean, "height: auto") != 1 || strings.Count(clean, "height: 24px") != 1 ||
			strings.Count(clean, "line-height: 20px") != 2 || strings.Count(r.TranslatedText, title) != 2 ||
			strings.Contains(clean, `<span style="height: auto; line-height`) || strings.Contains(clean, `<td style="height: auto`) {
			t.Errorf("unexpected translated block sizing: %s", clean)
		}
	}
	const preserved = `<h3 style="height:0px">详情</h3><h4 style="height:100%">详情</h4><h2 style="height:25px">详情 <i>原文</i></h2><p style="height:26px">详情后缀</p>`
	r, err := a.translateHTMLTextNodes(t.Context(), a.policy, a.policy.Sanitize(preserved), "en", 10)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Truncated || strings.Contains(r.TranslatedHTML, "height: auto") ||
		!strings.Contains(r.TranslatedHTML, "height: 25px") || !strings.Contains(r.TranslatedHTML, "height: 26px") {
		t.Errorf("mixed text resized: %s", r.TranslatedHTML)
	}
}
