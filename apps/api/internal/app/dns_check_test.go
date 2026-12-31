package app

import (
	"context"
	"net"
	"testing"
)

func spfFakeLookups(t *testing.T) (*spfLookup, *int) {
	t.Helper()
	calls := 0
	txt := map[string][]string{
		"example.com":        {"v=spf1 a mx include:_spf.relay.example -all"},
		"_spf.relay.example": {"v=spf1 ip4:203.0.113.0/24 -all"},
		"other.example":      {"v=spf1 include:_spf.relay.example -all"},
	}
	hosts := map[string][]net.IP{
		"example.com":     {net.ParseIP("198.51.100.9")},
		"mail.example":    {net.ParseIP("198.51.100.9")},
		"mx1.example.com": {net.ParseIP("198.51.100.20")},
	}
	lookups := &spfLookup{
		txt: func(ctx context.Context, name string) ([]string, error) {
			calls++
			return txt[name], nil
		},
		mx: func(ctx context.Context, name string) ([]*net.MX, error) {
			calls++
			return []*net.MX{{Host: "mx1.example.com."}}, nil
		},
		ips: func(ctx context.Context, name string) ([]net.IP, error) {
			calls++
			return hosts[name], nil
		},
	}
	return lookups, &calls
}

func TestSPFCheckStatusVerifiesLocalHostAuthorization(t *testing.T) {
	ctx := context.Background()
	local := []net.IP{net.ParseIP("203.0.113.7")}

	lookups, _ := spfFakeLookups(t)
	status := spfCheckStatus(ctx, lookups, []string{"v=spf1 -all"}, "域名 SPF", "mail.example", "mail.example", local)
	if status.OK {
		t.Fatalf("expected rejection when SPF does not cover local IP, got %+v", status)
	}

	lookups, _ = spfFakeLookups(t)
	status = spfCheckStatus(ctx, lookups, []string{"v=spf1 include:_spf.relay.example -all"}, "域名 SPF", "mail.example", "mail.example", local)
	if !status.OK {
		t.Fatalf("expected include chain to authorize local IP, got %+v", status)
	}

	// a/mx 机制解析出的主机地址与发信地址重合也算授权。
	lookups, _ = spfFakeLookups(t)
	status = spfCheckStatus(ctx, lookups, []string{"v=spf1 mx -all"}, "域名 SPF", "mail.example", "mail.example", []net.IP{net.ParseIP("198.51.100.20")})
	if !status.OK {
		t.Fatalf("expected mx mechanism to authorize local IP, got %+v", status)
	}

	// 解析不到发信主机的地址时不能说「通过」，也不能硬判来源异常。
	lookups, _ = spfFakeLookups(t)
	status = spfCheckStatus(ctx, lookups, []string{"v=spf1 a -all"}, "域名 SPF", "mail.example", "mail.example", nil)
	if status.OK || status.Message != "域名 SPF记录存在，但无法解析发信主机 mail.example 的地址，无法确认是否授权本机" {
		t.Fatalf("unexpected status for unknown local IP: %+v", status)
	}

	// exists/ptr 这类机制无法静态求值，结论只能是「人工核对」。
	lookups, _ = spfFakeLookups(t)
	status = spfCheckStatus(ctx, lookups, []string{"v=spf1 exists:%{i}.spf.example -all"}, "域名 SPF", "mail.example", "mail.example", local)
	if status.OK || status.Message == "" {
		t.Fatalf("expected unresolved mechanism to be reported, got %+v", status)
	}
}

func TestDMARCCheckStatusRejectsNonePolicy(t *testing.T) {
	cases := []struct {
		records []string
		ok      bool
	}{
		{[]string{"v=DMARC1; p=none; rua=mailto:d@example.com"}, false},
		{[]string{"v=DMARC1; p=quarantine"}, true},
		{[]string{"v=DMARC1; p=REJECT"}, true},
		{[]string{"v=DMARC1; rua=mailto:d@example.com"}, false},
		{[]string{"v=spf1 -all"}, false},
		{nil, false},
	}
	for _, c := range cases {
		if got := dmarcCheckStatus(c.records); got.OK != c.ok {
			t.Fatalf("dmarcCheckStatus(%v) = %+v, want ok=%v", c.records, got, c.ok)
		}
	}
}
