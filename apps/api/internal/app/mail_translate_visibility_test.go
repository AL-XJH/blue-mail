package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestTranslateHTMLHiddenNodesDoNotUseBudget(t *testing.T) {
	const visible = "Visible invoice details"
	for _, tc := range []struct {
		name, hidden string
	}{
		{"preheader", `<div style="display:none">Hidden preview text that exceeds the budget.</div>`},
		{"hidden ancestor", `<div style="display:none"><p style="display:block">Hidden nested preview</p><img alt="Hidden image description"></div>`},
		{"hidden attribute", `<section hidden><p>Hidden preview</p></section>`},
		{"display priority", `<span style="display: NONE !important; display:block">Hidden preview</span>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTranslateCache(t)
			t.Cleanup(func() { resetTranslateCache(t) })
			var mu sync.Mutex
			var inputs []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseForm()
				mu.Lock()
				inputs = append(inputs, r.Form["q"]...)
				mu.Unlock()
				out := make([][]string, len(r.Form["q"]))
				for i := range out {
					out[i] = []string{"可见账单详情", "en"}
				}
				_ = json.NewEncoder(w).Encode(out)
			}))
			defer server.Close()
			overrideEndpoints(t, server.URL, server.URL, server.URL)
			a := &App{}
			result, err := a.translateHTMLTextNodes(t.Context(), nil, tc.hidden+"<p>"+visible+"</p>"+tc.hidden, "zh-CN", utf8.RuneCountInString(visible))
			if err != nil || result == nil {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if result.TranslatedText != "可见账单详情" || result.Truncated || strings.Contains(result.TranslatedHTML, visible) {
				t.Errorf("visible translation did not receive its full budget: %+v", result)
			}
			if strings.Count(result.TranslatedHTML, "Hidden") != strings.Count(tc.hidden, "Hidden")*2 {
				t.Error("hidden content was modified")
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(inputs, []string{visible}) {
				t.Errorf("translation inputs=%q, want only visible prose", inputs)
			}
		})
	}
}

func TestTranslateMailContentHiddenPreheader(t *testing.T) {
	resetTranslateCache(t)
	t.Cleanup(func() { resetTranslateCache(t) })
	const visible = "Read this invoice"
	translateCachePut(translateProviderBuiltin, "zh-CN", visible, "请查阅这份账单")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("hidden preheader triggered an upstream request")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	overrideEndpoints(t, server.URL, server.URL, server.URL)
	a := &App{policy: NewHTMLPolicy()}
	a.setConfig(Config{MailTranslateMaxChars: utf8.RuneCountInString(visible)})
	body := a.policy.Sanitize(`<div style="display:none">` + strings.Repeat("Hidden preview. ", 10) + `</div><p>` + visible + `</p>`)
	w := httptest.NewRecorder()
	a.translateMailContent(w, httptest.NewRequest(http.MethodPost, "/", nil), "plain mirror", body, "", "zh-CN")
	var result translateMailMessageResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("status=%d response=%s", w.Code, w.Body)
	}
	if result.TranslatedText != "请查阅这份账单" || result.Truncated || !strings.Contains(result.TranslatedHTML, "Hidden preview.") {
		t.Fatalf("unexpected visible body: %+v", result)
	}
}
