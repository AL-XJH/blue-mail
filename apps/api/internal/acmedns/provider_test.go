package acmedns

import (
	"slices"
	"strings"
	"testing"
)

func TestProviderRegistryNames(t *testing.T) {
	want := []string{"alidns", "cloudflare", "dnspod", "huaweidns", "route53"}
	if got := ProviderNames(); !slices.Equal(got, want) {
		t.Fatalf("ProviderNames() = %v, want %v", got, want)
	}
	for _, name := range want {
		if !IsProvider(name) || !IsProvider(" "+strings.ToUpper(name)+" ") {
			t.Errorf("IsProvider(%q) = false", name)
		}
	}
	for _, bad := range []string{"", "aliyun", "tencent", "cloud flare"} {
		if IsProvider(bad) {
			t.Errorf("IsProvider(%q) = true", bad)
		}
	}
}

func TestKeyPairTokenFormat(t *testing.T) {
	badTokens := []string{"", "onlyid", "id:", ":secret", "a:b:c", " : "}
	cases := []struct {
		provider string
		valid    string
	}{
		{providerAliDNS, "LTAIexample:secretvalue"},
		{providerDNSPod, "AKIDexample:keyvalue"},
		{providerHuaweiDNS, "AKexample:SKvalue"},
		{providerRoute53, "AKIDEXAMPLE:wJalrXUtnFEMI"},
	}
	for _, c := range cases {
		if _, err := newDNSProvider(c.provider, c.valid); err != nil {
			t.Errorf("%s: 合法 Token 被拒绝: %v", c.provider, err)
		}
		for _, bad := range badTokens {
			if _, err := newDNSProvider(c.provider, bad); err == nil {
				t.Errorf("%s: 非法 Token %q 被接受", c.provider, bad)
			}
		}
	}
}

func TestCloudflareTokenNeedsValue(t *testing.T) {
	if _, err := newDNSProvider(providerCloudflare, "cf-token"); err != nil {
		t.Errorf("合法 Token 被拒绝: %v", err)
	}
	if _, err := newDNSProvider(providerCloudflare, "   "); err == nil {
		t.Error("空白 Token 被接受")
	}
}

func TestUnsupportedProviderMessageListsNames(t *testing.T) {
	_, err := newDNSProvider("aliyun", "id:secret")
	if err == nil {
		t.Fatal("未知服务商被接受")
	}
	for _, name := range ProviderNames() {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("错误信息没有列出 %s: %v", name, err)
		}
	}
}
