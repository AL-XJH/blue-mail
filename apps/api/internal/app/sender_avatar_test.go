package app

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveSenderLogoSlug(t *testing.T) {
	cases := []struct {
		name   string
		domain string
		from   string
		want   string
	}{
		{name: "microsoft domain", domain: "account.microsoft.com", from: "Microsoft", want: "microsoft"},
		{name: "google domain", domain: "google.com", from: "Google", want: "google"},
		{name: "google subdomain", domain: "accounts.google.com", from: "Google", want: "google"},
		{name: "github domain", domain: "github.com", from: "GitHub", want: "github"},
		{name: "apple subdomain", domain: "support.apple.com", from: "Apple", want: "apple"},
		{name: "aliyun personal mailbox", domain: "aliyun.com", from: "Alibaba Cloud", want: ""},
		{name: "tencent cloud", domain: "cloud_noreply@tencent.com", from: "腾讯云", want: "tencentcloud"},
		{name: "gate", domain: "mail.gate.com", from: "Gate", want: "gate-io"},
		{name: "dmit", domain: "dmit.io", from: "DMIT", want: "dmit"},
		{name: "adspower", domain: "adspower.com", from: "AdsPower", want: "adspower"},
		// 显示名回退会让任意域名冒充品牌徽标，现已禁用（LQ-071）。
		{name: "no logo without domain match", domain: "example.com", from: "Microsoft Account Team", want: ""},
		// 有域名但解析不出合法主机名时也不能退回显示名匹配（R2-169）。
		{name: "malformed domain does not fall back", domain: "microsoft.com:25", from: "Microsoft Account Team", want: ""},
		{name: "free mailbox", domain: "gmail.com", from: "Google", want: ""},
		{name: "personal", domain: "example.com", from: "Hang Huang", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveSenderLogoSlug(tc.domain, tc.from); got != tc.want {
				t.Fatalf("resolveSenderLogoSlug(%q, %q) = %q, want %q", tc.domain, tc.from, got, tc.want)
			}
		})
	}
}

func TestSanitizeSenderLogoSVG(t *testing.T) {
	input := `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>alert(2)</script><defs><linearGradient id="g"><stop offset="0"/></linearGradient></defs><a href="https://evil.example/x"><use href="#g"/></a><!-- x --></svg>`
	clean, err := sanitizeSenderLogoSVG([]byte(input))
	if err != nil {
		t.Fatalf("sanitizeSenderLogoSVG: %v", err)
	}
	out := string(clean)
	for _, bad := range []string{"script", "onload", "evil.example"} {
		if strings.Contains(strings.ToLower(out), strings.ToLower(bad)) {
			t.Fatalf("sanitized svg still contains %q: %s", bad, out)
		}
	}
	if !strings.Contains(out, `href="#g"`) {
		t.Fatalf("sanitized svg lost fragment href: %s", out)
	}
	assertWellFormedSVG(t, out)
}

// TestSanitizeSenderLogoSVGWellFormedNamespaces 覆盖真实图标包里的形状：
// 根元素和子元素都自带 xmlns。清洗时若把原声明原样保留，Go 的 encoder 会再补
// 一份，拼出重复属性，浏览器按严格 XML 解析失败 → 图标整张不渲染。
func TestSanitizeSenderLogoSVGWellFormedNamespaces(t *testing.T) {
	input := `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><path xmlns="http://www.w3.org/2000/svg" d="M0 0h10v10z" style="fill:#24292e"></path></svg>`
	clean, err := sanitizeSenderLogoSVG([]byte(input))
	if err != nil {
		t.Fatalf("sanitizeSenderLogoSVG: %v", err)
	}
	out := string(clean)
	if !strings.Contains(out[:min(len(out), 64)], `xmlns="http://www.w3.org/2000/svg"`) {
		t.Fatalf("sanitized svg lost root namespace: %s", out)
	}
	assertWellFormedSVG(t, out)
}

