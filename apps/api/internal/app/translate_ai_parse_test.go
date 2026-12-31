package app

import (
	"strings"
	"testing"
)

func TestParseTranslateAIChatContent(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"SSE", `: keep-alive

data: {"choices":[{"delta":{"role":"assistant"}}]}

data: {"choices":[{"delta":{"content":"你好"}},{"delta":{"content":"忽略"}}]}

data: {"choices":[{"delta":{"content":" 世界\n下一行"},"finish_reason":"stop"}]}

data: {"choices":[]}

data: [DONE]

data: invalid
`, "你好 世界\n下一行"},
		{"JSON", `{
            "choices":[{"message":{"content":"普通 JSON 内容"}}]
        }`, "普通 JSON 内容"},
		{"non-streaming BOM", "\ufeff" + `{"choices":[{"message":{"content":"保留\ufeff中间字符"}}]}`, "保留\ufeff中间字符"},
		{"multiline at EOF", "\ufeffdata: {\r\nevent: message\r\ndata: " + `"choices":[{"delta":{"content":"完整"},"finish_reason":"stop"}]}`, "完整"},
		{"adjacent chunks", `data: {"choices":[{"delta":{"content":"第"}}]}
data: {"choices":[{"delta":{"content":"一"}}]}
data: [DONE]`, "第一"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTranslateAIChatContent(strings.NewReader(tc.raw))
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestParseTranslateAIChatContentRejectsInvalidResponse(t *testing.T) {
	for _, raw := range []string{
		`{"choices":[{"message":{"content":"  "}}]}`,
		`{"error":{"message":"unavailable"}}`,
		`data: [DONE]`,
		`data: {"choices":[{"delta":{"content":"partial"}}]}

data: {"error":{"message":"interrupted"}}`,
		`data: {"choices":[{"delta":{"content":"partial"}}]}

data: invalid`,
		`data: {"choices":[{"delta":{"content":"partial"}}]}

data: {"choices":[

data: {"delta":{"content":"bad"}}]}

data: [DONE]`,
		`data: {"choices":[{"delta":{"content":"partial"}}]}

data: {"choices":[
data: [DONE]`,
	} {
		if got, err := parseTranslateAIChatContent(strings.NewReader(raw)); err == nil || got != "" {
			t.Errorf("expected error for %q, got %q, %v", raw, got, err)
		}
	}
}

func TestTranslateAIRequiresCompleteResponse(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"interrupted", `data: {"choices":[{"delta":{"content":"partial"}}]}`, false},
		{"stopped", `data: {"choices":[{"delta":{"content":"complete"},"finish_reason":"stop"}]}`, true},
		{"length", `data: {"choices":[{"delta":{"content":"partial"},"finish_reason":"length"}]}

data: [DONE]`, false},
		{"filtered", `{"choices":[{"message":{"content":"partial"},"finish_reason":"content_filter"}]}`, false},
		{"mixed", `data: {"choices":[{"delta":{"content":"partial"}}]}

{"choices":[{"message":{"content":"complete"}}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTranslateAIChatContent(strings.NewReader(tc.body))
			if tc.ok {
				if err != nil || got != "complete" {
					t.Fatalf("content=%q err=%v", got, err)
				}
			} else if err == nil || got != "" {
				t.Fatalf("accepted partial result %q, err=%v", got, err)
			}
		})
	}
}
