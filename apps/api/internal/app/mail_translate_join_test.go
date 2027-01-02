package app

import (
	"strings"
	"testing"
)

func TestJoinTranslationSegmentsPreservesCompleteResult(t *testing.T) {
	for _, tc := range []struct {
		name       string
		parts      []translationResult
		separators []string
		want       translationResult
	}{
		{name: "empty"},
		{name: "single", parts: []translationResult{{text: "译文", source: "en"}}, want: translationResult{text: "译文", source: "en"}},
		{name: "single empty retains source", parts: []translationResult{{source: "en"}}, want: translationResult{source: "en"}},
		{name: "whitespace and first source", parts: []translationResult{{text: "甲"}, {text: "乙", source: "ja"}, {text: "丙", source: "en"}}, separators: []string{"\r\n\t  ", "\u3000"}, want: translationResult{text: "甲\r\n\t  乙\u3000丙", source: "ja"}},
		{name: "adjacent", parts: []translationResult{{text: "甲", source: "en"}, {text: "乙", source: "ja"}}, separators: []string{""}, want: translationResult{text: "甲乙", source: "en"}},
		{name: "first missing", parts: []translationResult{{}, {text: "乙"}}, separators: []string{" "}},
		{name: "middle missing", parts: []translationResult{{text: "甲"}, {}, {text: "丙"}}, separators: []string{" ", " "}},
		{name: "last missing", parts: []translationResult{{text: "甲", source: "en"}, {}}, separators: []string{" "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := joinTranslationSegments(tc.parts, tc.separators); got != tc.want {
				t.Errorf("joined=%q/%q, want %q/%q", got.text, got.source, tc.want.text, tc.want.source)
			}
		})
	}
}

var joinedTranslationBenchSink translationResult

func BenchmarkJoinTranslationSegments(b *testing.B) {
	long := strings.Repeat("译文", 1365) + "AB"
	for _, tc := range []struct {
		name       string
		parts      []translationResult
		separators []string
	}{
		{"single8KiB", []translationResult{{text: long, source: "en"}}, nil},
		{"two8KiB", []translationResult{{text: long, source: "en"}, {text: long}}, []string{"\n\n"}},
		{"four8KiB", []translationResult{{text: long}, {text: long, source: "en"}, {text: long}, {text: long}}, []string{" ", "\r\n", "\t"}},
		{"lateMissing", []translationResult{{text: long, source: "en"}, {text: long}, {}}, []string{"\n", "\n"}},
		{"short", []translationResult{{text: "one", source: "en"}, {text: "two"}}, []string{" "}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				joinedTranslationBenchSink = joinTranslationSegments(tc.parts, tc.separators)
			}
		})
	}
}
