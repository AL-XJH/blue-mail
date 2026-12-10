package app

import (
	"slices"
	"strings"
	"testing"

	"blue-mail-api/internal/acmedns"
)

// The handler's DNS provider whitelist is the acmedns registry. This test keeps
// the list of names fixed, so adding or removing a provider is a deliberate
// change. Every name is accepted in any case, and any other name is rejected
// with an error that lists the registered names.
func TestDomainCertificateProviderWhitelistMatchesRegistry(t *testing.T) {
	names := acmedns.ProviderNames()
	if want := []string{"alidns", "cloudflare", "dnspod", "huaweidns", "route53"}; !slices.Equal(names, want) {
		t.Fatalf("注册的服务商 = %v, want %v", names, want)
	}
	for _, name := range names {
		got, err := dnsProviderName("  " + strings.ToUpper(name) + " ")
		if err != nil {
			t.Fatalf("%s 被拒绝: %v", name, err)
		}
		if got != name {
			t.Fatalf("dnsProviderName 返回 %q, want %q", got, name)
		}
	}
	for _, bad := range []string{"", "aliyun", "cloudflare-dns"} {
		if _, err := dnsProviderName(bad); err == nil {
			t.Fatalf("%q 被接受", bad)
		} else {
			for _, name := range names {
				if !strings.Contains(err.Error(), name) {
					t.Fatalf("错误信息没有列出 %s: %v", name, err)
				}
			}
		}
	}
}
