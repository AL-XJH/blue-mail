package app

import (
	"strings"
	"testing"
)

func TestTranslateAIEventFieldsDoNotCarryAcrossChoices(t *testing.T) {
	for _, tc := range []struct {
		name, events, want string
	}{
		{"missing delta", `data: {"choices":[{"delta":{"content":"first","role":"assistant"}}]}

data: {"choices":[{}]}

data: {"choices":[{"delta":{"role":"assistant"}}]}

data: {"choices":[{"delta":{"content":" second"},"finish_reason":"stop"}]}

`, "first second"},
		{"empty and null", `data: {"choices":[{"delta":{"content":"first"}}]}

data: {}

data: {"choices":[]}

data: {"choices":null}

data: {"choices":[null]}

data: [DONE]
`, "first"},
		{"multiple followed by single", `data: {"choices":[{"delta":{"content":"first"}},{"delta":{"content":"ignored"}}]}

data: {"choices":[{"message":{"content":"ignored message"}}]}

data: {"choices":[{"delta":{"content":" last"}}]}

data: [DONE]
`, "first last"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTranslateAIChatContent(strings.NewReader(tc.events))
			if err != nil || got != tc.want {
				t.Fatalf("content=%q err=%v, want %q", got, err, tc.want)
			}
		})
	}
	// Every candidate still needs to decode even though only the first is used.
	invalid := `data: {"choices":[{"delta":{"content":"first"}},{"delta":{"content":7}}]}

data: [DONE]
`
	if got, err := parseTranslateAIChatContent(strings.NewReader(invalid)); err == nil || got != "" {
		t.Fatalf("invalid additional candidate accepted: content=%q err=%v", got, err)
	}
}

func BenchmarkTranslateAISingleChoiceEvents(b *testing.B) {
	for _, choices := range []string{"single", "multiple"} {
		b.Run(choices, func(b *testing.B) {
			content := strings.Repeat("段", 40)
			extra := ""
			if choices == "multiple" {
				extra = `,{"delta":{"content":"ignored"}}`
			}
			event := `data: {"choices":[{"delta":{"content":"` + content + `"}}` + extra + `]}` + "\n\n"
			body := strings.Repeat(event, 2000) + "data: [DONE]\n"
			want := strings.Repeat(content, 2000)
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				got, err := parseTranslateAIChatContent(strings.NewReader(body))
				if err != nil || got != want {
					b.Fatalf("content length=%d err=%v", len(got), err)
				}
			}
		})
	}
}
