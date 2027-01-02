package app

import (
	"strings"
	"testing"
)

func TestTelegramBodyKeepsGeneratedParenthesizedLinks(t *testing.T) {
	for _, scheme := range []string{"https://", "http://", "HTTPS://"} {
		for _, suffix := range []string{"", ".", "，继续阅读"} {
			t.Run(scheme+suffix, func(t *testing.T) {
				target := scheme + "example.test/" + strings.Repeat("x", 40) + "?a=1&b=2"
				body := emailPlainBody("", "<p>请查看 <a href=\""+target+"\">详情</a>"+suffix+"</p>", "")
				if !strings.Contains(body, "("+target+")") {
					t.Fatalf("plain body did not include the generated link: %q", body)
				}
				got := telegramBodyHTML(body, false)
				if !strings.Contains(got, telegramEscapeText(target)) {
					t.Fatalf("generated URL contains a line break: %q", got)
				}
				if strings.Contains(got, telegramTruncatedHint) {
					t.Fatalf("short card was truncated: %q", got)
				}
			})
		}
	}
}

func TestTelegramGeneratedLongLinkRespectsPreviewBudget(t *testing.T) {
	target := "https://example.test/" + strings.Repeat("x", 200)
	wrapped := "(" + target + ")"
	lines, truncated := telegramWrapBody(wrapped+"\nnext paragraph", 32, 3)
	if !truncated || len(lines) != 1 || lines[0] != wrapped {
		t.Fatalf("lines=%q truncated=%v, want one intact link within the existing budget", lines, truncated)
	}
}

func TestTelegramParenthesizedLinkRecognition(t *testing.T) {
	for _, tc := range []struct {
		word string
		want bool
	}{
		{"https://example.test/path", true},
		{"(https://example.test/path)", true},
		{"(HTTP://example.test/a(b)).", true},
		{"(https://example.test/path)，后文", true},
		{"(https://example.test/path", false},
		{"(ordinary text)", false},
		{"(ftp://example.test/path)", false},
		{"prefix(https://example.test/path)", false},
		{"()", false},
		{"", false},
	} {
		if got := telegramIsLongURL(tc.word); got != tc.want {
			t.Errorf("telegramIsLongURL(%q) = %v, want %v", tc.word, got, tc.want)
		}
	}
}
