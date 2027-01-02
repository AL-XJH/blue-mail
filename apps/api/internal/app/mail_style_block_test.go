package app

import (
	"strings"
	"testing"
)

const standardMailStyle = `
@import url("https://example.test/mail.css");
.container{max-width:600px;margin:0 auto}
.hero{background-image:url("https://example.test/banner.png")}
@media screen and (max-width:600px){.container{width:100%}table{width:100%}}
`

func TestHTMLPolicyPreservesStandardStyleBlocks(t *testing.T) {
	policy := NewHTMLPolicy()
	for _, css := range []string{
		standardMailStyle,
		`@supports (display:grid){.container{display:grid}}@keyframes fade{from{opacity:0}to{opacity:1}}`,
		`.caf\e9{font-family:"Example Font"}.image{background:image-set(url(a.png) 1x,url(b.png) 2x)}`,
		strings.Repeat("/* standard mail stylesheet */\n", 2000) + standardMailStyle,
	} {
		const body = `<div class="container" style="max-width:600px;margin:0 auto">Mail body</div>`
		want := `<style type="text/css">` + css + `</style>`
		out := policy.Sanitize("<html><head><style>" + css + "</style></head><body>" + body + "</body></html>")
		if !strings.HasPrefix(out, want) || strings.Count(out, "<style") != 1 {
			t.Fatalf("stylesheet of %d bytes was changed or moved", len(css))
		}
		for _, part := range []string{`class="container"`, "max-width: 600px", "margin: 0 auto", "Mail body"} {
			if !strings.Contains(out, part) {
				t.Errorf("layout missing %q", part)
			}
		}
		if again := policy.Sanitize(out); again != out {
			t.Error("repeated sanitize changed the layout")
		}
	}
}

func TestTranslatedHTMLPreservesStandardStyleBlocks(t *testing.T) {
	a := &App{policy: NewHTMLPolicy()}
	const original = "Layout regression source paragraph"
	const translated = "译后的卡片正文"
	translateCachePut(translateProviderBuiltin, "zh-CN", original, translated)
	source := a.policy.Sanitize("<style>" + standardMailStyle + `</style><div class="container" style="max-width:600px;margin:0 auto"><p>` + original + `</p></div>`)
	result, err := a.translateHTMLTextNodes(t.Context(), a.policy, source, "zh-CN", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatal("translation returned no content")
	}
	for _, part := range []string{`<style type="text/css">` + standardMailStyle + `</style>`, `class="container"`, "max-width: 600px", "margin: 0 auto", translated} {
		if !strings.Contains(result.TranslatedHTML, part) {
			t.Errorf("translation layout missing %q", part)
		}
	}
	if result.TranslatedText != translated {
		t.Errorf("translated text=%q want=%q", result.TranslatedText, translated)
	}
}

func TestEmailStyleBlockClosingFragments(t *testing.T) {
	for _, css := range []string{`.container{content:"</style>"}`, `.container{content:"</StYlE >"}`, `.container{content:"<ScRiPt>"}`} {
		if safeEmailCSSBlock(css) {
			t.Errorf("closing fragment accepted: %q", css)
		}
	}
	policy := NewHTMLPolicy()
	out := policy.Sanitize(`<style>.container{content:"</StYlE><script>discarded()</script><p onclick="discarded()">Visible</p>` +
		`<style>.container{content:"<ScRiPt>"}</style>`)
	for _, fragment := range []string{"<script", "onclick", "discarded()"} {
		if strings.Contains(strings.ToLower(out), fragment) {
			t.Errorf("unexpected closing fragment %q in %s", fragment, out)
		}
	}
	if !strings.Contains(out, "Visible") {
		t.Error("visible body was lost")
	}
}
