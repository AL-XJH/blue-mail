package app

import (
	"net"
	"testing"
)

func TestIsPublicUnicastIPRejectsEmbeddedIPv4AndReservedV6(t *testing.T) {
	blocked := []string{
		"::127.0.0.1", "::7f00:1", "::a00:5", "::ffff:0:7f00:1", "::ffff:0:a00:5",
		"100::1", "2001:db8::1", "fec0::1",
		"64:ff9b::7f00:1", "2002:7f00:1::1", "2001::1",
		"::ffff:127.0.0.1", "::1", "::", "127.0.0.1", "10.0.0.5", "169.254.169.254",
	}
	for _, raw := range blocked {
		if isPublicUnicastIP(net.ParseIP(raw)) {
			t.Errorf("%s 应被拦截", raw)
		}
	}
	allowed := []string{"8.8.8.8", "2606:4700:4700::1111", "::ffff:8.8.8.8"}
	for _, raw := range allowed {
		if !isPublicUnicastIP(net.ParseIP(raw)) {
			t.Errorf("%s 应放行", raw)
		}
	}
}
