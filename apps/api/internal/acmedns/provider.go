package acmedns

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Names of the supported DNS-01 providers. The admin settings store these
// names, and the API accepts only these names.
const (
	providerCloudflare = "cloudflare"
	providerAliDNS     = "alidns"
	providerDNSPod     = "dnspod"
)

// dnsProvider writes the _acme-challenge TXT record for one domain. present
// returns a function that removes the record it created.
type dnsProvider interface {
	present(ctx context.Context, domain, value string) (func(context.Context) error, error)
}

// providerRegistry maps each provider name to a constructor. The constructor
// checks the token format, so a malformed token fails before the ACME account
// is touched.
var providerRegistry = map[string]func(token string) (dnsProvider, error){
	providerCloudflare: newCloudflareProvider,
	providerAliDNS:     newAliDNS,
	providerDNSPod:     newDNSPod,
}

// ProviderNames returns the supported DNS-01 provider names in sorted order.
func ProviderNames() []string {
	names := make([]string, 0, len(providerRegistry))
	for name := range providerRegistry {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// IsProvider reports whether name, ignoring case and surrounding spaces, is a
// supported DNS-01 provider.
func IsProvider(name string) bool {
	_, ok := providerRegistry[normalizeProvider(name)]
	return ok
}

// CheckToken reports whether token has the format that provider expects. It
// makes no network call. An unsupported provider name is also reported as an
// error.
func CheckToken(provider, token string) error {
	_, err := newDNSProvider(provider, token)
	return err
}

// UnsupportedProviderError is the error for a provider name outside the
// registry. The message lists the accepted names.
func UnsupportedProviderError() error {
	return fmt.Errorf("不支持的 DNS-01 服务商，可选：%s", strings.Join(ProviderNames(), "、"))
}

func newDNSProvider(provider, token string) (dnsProvider, error) {
	construct, ok := providerRegistry[normalizeProvider(provider)]
	if !ok {
		return nil, UnsupportedProviderError()
	}
	return construct(strings.TrimSpace(token))
}

func normalizeProvider(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// splitKeyPair splits an API token written as "ID:SECRET". Both parts must be
// non-empty, and the token must contain exactly one colon. format is the
// expected layout and appears in the error message.
func splitKeyPair(token, format string) (string, string, error) {
	id, secret, found := strings.Cut(token, ":")
	id = strings.TrimSpace(id)
	secret = strings.TrimSpace(secret)
	if !found || id == "" || secret == "" || strings.Contains(secret, ":") {
		return "", "", fmt.Errorf("DNS API Token 格式应为 %s", format)
	}
	return id, secret, nil
}

// zoneCandidates lists the names that could be the zone of domain, from the
// longest to the shortest. The bare top-level label is left out.
func zoneCandidates(domain string) []string {
	labels := strings.Split(domain, ".")
	candidates := make([]string, 0, len(labels))
	for i := 0; i < len(labels)-1; i++ {
		candidates = append(candidates, strings.Join(labels[i:], "."))
	}
	return candidates
}

// challengeName is the full name of the TXT record for domain.
func challengeName(domain string) string {
	return "_acme-challenge." + domain
}

// relativeRecordName is the record name relative to zone, for APIs that take a
// sub-domain label. For "www.example.com" in zone "example.com" it returns
// "_acme-challenge.www".
func relativeRecordName(domain, zone string) string {
	if domain == zone {
		return "_acme-challenge"
	}
	return "_acme-challenge." + strings.TrimSuffix(domain, "."+zone)
}

// rfc3986Escape percent-encodes s as the signed APIs require. Only the
// unreserved characters A-Z a-z 0-9 - _ . ~ are left as they are.
func rfc3986Escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// canonicalQuery sorts params by key and joins them as escaped key=value pairs.
func canonicalQuery(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, rfc3986Escape(k)+"="+rfc3986Escape(params[k]))
	}
	return strings.Join(parts, "&")
}

func hmacSHA256(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	return mac.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// randomHex returns n random bytes encoded as hex. It makes request nonces.
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func newProviderHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		// DNS APIs receive credentials or signed requests. Treat redirects as
		// provider responses so they cannot widen the request destination.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Provider responses are small JSON documents. Read one extra byte so callers
// can distinguish a complete response from one truncated at the safety limit.
const providerResponseLimit = 1 << 20

func readResponse(resp *http.Response) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, providerResponseLimit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > providerResponseLimit {
		return nil, fmt.Errorf("DNS provider response exceeds %d-byte limit", providerResponseLimit)
	}
	return body, nil
}

// zoneNotFoundError reports that the provider account has no zone for domain.
func zoneNotFoundError(provider, domain string) error {
	return fmt.Errorf("%s 中找不到域名 %s 所在的 zone，请确认域名已托管在该服务商，且 API 凭据有读取 DNS 的权限", provider, domain)
}