// TestSanitizeSenderLogoSVGRejectsInvisibleSVG：清洗后不含任何可绘制元素的
// SVG 会渲染成空白（真实图标包里有 4 个只是 <image> 包 base64 PNG 的壳），
// 必须返回错误，处理器才会回退到同名 .png/.ico。
func TestSanitizeSenderLogoSVGRejectsInvisibleSVG(t *testing.T) {
	cases := map[string]string{
		"raster wrapper": `<svg xmlns="http://www.w3.org/2000/svg"><image href="data:image/png;base64,iVBORw0KGgo="/></svg>`,
		"defs only":      `<svg xmlns="http://www.w3.org/2000/svg"><defs><linearGradient id="g"></linearGradient></defs></svg>`,
		"empty svg":      `<svg xmlns="http://www.w3.org/2000/svg"></svg>`,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if out, err := sanitizeSenderLogoSVG([]byte(input)); err == nil {
				t.Fatalf("expected error for %s, got %s", name, out)
			}
		})
	}
}

// assertWellFormedSVG 用严格解析器校验清洗结果，并逐元素检查属性不重复。
func assertWellFormedSVG(t *testing.T, svg string) {
	t.Helper()
	decoder := xml.NewDecoder(strings.NewReader(svg))
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("sanitized svg is not well-formed XML: %v\n%s", err, svg)
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		seen := make(map[xml.Name]struct{}, len(start.Attr))
		for _, attr := range start.Attr {
			if _, dup := seen[attr.Name]; dup {
				t.Fatalf("duplicate attribute %q on <%s>: %s", attr.Name.Local, start.Name.Local, svg)
			}
			seen[attr.Name] = struct{}{}
		}
	}
}

