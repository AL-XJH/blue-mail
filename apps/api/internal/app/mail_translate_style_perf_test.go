package app

import (
	"fmt"
	"strings"
	"testing"
)

func TestTranslatedMailStylesRetainWrappingDecisions(t *testing.T) {
	styles := []string{
		"", "color:#AABBCC;font-family:Arial;height:20px",
		"WHITE-SPACE:NoWrAp;color:#ABC", "white-space:nowrap!important",
		"font-family:'nowrap text'; color:#ABC", "white-space:pre-wrap",
		"color:red;broken nowrap declaration", "width:20px;line-height:24px;height:20px",
		"height:0;height:100%;white-space:normal", "height:2REM;color:#ABC",
		"font-family:'中文';color:#ABC", "font-family:'中文';WHITE-SPACE:NOWRAP",
		"white-space:nowrap; font-family:'中文'", "font-family:Kelvin;white-space:normal",
		string([]byte{0xff, 'n', 'o', 'w', 'r', 'a', 'p'}),
	}
	for mask := 0; mask < 1<<6; mask++ {
		word := []byte("nowrap")
		for i := range word {
			if mask&(1<<i) != 0 {
				word[i] -= 'a' - 'A'
			}
		}
		styles = append(styles, "white-space:"+string(word)+"; color:#ABC")
	}
	for _, style := range styles {
		if got, want := translatedMailStyleNoWrap(style), strings.Contains(strings.ToLower(style), "nowrap"); got != want {
			t.Errorf("nowrap precheck=%t, want %t for %q", got, want, style)
		}
		for _, link := range []bool{false, true} {
			got := wrapTranslatedMailStyle(style, link)
			// Unrelated declarations stay verbatim, including case and spacing.
			lower := strings.ToLower(style)
			needsWrap := strings.Contains(lower, "nowrap") || link && strings.Contains(lower, "height")
			if !needsWrap && got != style {
				t.Errorf("unrelated style changed for link=%t: %q", link, style)
			}
			if strings.HasPrefix(lower, "white-space:nowrap; color:#abc") && !strings.Contains(got, "normal") {
				t.Errorf("nowrap was not relaxed: %q", style)
			}
			if style == "height:2REM;color:#ABC" && (strings.Contains(got, "auto") != link) {
				t.Errorf("fixed height decision changed for link=%t: %q", link, got)
			}
		}
	}
}

var translatedMailStyleSink string

func BenchmarkTranslatedMailTableStyles(b *testing.B) {
	base := "color:#AABBCC;background-color:#DDEEFF;border:1px solid #ABCDEF;font-family:Arial;font-size:12px;padding:4px 8px;text-align:left;vertical-align:top"
	for _, tc := range []struct {
		name, style string
		link        bool
	}{
		{"colored cell", base, false},
		{"nowrap cell", base + ";white-space:NoWrap", false},
		{"unicode cell", base + ";font-family:'中文'", false},
		{"fixed link", base + ";height:24px", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			styles := make([]string, 3000)
			for i := range styles {
				styles[i] = fmt.Sprintf("%s;--row:%d", tc.style, i)
			}
			b.ReportAllocs()
			for b.Loop() {
				for _, style := range styles {
					translatedMailStyleSink = wrapTranslatedMailStyle(style, tc.link)
				}
			}
		})
	}
}
