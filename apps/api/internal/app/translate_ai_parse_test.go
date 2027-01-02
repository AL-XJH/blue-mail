package app

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

func BenchmarkTranslateAIWholeJSON(b *testing.B) {
	for _, tc := range []struct{ name, text string }{
		{"ASCII16KiB", strings.Repeat("reply ", 2731)},
		{"Unicode16KiB", strings.Repeat("译文段落\n", 1261)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			content, err := json.Marshal(tc.text)
			if err != nil {
				b.Fatal(err)
			}
			body := `{"choices":[{"message":{"content":` + string(content) + `},"finish_reason":"stop"}]}`
			want := strings.TrimSpace(tc.text)
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				got, err := parseTranslateAIChatContent(strings.NewReader(body))
				if err != nil || got != want {
					b.Fatalf("translation length=%d err=%v", len(got), err)
				}
			}
		})
	}
}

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
		{"JSON first choice", `{"choices":[{"message":{"content":"  first \n"},"delta":{"content":"ignored delta"},"finish_reason":"stop"},{"message":{"content":"ignored choice"}}]}`, "first"},
		{"non-streaming BOM", "\ufeff" + `{"choices":[{"message":{"content":"保留\ufeff中间字符"}}]}`, "保留\ufeff中间字符"},
		{"multiline at EOF", "\ufeffdata: {\r\nevent: message\r\ndata: " + `"choices":[{"delta":{"content":"完整"},"finish_reason":"stop"}]}`, "完整"},
		{"adjacent chunks", `data: {"choices":[{"delta":{"content":"第"}}]}
data: {"choices":[{"delta":{"content":"一"}}]}
data: [DONE]`, "第一"},
		{"mixed endings", "data: {\rdata: " + `"choices":[{"delta":{"content":"混合"}}]}` + "\r\n\r\ndata: [DONE]\n", "混合"},
		{"long event", `data: {"choices":[{"delta":{"content":"` + strings.Repeat("长", 3000) + `"}}]}` + "\n\ndata: [DONE]\n", strings.Repeat("长", 3000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			normalized := strings.ReplaceAll(tc.raw, "\r\n", "\n")
			for _, ending := range []string{"\n", "\r\n", "\r"} {
				raw := strings.ReplaceAll(normalized, "\n", ending)
				for _, reader := range []io.Reader{strings.NewReader(raw), iotest.OneByteReader(strings.NewReader(raw))} {
					got, err := parseTranslateAIChatContent(reader)
					if err != nil || got != tc.want {
						t.Fatalf("ending=%q, reader=%T: got %q, %v, want %q", ending, reader, got, err, tc.want)
					}
				}
			}
		})
	}
}

func TestParseTranslateAIDoneBeforeEOF(t *testing.T) {
	for _, ending := range []string{"\n", "\r\n", "\r"} {
		synctest.Test(t, func(t *testing.T) {
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			go func() {
				_, _ = io.WriteString(writer, `data: {"choices":[{"delta":{"content":"完整"}}]}`+ending+ending+"data: [DONE]"+ending)
			}()
			type result struct {
				content string
				err     error
			}
			done := make(chan result, 1)
			go func() {
				content, err := parseTranslateAIChatContent(reader)
				done <- result{content, err}
			}()
			select {
			case got := <-done:
				if got.err != nil || got.content != "完整" {
					t.Fatalf("ending=%q: got %q, %v", ending, got.content, got.err)
				}
			case <-time.After(time.Second):
				t.Fatalf("ending=%q: parser waited for EOF after a complete event", ending)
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