func TestSanitizeSenderLogoSVGViewport(t *testing.T) {
	for _, tc := range []struct{ name, attributes, want string }{
		{"pixel canvas", `width="100" height="80.5px"`, "0 0 100 80.5"},
		{"custom origin", `xmlns="http://www.w3.org/2000/svg" width="80" height="80" viewBox="-2 -3 20 25"`, "-2 -3 20 25"},
		{"relative", `width="100%" height="64"`, ""},
		{"missing height", `width="32"`, ""},
		{"zero", `width="0" height="64"`, ""},
		{"invalid", `width="1.2.3" height="64"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `<svg ` + tc.attributes + ` aria-label="星标" onload="bad()"><svg width="9" height="6"><path d="M0 0h6v6z"/></svg></svg>`
			clean, err := sanitizeSenderLogoSVG([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			assertWellFormedSVG(t, string(clean))
			var logo struct {
				XMLName xml.Name
				ViewBox string `xml:"viewBox,attr"`
				Label   string `xml:"aria-label,attr"`
				Nested  struct {
					XMLName xml.Name
					ViewBox string `xml:"viewBox,attr"`
				} `xml:"svg"`
			}
			if err := xml.Unmarshal(clean, &logo); err != nil {
				t.Fatal(err)
			}
			if logo.XMLName.Space != "http://www.w3.org/2000/svg" || logo.Nested.XMLName.Space != logo.XMLName.Space || logo.ViewBox != tc.want || logo.Nested.ViewBox != "" || logo.Label != "星标" || strings.Contains(string(clean), "onload") {
				t.Fatalf("unexpected viewport or attributes: %s", clean)
			}
		})
	}
}

func TestSanitizeSenderLogoSVGContrast(t *testing.T) {
	for _, tc := range []struct{ name, attrs, shapes, want string }{
		{"default black", "", `<path d="M0 0h4v4z"/>`, "light-dark(transparent,#e2e8f0)"},
		{"inline charcoal", "", `<path style="fill:#24292e"/>`, "light-dark(transparent,#e2e8f0)"},
		{"inline white group", "", `<g style="fill: white; fill-rule:evenodd"><path/></g>`, "light-dark(#334155,transparent)"},
		{"inline stroke", "", `<path style="fill:none; stroke: #222; stroke-width:2"/>`, "light-dark(transparent,#e2e8f0)"},
		{"inline theme stroke", "", `<path style="fill:none; STROKE : currentColor; stroke-linecap:round"/>`, "color-scheme:light dark;"},
		{"inline stroke and default fill", "", `<path style="stroke:#fff;stroke-width:1"/>`, ""},
		{"inline two colors", "", `<path style="fill:white;stroke:black"/>`, ""},
		{"custom root background", `style="fill:white;background:#234"`, `<path/>`, "fill:white;background:#234"},
		{"custom root with color path", `style="fill:white"`, `<path fill="#367"/>`, "fill:white"},
		{"graphite", "", `<path fill="#343434"/>`, "light-dark(transparent,#e2e8f0)"},
		{"charcoal stroke", `fill="none"`, `<path stroke="#222"/>`, "light-dark(transparent,#e2e8f0)"},
		{"off white", "", `<path fill="#f8f8F5"/>`, "light-dark(#334155,transparent)"},
		{"pale gray", `fill="#eee"`, `<path/>`, "light-dark(#334155,transparent)"},
		{"rgb charcoal", "", `<path fill="RGB(32, 34, 36)"/>`, "light-dark(transparent,#e2e8f0)"},
		{"rgb pale", "", `<path fill="rgb(248 248 248)"/>`, "light-dark(#334155,transparent)"},
		{"rgb brand", "", `<path fill="rgb(20,80,85)"/>`, ""},
		{"rgb alpha", "", `<path fill="rgb(10 10 10 / 0.1)"/>`, ""},
		{"rgb out of range", "", `<path fill="rgb(256,256,256)"/>`, ""},
		{"rgb mixed syntax", "", `<path fill="rgb(12 12,12)"/>`, ""},
		{"navy", "", `<path fill="#036"/>`, ""},
		{"medium gray", "", `<path fill="#777"/>`, ""},
		{"translucent", "", `<path fill="#11111180"/>`, ""},
		{"invalid hex", "", `<path fill="#ggg"/>`, ""},
		{"two tones", "", `<path fill="#101010"/><path fill="#eee"/>`, ""},
		{"inherited white", `fill="#FFF"`, `<path/>`, "light-dark(#334155,transparent)"},
		{"group white", "", `<g fill="#fff"><g><path/></g></g>`, "light-dark(#334155,transparent)"},
		{"group and black sibling", "", `<g fill="#fff"><path/></g><path/>`, ""},
		{"group theme color", "", `<g fill="currentColor"><g><path/></g></g>`, "color-scheme:light dark;"},
		{"theme path", `fill="none"`, `<path fill="currentColor"/>`, "color-scheme:light dark;"},
		{"root theme color", `fill=" currentColor "`, `<path/>`, "color-scheme:light dark;"},
		{"theme stroke", "", `<path fill="none" stroke="currentColor"/>`, "color-scheme:light dark;"},
		{"mixed fixed white", "", `<path fill="currentColor"/><path fill="#fff"/>`, ""},
		{"mixed fixed black", "", `<path/><path fill="currentColor"/>`, ""},
		{"theme and gradient", "", `<path fill="currentColor"/><path fill="url(#g)"/>`, ""},
		{"theme with own background", `style="background:white"`, `<path fill="currentColor"/>`, "background:white"},
		{"two colors", "", `<path/><path fill="#fff"/>`, ""},
		{"brand colors", "", `<path fill="#000"/><path fill="#2563eb"/>`, ""},
		{"gradient", "", `<defs><linearGradient id="g"/></defs><path fill="url(#g)"/>`, ""},
		{"own background", `style="background:#abcdef"`, `<path/>`, "background:#abcdef"},
		{"theme color", `fill="currentColor" style="flex:none"`, `<path/><path fill="#f90"/>`, "color-scheme:light dark;flex:none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clean, err := sanitizeSenderLogoSVG([]byte("<svg " + tc.attrs + ">" + tc.shapes + "</svg>"))
			if err != nil {
				t.Fatal(err)
			}
			assertWellFormedSVG(t, string(clean))
			var root struct {
				Style string `xml:"style,attr"`
			}
			if err := xml.Unmarshal(clean, &root); err != nil {
				t.Fatal(err)
			}
			switch tc.want {
			case "light-dark(transparent,#e2e8f0)":
				tc.want = "color-scheme:light dark;background-color:#e2e8f0;background-color:" + tc.want
			case "light-dark(#334155,transparent)":
				tc.want = "color-scheme:light dark;background-color:#334155;background-color:" + tc.want
			}
			if root.Style != tc.want {
				t.Errorf("unexpected style: %s", clean)
			}
		})
	}
}

func TestSanitizeSenderLogoSVGInlineRootStyle(t *testing.T) {
	for _, tc := range []struct{ style, prefix string }{
		{"fill:#222", "color-scheme:light dark;background-color:#e2e8f0;background-color:light-dark(transparent,#e2e8f0);"},
		{"fill: none; stroke: white; stroke-width:2", "color-scheme:light dark;background-color:#334155;background-color:light-dark(#334155,transparent);"},
		{"fill:currentColor;", "color-scheme:light dark;"},
	} {
		raw := "<svg style='" + tc.style + "' aria-label='A &amp; style=&quot;B&quot;'><path d='M0 0h6v6z'/></svg>"
		clean, err := sanitizeSenderLogoSVG([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		assertWellFormedSVG(t, string(clean))
		var root struct {
			Style string `xml:"style,attr"`
			Label string `xml:"aria-label,attr"`
		}
		if err := xml.Unmarshal(clean, &root); err != nil {
			t.Fatal(err)
		}
		if root.Style != tc.prefix+tc.style || root.Label != "A & style=\"B\"" {
			t.Errorf("lost style or label: %s", clean)
		}
	}
}

func TestSenderAvatarFallsBackFromUnrenderedSVG(t *testing.T) {
	dir := t.TempDir()
	a := &App{}
	a.setConfig(Config{SenderLogoDir: dir})
	svg := filepath.Join(dir, "github.svg")
	png := filepath.Join(dir, "github.png")
	t.Cleanup(func() { removeSenderLogoCache(svg); removeSenderLogoCache(png) })
	if err := os.WriteFile(png, testAvatarPNG, 0600); err != nil {
		t.Fatal(err)
	}
	get := func(tag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/mail/sender-avatar?domain=github.com", nil)
		if tag != "" {
			req.Header.Set("If-None-Match", tag)
		}
		rec := httptest.NewRecorder()
		a.handleMailSenderAvatar(rec, req)
		return rec
	}
	const shape = `<path d="M0 0h8v8z"/>`
	const symbol = `<symbol id="icon">` + shape + `</symbol>`
	for _, source := range []string{
		"<svg><defs><g>" + shape + "</g></defs></svg>",
		"<svg>" + symbol + "</svg>", "<svg><clipPath>" + shape + "</clipPath></svg>",
		`<svg><use href="https://example.test/logo"/></svg>`,
		"<g>" + shape + "</g>", "<svg>" + shape + "</svg><svg/>",
	} {
		if err := os.WriteFile(svg, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		rec := get("")
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" || !bytes.Equal(rec.Body.Bytes(), testAvatarPNG) {
			t.Errorf("%q: status=%d type=%s", source, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	tag := get("").Header().Get("ETag")
	if tag == "" || get("W/"+tag).Code != 304 {
		t.Fatal("fallback does not revalidate")
	}
	source := `<svg><defs>` + symbol + `</defs><use href="#icon"/></svg>`
	if err := os.WriteFile(svg, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	rec := get(tag)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(rec.Body.String(), `href="#icon"`) {
		t.Fatalf("repaired logo status=%d body=%q", rec.Code, rec.Body.String())
	}
	assertWellFormedSVG(t, rec.Body.String())
}
