package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
)

func translateRequest(a *App, user *User, account, id string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/translate", strings.NewReader(`{"targetLanguage":"zh-CN"}`))
	req = req.WithContext(context.WithValue(req.Context(), userContextKey, user))
	rec := httptest.NewRecorder()
	if account == "" {
		a.handleTranslateMailMessage(rec, withChiParam(req, "id", id))
	} else {
		req = withChiParam(req, "id", account)
		chi.RouteContext(req.Context()).URLParams.Add("remoteId", id)
		a.handleTranslateExternalIMAPMessage(rec, req)
	}
	return rec
}

func prepareTranslation(tb testing.TB, a *App) {
	tb.Helper()
	a.updateConfig(func(c *Config) { c.MailTranslateEnabled = true; c.TranslateProvider = translateProviderBuiltin })
	if _, err := a.db.Exec("UPDATE messages SET body_text='translation fixture',body_html='' "); err != nil {
		tb.Fatal(err)
	}
	translateCachePut(translateProviderBuiltin, "zh-CN", "translation fixture", "译文")
}

func BenchmarkTranslateLocalMail(b *testing.B) {
	a, _, _ := seedSharedLabels(b)
	prepareTranslation(b, a)
	owner := benchUser(b, a)
	queries := countMailQueries(b, a)
	for _, user := range []*User{owner, {ID: "guest"}} {
		name := "owner"
		if user.ID == "guest" {
			name = "shared"
		}
		b.Run(name, func(b *testing.B) {
			queries.Store(0)
			for b.Loop() {
				if rec := translateRequest(a, user, "", "bench-msg-0"); rec.Code != 200 {
					b.Fatalf("status=%d", rec.Code)
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestTranslateLocalMailScopeAndQueryCount(t *testing.T) {
	a, _, _ := seedSharedLabels(t)
	prepareTranslation(t, a)
	guest := &User{ID: "guest"}
	owner := benchUser(t, a)
	queries := countMailQueries(t, a)
	if rec := translateRequest(a, owner, "", "bench-msg-0"); rec.Code != 200 || queries.Load() != 2 || !strings.Contains(rec.Body.String(), "译文") {
		t.Fatalf("owner translation status=%d queries=%d", rec.Code, queries.Load())
	}
	queries.Store(0)
	rec := translateRequest(a, guest, "", "bench-msg-0")
	var response translateMailMessageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != 200 || response.TranslatedText != "译文" {
		t.Fatalf("status=%d err=%v", rec.Code, err)
	}
	if n := queries.Load(); n != 2 {
		t.Errorf("shared translation used %d queries, want 2", n)
	}
	if _, err := a.db.Exec("DELETE FROM mailbox_share_labels WHERE share_id='shared'"); err != nil {
		t.Fatal(err)
	}
	if rec := translateRequest(a, guest, "", "bench-msg-0"); rec.Code != 404 {
		t.Errorf("hidden message status=%d", rec.Code)
	}
}

func TestTranslateImportedMailScopeAndQueryCount(t *testing.T) {
	a, first, second, mb := seedMixedThread(t)
	prepareTranslation(t, a)
	owner := &User{ID: mb.UserID}
	queries := countMailQueries(t, a)
	for _, tc := range []struct {
		account, id string
		status      int
	}{
		{first, "mail_one", 200}, {second, "mail_one", 404}, {first, "mail_local", 404}, {"", "mail_one", 404},
	} {
		queries.Store(0)
		rec := translateRequest(a, owner, tc.account, tc.id)
		if rec.Code != tc.status {
			t.Fatalf("account=%s id=%s status=%d", tc.account, tc.id, rec.Code)
		}
		if tc.status == 200 && (!strings.Contains(rec.Body.String(), "译文") || queries.Load() > 2) {
			t.Errorf("imported translation used %d queries, want translated body in <=2", queries.Load())
		}
	}
}

func TestTranslateStoredMailReadErrors(t *testing.T) {
	a, account, _, mb := seedMixedThread(t)
	stopTestWorkers(a)
	prepareTranslation(t, a)
	owner := &User{ID: mb.UserID}
	check := func(t *testing.T, user *User, account, id string, status int, message string) {
		t.Helper()
		rec := translateRequest(a, user, account, id)
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != status || body["error"] != message {
			t.Errorf("translation of %s returned %d %q, want %d %q (decode error: %v)", id, rec.Code, rec.Body.String(), status, message, err)
		}
	}
	t.Run("missing or inaccessible", func(t *testing.T) {
		check(t, owner, "", "no-such-message", http.StatusNotFound, "message not found")
		check(t, &User{ID: "other-user"}, "", "mail_local", http.StatusNotFound, "message not found")
		check(t, owner, account, "mail_local", http.StatusNotFound, "message not found")
	})
	if _, err := a.db.Exec("ALTER TABLE external_imap_messages RENAME TO unavailable_imap_messages"); err != nil {
		t.Fatal(err)
	}
	t.Run("stored body query fails", func(t *testing.T) {
		check(t, owner, "", "mail_local", http.StatusInternalServerError, "failed to load message")
		check(t, owner, account, "mail_one", http.StatusInternalServerError, "failed to load message")
	})
	if _, err := a.db.Exec("ALTER TABLE messages RENAME TO unavailable_messages"); err != nil {
		t.Fatal(err)
	}
	t.Run("local access query fails", func(t *testing.T) {
		check(t, owner, "", "mail_local", http.StatusInternalServerError, "failed to load message")
	})
}

func TestTranslateRepeatedNodesAndFailedBatch(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(fmt.Sprintf("fallback=%t", fallback), func(t *testing.T) {
			resetTranslateCache(t)
			defer resetTranslateCache(t)
			var batches, singles atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil {
					t.Error(err)
					return
				}
				if r.URL.Path == "/dict" {
					n := batches.Add(1)
					if fallback && n == 2 {
						http.Error(w, "busy", http.StatusTooManyRequests)
						return
					}
					var values [][]string
					for _, v := range r.Form["q"] {
						values = append(values, []string{"dict-" + v, "en"})
					}
					_ = json.NewEncoder(w).Encode(values)
					return
				}
				singles.Add(1)
				_ = json.NewEncoder(w).Encode([]any{[]any{[]any{"gtx-" + r.Form.Get("q")}}, nil, "en"})
			}))
			defer srv.Close()
			overrideEndpoints(t, srv.URL+"/dict", srv.URL+"/gtx", srv.URL+"/memory")
			var texts, want []string
			for i := 0; i < translateBatchTexts+1; i++ {
				v := fmt.Sprintf("node-%d", i)
				prefix := "dict-"
				if fallback && i == translateBatchTexts {
					prefix = "gtx-"
				}
				for range 5 {
					texts = append(texts, " "+v+" ", v)
					want = append(want, prefix+v, prefix+v)
				}
			}
			app := &App{}
			for range 2 {
				out, _, _, err := app.translateTexts(context.Background(), texts, "zh-CN")
				if err != nil || !slices.Equal(out, want) {
					t.Errorf("translations out of order or incomplete, err=%v", err)
				}
			}
			expected := int32(0)
			if fallback {
				expected = 1
			}
			if batches.Load() != 2 || singles.Load() != expected {
				t.Errorf("dict=%d gtx=%d, want 2 and %d", batches.Load(), singles.Load(), expected)
			}
		})
	}
}

func BenchmarkTruncateTranslationBody(b *testing.B) {
	for _, tc := range []struct{ name, text string }{
		{"large", strings.Repeat("📝消息AB", 1<<18)},
		{"within-limit", strings.Repeat("消息", 4000)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				out, cut := truncateRunes(tc.text, 8000)
				if cut != (tc.name == "large") || len(out) == 0 {
					b.Fatal("wrong truncation")
				}
			}
		})
	}
}

