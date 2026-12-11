package app

import (
	"strings"

	"blue-mail-api/internal/acmedns"
)

// dnsProviderName normalizes a DNS-01 provider name from a request or from
// stored settings. It returns the registry error when the name is not one of
// acmedns.ProviderNames().
func dnsProviderName(name string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(name))
	if !acmedns.IsProvider(normalized) {
		return "", acmedns.UnsupportedProviderError()
	}
	return normalized, nil
}
