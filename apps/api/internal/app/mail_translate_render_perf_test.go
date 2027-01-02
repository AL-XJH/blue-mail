package app

import (
	"context"
	"strings"
	"testing"
)

func BenchmarkTranslateHTMLRendering(b *testing.B) {
	const source = "render fixture"
	translateCache.put(translateProviderBuiltin, "zh-CN", source, translationResult{text: "译文", source: "en"})
	a := &App{}
	for _, tc := range []struct{ name, body string }{
		{"attribute2MiB", "<p title=\"" + strings.Repeat("a", 2<<20) + "\">" + source + "</p>"},
		{"untranslatedQuote512KiB", "<p>" + source + "</p><blockquote>" + strings.Repeat("quoted text ", 43690) + "</blockquote>"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.body)))
			for b.Loop() {
				out, err := a.translateHTMLTextNodes(context.Background(), nil, tc.body, "zh-CN", len(source))
				if err != nil || out == nil || !strings.Contains(out.TranslatedText, "译文") || !strings.Contains(out.TranslatedHTML, "译文") {
					b.Fatalf("rendering failed: %v", err)
				}
			}
		})
	}
}
