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
	"slices"
	"strings"
	"testing"
	"time"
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
		{name: "deep subdomain", domain: "notice.alerts.mail.github.com", want: "github"},
		{name: "free mailbox subdomain", domain: "mail.gmail.com", from: "Google", want: ""},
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

func TestSanitizeSenderLogoSVGInheritsNamespaces(t *testing.T) {
	const svg = "http://www.w3.org/2000/svg"
	const xlink = "http://www.w3.org/1999/xlink"
	input := `<svg xmlns="` + svg + `" xmlns:xlink="` + xlink + `"><defs><path id="p"/></defs><g><use xlink:href="#p"/></g>` +
		`<g xmlns="urn:other"><path xmlns="` + svg + `"/></g><circle/></svg>`
	clean, err := sanitizeSenderLogoSVG([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	decoder := xml.NewDecoder(bytes.NewReader(clean))
	var declarations int
	var seen []string
	var href string
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		seen = append(seen, start.Name.Space)
		for _, attr := range start.Attr {
			if attr.Name.Local == "xmlns" {
				declarations++
			}
			if attr.Name.Space == xlink && attr.Name.Local == "href" {
				href = attr.Value
			}
		}
	}
	if !slices.Equal(seen, []string{svg, svg, svg, svg, svg, "urn:other", svg, svg}) || href != "#p" || declarations != 3 {
		t.Fatalf("namespaces=%v href=%q declarations=%d", seen, href, declarations)
	}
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
		{"transparent group", "", `<g opacity="0"><path fill="#26b" opacity="1"/></g><path fill="white"/>`, "light-dark(#334155,transparent)"},
		{"transparent inline sibling", "", `<path style="opacity: 0.0%" fill="white"/><path/>`, "light-dark(transparent,#e2e8f0)"},
		{"opacity overridden by inline style", "", `<path style="opacity:1" opacity="0" fill="white"/>`, "light-dark(#334155,transparent)"},
		{"last opacity declaration wins", "", `<path style="opacity:0;opacity:1" fill="white"/>`, "light-dark(#334155,transparent)"},
		{"hidden dark layer", "", `<g display="none"><path/></g><path fill="white"/>`, "light-dark(#334155,transparent)"},
		{"hidden inline layer", "", `<g style="DISPLAY: none"><path style="display:block" fill="#26b"/></g><path fill="white"/>`, "light-dark(#334155,transparent)"},
		{"hidden brand", "", `<g visibility="hidden"><rect fill="#26b"/></g><path/>`, "light-dark(transparent,#e2e8f0)"},
		{"visible child overrides hidden", `visibility="hidden"`, `<path/><path style="visibility:visible" fill="white"/>`, "light-dark(#334155,transparent)"},
		{"inline display wins", "", `<path style="display: inline" display="none" fill="white"/>`, "light-dark(#334155,transparent)"},
		{"last declaration wins", "", `<path style="visibility:hidden;visibility:visible" fill="white"/>`, "light-dark(#334155,transparent)"},
		{"default black", "", `<path d="M0 0h4v4z"/>`, "light-dark(transparent,#e2e8f0)"},
		{"black through white clip", `fill="none"`, `<g clip-path="url(#a)"><path fill="#000"/></g><defs><clipPath id="a"><path fill="#fff"/></clipPath></defs>`, "light-dark(transparent,#e2e8f0)"},
		{"white through mask", "", `<defs><mask id="m" style="mask-type:luminance"><rect fill="white"/><g><circle/></g></mask></defs><path mask="url(#m)" fill="white"/>`, "light-dark(#334155,transparent)"},
		{"theme through clip", "", `<clipPath id="c"><rect/></clipPath><g clip-path="url(#c)"><path fill="currentColor"/></g>`, "color-scheme:light dark;"},
		{"white line", "", `<line stroke="white" x2="24" y2="24"/>`, "light-dark(#334155,transparent)"},
		{"visible siblings after clip", "", `<defs><clipPath id="c"><path/></clipPath></defs><path fill="#fff"/><rect/>`, ""},
		{"symbol paints count", "", `<defs><symbol id="s"><path fill="#26b"/></symbol></defs><use href="#s"/>`, ""},
		{"clipped brand color", "", `<g fill="#eb1000" clip-path="url(#a)"><path/></g><defs><clipPath id="a"><path fill="white"/></clipPath></defs>`, ""},
		{"inline stroke geometry", "", `<path style="fill-rule:evenodd;clip-rule:evenodd;stroke-linejoin:round;stroke-miterlimit:2"/>`, "light-dark(transparent,#e2e8f0)"},
		{"inline charcoal", "", `<path style="fill:#24292e"/>`, "light-dark(transparent,#e2e8f0)"},
		{"inline white group", "", `<g style="fill: white; fill-rule:evenodd"><path/></g>`, "light-dark(#334155,transparent)"},
		{"inline stroke", "", `<path style="fill:none; stroke: #222; stroke-width:2"/>`, "light-dark(transparent,#e2e8f0)"},
		{"inline theme stroke", "", `<path style="fill:none; STROKE : currentColor; stroke-linecap:round"/>`, "color-scheme:light dark;"},
		{"inline stroke and default fill", "", `<path style="stroke:#fff;stroke-width:1"/>`, ""},
		{"inline two colors", "", `<path style="fill:white;stroke:black"/>`, ""},
		{"custom root background", `style="fill:white;background:#234"`, `<path/>`, "fill:white;background:#234"},
		{"custom root with color path", `style="fill:white"`, `<path fill="#367"/>`, "fill:white"},
		{"graphite", "", `<path fill="#343434"/>`, "light-dark(transparent,#e2e8f0)"},
		{"warm ink", `fill="none"`, `<path fill="#231815"/>`, "light-dark(transparent,#e2e8f0)"},
		{"cool ink", "", `<path style="fill:#111827"/>`, "light-dark(transparent,#e2e8f0)"},
		{"warm white", "", `<path fill="#fff9ef"/>`, "light-dark(#334155,transparent)"},
		{"cool white stroke", `fill="none"`, `<path stroke="rgb(240, 248, 255)"/>`, "light-dark(#334155,transparent)"},
		{"saturated midnight", "", `<path fill="#00002f"/>`, ""},
		{"pastel yellow", "", `<path fill="#fff2ca"/>`, ""},
		{"translucent ink", "", `<path fill="#23181580"/>`, ""},
		{"ink with brand accent", "", `<path fill="#231815"/><circle fill="#ff5500"/>`, ""},
		{"ink on warm white", "", `<rect fill="#fff9ef"/><path fill="#111827"/>`, ""},
		{"charcoal stroke", `fill="none"`, `<path stroke="#222"/>`, "light-dark(transparent,#e2e8f0)"},
		{"off white", "", `<path fill="#f8f8F5"/>`, "light-dark(#334155,transparent)"},
		{"pale gray", `fill="#eee"`, `<path/>`, "light-dark(#334155,transparent)"},
		{"rgb charcoal", "", `<path fill="RGB(32, 34, 36)"/>`, "light-dark(transparent,#e2e8f0)"},
		{"rgb pale", "", `<path fill="rgb(248 248 248)"/>`, "light-dark(#334155,transparent)"},
		{"percent ink", "", `<path fill="rgb(10%, 10%, 10%)"/>`, "light-dark(transparent,#e2e8f0)"},
		{"percent snow", "", `<path style="fill:rgba(99.6% 98.5% 97% / 100%)"/>`, "light-dark(#334155,transparent)"},
		{"percent stroke", `fill="none"`, `<path stroke="rgba(0%,.5%,2%,1)"/>`, "light-dark(transparent,#e2e8f0)"},
		{"percent brand", "", `<path fill="rgb(10% 20% 90%)"/>`, ""},
		{"percent translucent", "", `<path fill="rgb(100% 100% 100% / 80%)"/>`, ""},
		{"percent faded group", "", `<g opacity=".4"><path fill="rgb(10%,10%,10%)"/></g>`, ""},
		{"percent out of range", "", `<path fill="rgb(101% 100% 100%)"/>`, ""},
		{"percent mixed legacy units", "", `<path fill="rgb(0%,0,0%)"/>`, ""},
		{"percent invalid", "", `<path fill="rgb(0% NaN% 0%)"/>`, ""},
		{"percent bad decimal", "", `<path fill="rgb(0% 0.% 0%)"/>`, ""},
		{"opaque short hex", "", `<path fill="#222F"/>`, "light-dark(transparent,#e2e8f0)"},
		{"opaque long hex", "", `<path fill="#f8f8f5ff"/>`, "light-dark(#334155,transparent)"},
		{"opaque rgba", "", `<path style="fill:rgba(245,245,245,1.00);fill-opacity:1;opacity:100%"/>`, "light-dark(#334155,transparent)"},
		{"opaque rgb stroke", `fill="none"`, `<path style="stroke:rgb(32 32 32 / 100.0%);stroke-opacity:1.0;paint-order:stroke fill"/>`, "light-dark(transparent,#e2e8f0)"},
		{"opaque brand", "", `<path fill="rgba(20,80,85,1)"/>`, ""},
		{"translucent hex", "", `<path fill="#fff8"/>`, ""},
		{"translucent rgba", "", `<path fill="rgba(0,0,0,0.7)"/>`, ""},
		{"inline opacity", "", `<path style="fill:#000;opacity:0.75"/>`, ""},
		{"extra alpha", "", `<path fill="rgba(0,0,0,1,1)"/>`, ""},
		{"mixed alpha syntax", "", `<path fill="rgba(0,0,0 / 1)"/>`, ""},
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
		{"fixed group paint", "", `<g fill="currentColor" color="white"><circle cx="12" cy="12" r="7"/></g>`, "light-dark(#334155,transparent)"},
		{"inherited group color", "", `<g style="color:#222"><g><path fill="currentColor"/></g></g>`, "light-dark(transparent,#e2e8f0)"},
		{"fixed inline stroke", "", `<path style="stroke:currentColor;fill:none;color:white"/>`, "light-dark(#334155,transparent)"},
		{"theme before fixed group", "", `<path fill="currentColor"/><g color="white"><path fill="currentColor"/></g>`, ""},
		{"theme after nested group", "", `<g color="white"><g color="white"><path fill="currentColor"/></g></g><path fill="currentColor"/>`, ""},
		{"group brand color", "", `<g color="#26b"><path fill="currentColor"/></g>`, ""},
		{"theme path", `fill="none"`, `<path fill="currentColor"/>`, "color-scheme:light dark;"},
		{"root paint resolved on group", `fill="currentColor"`, `<g color="white"><circle cx="12" cy="12" r="7"/></g>`, "light-dark(#334155,transparent)"},
		{"inherited stroke resolved on line", `stroke="currentColor"`, `<g><line x2="24" y2="24" style="color:#222"/></g>`, "light-dark(transparent,#e2e8f0)"},
		{"group paint resolved on child", "", `<g style="fill:currentColor"><g color="#fff"><path/></g></g>`, "light-dark(#334155,transparent)"},
		{"overridden inherited color", `color="#111" fill="currentColor"`, `<path color="white"/>`, "light-dark(#334155,transparent)"},
		{"root paint replaced by inline style", `fill="currentColor"`, `<path style="fill:white" fill="black"/>`, "light-dark(#334155,transparent)"},
		{"mixed group and theme sibling", `fill="currentColor"`, `<g color="white"><path/></g><path/>`, ""},
		{"inherited paint and brand", `fill="currentColor"`, `<g color="white"><path/></g><path fill="#26b"/>`, ""},
		{"inherited paint with background", `fill="currentColor" style="background:#111"`, `<g color="white"><path/></g>`, "background:#111"},
		{"root theme color", `fill=" currentColor "`, `<path/>`, "color-scheme:light dark;"},
		{"theme with exported layout", `fill="currentColor" style="flex:none;line-height:1"`, `<path/>`, "color-scheme:light dark;flex:none;line-height:1"},
		{"theme with icon dimensions", `fill="currentColor" style="width:1em;height:1em;display:block"`, `<circle cx="12" cy="12" r="7"/>`, "color-scheme:light dark;width:1em;height:1em;display:block"},
		{"white with icon dimensions", `fill="#fff" style="width:1em;height:1em;display:block"`, `<circle cx="12" cy="12" r="7"/>`, "color-scheme:light dark;background-color:#334155;background-color:light-dark(#334155,transparent);width:1em;height:1em;display:block"},
		{"sized brand", `style="display:inline-block;width:24px;height:24px"`, `<path fill="#2563eb"/>`, "display:inline-block;width:24px;height:24px"},
		{"sized with own background", `fill="white" style="width:100%;background:#111;height:100%"`, `<path/>`, "width:100%;background:#111;height:100%"},
		{"white with exported layout", `fill="#ffff" style="flex:none;line-height:1"`, `<path/>`, "color-scheme:light dark;background-color:#334155;background-color:light-dark(#334155,transparent);flex:none;line-height:1"},
		{"brand with exported layout", `style="flex:none;line-height:1"`, `<path fill="#0f6fff"/>`, "flex:none;line-height:1"},
		{"fixed black theme path", `color="#000"`, `<circle fill="none" stroke="currentColor"/><path fill="currentColor"/>`, "light-dark(transparent,#e2e8f0)"},
		{"fixed white theme root", `fill="currentColor" color="white"`, `<path/>`, "light-dark(#334155,transparent)"},
		{"fixed theme stroke", `color="#222" stroke="currentColor" fill="none"`, `<path/>`, "light-dark(transparent,#e2e8f0)"},
		{"fixed brand", `color="#26b"`, `<path fill="currentColor"/>`, ""},
		{"fixed with opposite child", `color="white"`, `<path fill="currentColor"/><path color="black" fill="currentColor"/>`, ""},
		{"scoped color", "", `<path color="white" fill="currentColor"/><path fill="currentColor"/>`, ""},
		{"theme stroke", "", `<path fill="none" stroke="currentColor"/>`, "color-scheme:light dark;"},
		{"mixed fixed white", "", `<path fill="currentColor"/><path fill="#fff"/>`, ""},
		{"mixed fixed black", "", `<path/><path fill="currentColor"/>`, ""},
		{"theme and gradient", "", `<path fill="currentColor"/><path fill="url(#g)"/>`, ""},
		{"theme attribute on fixed background", `fill="currentColor" style="background:white"`, `<path/>`, "background:white"},
		{"translucent foreground", "", `<path fill="white" fill-opacity=".5"/>`, ""},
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
		{"fill:currentColor;flex:none", "color-scheme:light dark;"},
		{"flex:0 0 auto;fill:none;stroke:currentColor", "color-scheme:light dark;"},
		{"fill:currentColor;flex:none;background:white", ""},
		{"fill:currentColor;line-height:1;background:white", ""},
		{"fill:white;line-height:1;opacity:.5", ""},
		{"fill:currentColor;flex:none;color:#26b", ""},
		{"fill:currentColor;", "color-scheme:light dark;"},
		{"color:#09090b;fill:currentColor", "color-scheme:light dark;background-color:#e2e8f0;background-color:light-dark(transparent,#e2e8f0);"},
		{"fill:currentColor; COLOR: white", "color-scheme:light dark;background-color:#334155;background-color:light-dark(#334155,transparent);"},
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
		`<svg><g opacity="0"><g opacity="1">` + shape + `</g></g></svg>`,
		`<svg style="opacity: .00%">` + shape + `</svg>`,
		`<svg><g opacity="1" style="opacity:0">` + shape + `</g></svg>`,
		`<svg><g display="none"><g style="display:block">` + shape + `</g></g></svg>`,
		`<svg><g style="display: none;">` + shape + `</g></svg>`,
		`<svg><g style="visibility: hidden;">` + shape + `</g></svg>`,
		`<svg><g style="background:white"><g visibility="collapse">` + shape + `</g></g></svg>`,
		`<svg><defs>` + symbol + `</defs><use display="none" href="#icon"/></svg>`,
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
	info, err := os.Stat(svg)
	if err != nil {
		t.Fatal(err)
	}
	if entry, ok := loadSenderLogoCache(svg, info); !ok || !entry.rejected || entry.data != nil {
		t.Fatal("rejected SVG should cache only the rejection")
	}
	tag := get("").Header().Get("ETag")
	if tag == "" || get("W/"+tag).Code != 304 {
		t.Fatal("fallback does not revalidate")
	}
	if err := os.Remove(png); err != nil {
		t.Fatal(err)
	}
	if rec := get(tag); rec.Code != http.StatusNotFound {
		t.Fatalf("removed fallback status=%d", rec.Code)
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

func BenchmarkSenderAvatarConditional(b *testing.B) {
	for _, fallback := range []bool{false, true} {
		name := "svg"
		if fallback {
			name = "png-fallback"
		}
		b.Run(name, func(b *testing.B) {
			dir := b.TempDir()
			a := &App{}
			a.setConfig(Config{SenderLogoDir: dir})
			svg, png := filepath.Join(dir, "github.svg"), filepath.Join(dir, "github.png")
			b.Cleanup(func() { removeSenderLogoCache(svg); removeSenderLogoCache(png) })
			content := "<svg><circle r='4'/></svg>"
			if fallback {
				content = "<svg><defs>" + strings.Repeat("<path d='M0 0h8v8z'/>", 200) + "</defs></svg>"
			}
			if err := os.WriteFile(svg, []byte(content), 0600); err != nil {
				b.Fatal(err)
			}
			if err := os.WriteFile(png, testAvatarPNG, 0600); err != nil {
				b.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/mail/sender-avatar?domain=notifications.mail.github.com&name=GitHub", nil)
			rec := httptest.NewRecorder()
			a.handleMailSenderAvatar(rec, req)
			if rec.Code != 200 || rec.Header().Get("ETag") == "" || fallback != (rec.Header().Get("Content-Type") == "image/png") {
				b.Fatal("bad initial response")
			}
			req.Header.Set("If-None-Match", "W/"+rec.Header().Get("ETag"))
			for b.Loop() {
				rec := httptest.NewRecorder()
				a.handleMailSenderAvatar(rec, req)
				if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
					b.Fatal("bad conditional response")
				}
			}
		})
	}
}

func TestSenderAvatarRevalidatesAtomicReplacementAndFallsBack(t *testing.T) {
	dir := t.TempDir()
	a := &App{}
	a.setConfig(Config{SenderLogoDir: dir})
	const url = "/api/mail/sender-avatar?domain=github.com"
	get := func(tag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("If-None-Match", tag)
		rec := httptest.NewRecorder()
		a.handleMailSenderAvatar(rec, req)
		return rec
	}
	svg, png, ico := filepath.Join(dir, "github.svg"), filepath.Join(dir, "github.png"), filepath.Join(dir, "github.ico")
	t.Cleanup(func() {
		for _, path := range []string{svg, png, ico} {
			removeSenderLogoCache(path)
		}
	})
	stamp := time.Unix(1600000000, 0)
	replace := func(path string, data []byte) {
		t.Helper()
		tmp := path + ".new"
		if err := os.WriteFile(tmp, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(tmp, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
	}
	replace(svg, []byte("<svg><circle r='4'/></svg>"))
	first := get("").Header().Get("ETag")
	if first == "" || get(first).Code != 304 {
		t.Fatal("initial logo did not revalidate")
	}
	replace(svg, []byte("<svg><circle r='5'/></svg>"))
	if rec := get(first); rec.Code != 200 || rec.Header().Get("ETag") == first || !strings.Contains(rec.Body.String(), "r=\"5\"") {
		t.Errorf("same-size replacement served stale logo, status=%d", rec.Code)
	}
	replace(svg, []byte("<svg/>"))
	icon := append([]byte{0, 0, 1, 0, 1, 0, 1, 1, 0, 0, 1, 0, 32, 0, byte(len(testAvatarPNG)), 0, 0, 0, 22, 0, 0, 0}, testAvatarPNG...)
	replace(ico, icon)
	damaged := bytes.Clone(testAvatarPNG)
	damaged[len(damaged)-1] ^= 1
	replace(png, damaged)
	rec := get("")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/x-icon" || !bytes.Equal(rec.Body.Bytes(), icon) {
		t.Errorf("damaged PNG prevented ICO fallback, status=%d", rec.Code)
	}
	replace(png, testAvatarPNG)
	if repaired := get(rec.Header().Get("ETag")); repaired.Code != 200 || !bytes.Equal(repaired.Body.Bytes(), testAvatarPNG) {
		t.Error("repaired PNG ignored")
	}
	replace(png, nil)
	replace(ico, icon[:22])
	if rec := get("*"); rec.Code != 404 {
		t.Errorf("bad logo candidates returned %d", rec.Code)
	}
}
