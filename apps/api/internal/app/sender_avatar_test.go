package app

import (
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
}
