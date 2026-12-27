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
	} {
		if got, err := parseTranslateAIChatContent(strings.NewReader(raw)); err == nil || got != "" {
			t.Errorf("expected error for %q, got %q, %v", raw, got, err)
		}
	}
}
