package acmedns

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProviderRegistryNames(t *testing.T) {
	want := []string{"alidns", "cloudflare", "dnspod"}
	if got := ProviderNames(); !slices.Equal(got, want) {
		t.Fatalf("ProviderNames() = %v, want %v", got, want)
	}
	for _, name := range want {
		if !IsProvider(name) || !IsProvider(" "+strings.ToUpper(name)+" ") {
			t.Errorf("IsProvider(%q) = false", name)
		}
	}
	for _, bad := range []string{"", "aliyun", "tencent", "cloud flare", "huaweidns", "route53"} {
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

func TestReadResponseEnforcesCompleteResponseLimit(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{name: "at limit", body: strings.Repeat("x", providerResponseLimit)},
		{name: "over limit", body: strings.Repeat("x", providerResponseLimit+1), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{Body: io.NopCloser(strings.NewReader(tt.body))}
			got, err := readResponse(resp)
			if (err != nil) != tt.wantErr {
				t.Fatalf("readResponse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && len(got) != providerResponseLimit {
				t.Fatalf("readResponse() returned %d bytes, want %d", len(got), providerResponseLimit)
			}
		})
	}
}

func TestProviderHTTPClientDoesNotFollowRedirects(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Store(true)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, target.URL, http.StatusFound)
	}))
	defer source.Close()

	resp, err := newProviderHTTPClient().Get(source.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusFound)
	}
	if redirected.Load() {
		t.Fatal("provider client followed redirect to another server")
	}
}
