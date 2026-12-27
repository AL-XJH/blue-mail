package app

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseTranslateAIArrayJSON(t *testing.T) {
	chunk := []string{"Hello", "World"}
	got, err := parseTranslateAIArray(`["你好","世界"]`, chunk)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"你好", "世界"}) {
		t.Fatalf("got %v", got)
	}
}

func TestParseTranslateAIArrayFencedAndWrapped(t *testing.T) {
	chunk := []string{"Hello", "World"}
	for _, content := range []string{
		"```json\n[\"你好\",\"世界\"]\n```",
		"翻译结果如下：\n[\"你好\",\"世界\"]\n请查收。",
	} {
		got, err := parseTranslateAIArray(content, chunk)
		if err != nil {
			t.Fatalf("%q: %v", content, err)
		}
		if !reflect.DeepEqual(got, []string{"你好", "世界"}) {
			t.Fatalf("%q: got %v", content, got)
		}
	}
}

func TestParseTranslateAIArrayPlainSingle(t *testing.T) {
	got, err := parseTranslateAIArray("ALXJH，节日快乐！", []string{"Happy Holidays, ALXJH!"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"ALXJH，节日快乐！"}) {
		t.Fatalf("got %v", got)
	}
}

func TestParseTranslateAIArrayPlainLines(t *testing.T) {
	chunk := []string{"one", "two", "three"}
	got, err := parseTranslateAIArray("一\n二\n三\n", chunk)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"一", "二", "三"}) {
		t.Fatalf("got %v", got)
	}
	if _, err := parseTranslateAIArray("一\n二", chunk); err == nil || !strings.Contains(err.Error(), "not a string array") {
		t.Fatalf("expected mismatch error, got %v", err)
	}
}

func TestParseTranslateAIChatContentStream(t *testing.T) {
	raw := []byte("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"，世界\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n")
	got, err := parseTranslateAIChatContent(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got != "你好，世界" {
		t.Fatalf("got %q", got)
	}
	plain := []byte(`{"choices":[{"message":{"content":"普通 JSON 内容"}}]}`)
	if got, err := parseTranslateAIChatContent(plain); err != nil || got != "普通 JSON 内容" {
		t.Fatalf("json: %q %v", got, err)
	}
}

func TestParseTranslateAIArrayEmptyFallback(t *testing.T) {
	chunk := []string{"one", "two"}
	got, err := parseTranslateAIArray(`["一","   "]`, chunk)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"一", "two"}) {
		t.Fatalf("got %v", got)
	}
}
