package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestQuickReplyText(t *testing.T) {
	source := quickReplyContent{Subject: "Re: {{subject}}", Body: "  {{ name }}，你好！\r\n{{subject}} {{name}}\n"}
	saved, keys, err := source.process(nil)
	if err != nil || saved != source || !slices.Equal(keys, []string{"subject", "name"}) {
		t.Fatalf("save = %+v, %v, %v", saved, keys, err)
	}
	got, _, err := saved.process(map[string]string{"subject": "{{name}}", "name": "小蓝"})
	if err != nil || got.Subject != "Re: {{name}}" || got.Body != "  小蓝，你好！\r\n{{name}} 小蓝\n" {
		t.Fatalf("single-pass expansion = %+v, %v", got, err)
	}
	for _, vars := range []map[string]string{
		{}, {"name": "a"}, {"subject": "ok", "Name": "a"}, {"name": "a", "subject": "x\r\nBcc: hidden"},
		{"name": "a\u202e", "subject": "ok"}, {"name": "a", "subject": "x", "bad.key": "x"},
	} {
		if _, _, err := saved.process(vars); err == nil {
			t.Fatal("accepted invalid or incomplete inputs")
		}
	}
	for _, body := range []string{"", "\t ", "a\x00", "{{", "}}", "{{ }}", "{{a.b}}", "{{{{nested}}}}", "{{1}}", "{{" + strings.Repeat("a", 33) + "}}"} {
		if _, _, err := (quickReplyContent{Body: body}).process(nil); err == nil {
			t.Errorf("accepted body %q", body)
		}
	}
}

func TestQuickReplyTextLimits(t *testing.T) {
	var src quickReplyContent
	for i := range quickReplyVariableLimit {
		src.Body += fmt.Sprintf("{{v%d}}", i)
	}
	if _, keys, err := src.process(nil); err != nil || len(keys) != quickReplyVariableLimit {
		t.Fatalf("key boundary: %v %v", keys, err)
	}
	src.Body += "{{extra}}"
	if _, _, err := src.process(nil); err == nil {
		t.Fatal("too many inputs accepted")
	}
	src = quickReplyContent{Subject: "{{title}}", Body: "{{x}}{{x}}"}
	vars := map[string]string{"title": strings.Repeat("字", quickReplySubjectLimit), "x": strings.Repeat("🌱", quickReplyBodyLimit/2)}
	got, _, err := src.process(vars)
	if err != nil || got.Subject != vars["title"] || got.Body != vars["x"]+vars["x"] {
		t.Fatalf("rune boundary: %v", err)
	}
	for key, value := range vars {
		vars[key] += "x"
		if _, _, err := src.process(vars); err == nil {
			t.Errorf("accepted expanded %s overflow", key)
		}
		vars[key] = value
	}
	src = quickReplyContent{Body: strings.Repeat("{{x}}", quickReplyBodyLimit/5)}
	for _, x := range []string{"  ", strings.Repeat("x", quickReplyBodyLimit)} {
		if _, _, err := src.process(map[string]string{"x": x}); err == nil {
			t.Fatal("accepted empty or amplified output")
		}
	}
}