func TestTruncateRunesBoundaries(t *testing.T) {
	for _, tc := range []struct {
		value string
		limit int
		want  string
		cut   bool
	}{
		{"a📝尾", 2, "a📝", true}, {"📝尾", 2, "📝尾", false}, {"unlimited", 0, "unlimited", false}, {"unlimited", -1, "unlimited", false},
		{"\xff\xffa", 2, "\ufffd\ufffd", true}, {"\xff\xff", 2, "\xff\xff", false},
	} {
		if got, cut := truncateRunes(tc.value, tc.limit); got != tc.want || cut != tc.cut {
			t.Errorf("%q limit %d got %q cut=%v", tc.value, tc.limit, got, cut)
		}
	}
}

func TestTranslateHTMLBudgetKeepsSuffix(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	translateCachePut(translateProviderBuiltin, "en", "你好", "Hello")
	app := &App{}
	for _, tc := range []struct {
		html string
		cut  bool
	}{
		{"<p>你好</p><code>ignored</code><p>123</p>", false},
		{"<p>你好</p><p>late</p>", true},
		{"<div><p>你好late</p></div><div>after</div>", true},
	} {
		result, err := app.translateHTMLTextNodes(t.Context(), nil, tc.html, "en", 2)
		if err != nil || result == nil || result.Truncated != tc.cut || !strings.Contains(result.TranslatedHTML, "Hello") || tc.cut && !strings.Contains(result.TranslatedHTML, "late") {
			t.Errorf("html=%q result=%+v err=%v", tc.html, result, err)
		}
	}
}

func TestTranslateAcrossCacheCapacity(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	for i := 0; i < translateCacheSize-1; i++ {
		translateCachePut(translateProviderBuiltin, "en", fmt.Sprintf("prior-%d", i), "old")
	}
	var requests, nodes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			return
		}
		var out [][]string
		for _, v := range r.PostForm["q"] {
			nodes.Add(1)
			out = append(out, []string{"translated-" + v, "zh"})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	overrideEndpoints(t, srv.URL, srv.URL, srv.URL)
	app := &App{}
	for range 2 {
		out, _, _, err := app.translateTexts(t.Context(), []string{"标题", "段落", "标题"}, "en")
		if err != nil || !slices.Equal(out, []string{"translated-标题", "translated-段落", "translated-标题"}) {
			t.Fatalf("out=%q err=%v", out, err)
		}
	}
	if requests.Load() != 1 || nodes.Load() != 2 {
		t.Fatalf("upstream requests=%d nodes=%d, want 1 and 2", requests.Load(), nodes.Load())
	}
	if _, ok := translateCacheGet(translateProviderBuiltin, "en", "prior-0"); ok {
		t.Error("oldest entry was not evicted")
	}
	if _, ok := translateCacheGet(translateProviderBuiltin, "en", "prior-1"); !ok {
		t.Error("unrelated entry was evicted")
	}
}

func BenchmarkTranslateCacheRotation(b *testing.B) {
	texts := make([]string, translateCacheSize+1)
	for i := range texts {
		texts[i] = fmt.Sprintf("mail node %d", i)
	}
	i := 0
	b.ReportAllocs()
	for b.Loop() {
		translateCachePut(translateProviderBuiltin, "en", texts[i], "result")
		i = (i + 1) % len(texts)
	}
}

func TestTranslationCacheByteLimitAndUpdates(t *testing.T) {
	resetTranslateCache(t)
	defer resetTranslateCache(t)
	const provider = translateProviderBuiltin
	value := strings.Repeat("a", translateCacheBytes/4)
	for _, key := range []string{"first", "second", "third"} {
		translateCachePut(provider, "en", key, value)
		translateCachePut(provider, "en", key, value)
	}
	if _, ok := translateCacheGet(provider, "en", "first"); !ok {
		t.Fatal("updates counted twice")
	}
	translateCachePut(provider, "en", "fourth", value)
	if _, ok := translateCacheGet(provider, "en", "first"); ok {
		t.Fatal("combined key and value budget exceeded")
	}
	translateCachePut(provider, "en", "second", "short")
	translateCachePut(provider, "en", "fifth", value)
	if got, ok := translateCacheGet(provider, "en", "second"); !ok || got != "short" {
		t.Fatal("replacement did not release its byte budget")
	}
	for i := range translateCacheSize * 2 {
		translateCachePut(provider, "en", fmt.Sprint(i), "text")
	}
	if _, ok := translateCacheGet(provider, "en", fmt.Sprint(translateCacheSize-1)); ok {
		t.Fatal("expired key survived rotation")
	}
	if _, ok := translateCacheGet(provider, "en", fmt.Sprint(translateCacheSize)); !ok {
		t.Fatal("rotation dropped a live key")
	}
}

func BenchmarkTranslateRepeatedStyles(b *testing.B) {
	a := &App{policy: NewHTMLPolicy()}
	translateCachePut(translateProviderBuiltin, "en", "配送详情", "Delivery details")
	const row = `<tr><td style="height:24px;white-space:nowrap;color:#123456">配送详情</td><td><a href="https://example.test/" style="height:24px;white-space:nowrap;color:#123456">配送详情</a></td></tr>`
	src := a.policy.Sanitize("<table>" + strings.Repeat(row, 200) + "</table>")
	for b.Loop() {
		result, err := a.translateHTMLTextNodes(b.Context(), a.policy, src, "en", 4000)
		if err != nil || strings.Count(result.TranslatedHTML, "height: auto") != 200 || strings.Count(result.TranslatedHTML, "height: 24px") != 200 || strings.Count(result.TranslatedHTML, "white-space: normal") != 400 {
			b.Fatalf("incorrect translation: %v", err)
		}
	}
}
