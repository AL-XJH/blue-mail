package acmedns

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The two challenges this package can complete. DNS-01 writes a TXT record
// through a provider API; HTTP-01 writes a file under a webroot that the same
// host serves on port 80.
const (
	ChallengeDNS01  = "dns-01"
	ChallengeHTTP01 = "http-01"
)

// http01ProbeTimeout bounds the optional reachability probe that runs before
// the challenge is submitted. A failed probe is only a warning: on hosts behind
// hairpin-NAT the public URL can be unreachable from inside while the CA still
// reaches it.
const http01ProbeTimeout = 5 * time.Second

var lookupHTTP01IPs = net.DefaultResolver.LookupIP

// NormalizeChallenge accepts "", "dns-01" and "http-01". An empty value means
// DNS-01, which keeps settings written before HTTP-01 existed working.
func NormalizeChallenge(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ChallengeDNS01:
		return ChallengeDNS01, nil
	case ChallengeHTTP01:
		return ChallengeHTTP01, nil
	}
	return "", fmt.Errorf("不支持的 ACME 验证方式 %q，可选 dns-01 或 http-01", raw)
}

// HTTP01FilePath is where the token file for the HTTP-01 challenge lives under
// webroot. nginx serves <webroot>/.well-known/acme-challenge/ on port 80.
func HTTP01FilePath(webroot, token string) string {
	return filepath.Join(webroot, ".well-known", "acme-challenge", token)
}

var http01TokenPattern = regexp.MustCompile("^[A-Za-z0-9_-]+$")

// presentHTTP01 writes the key authorization to the webroot and returns a
// function that removes it. The write is followed by a local read-back check;
// the public probe only produces a warning through opts.Logf.
func presentHTTP01(ctx context.Context, webroot, domain, token, keyAuth string, logf func(string, ...any)) (func(context.Context) error, error) {
	webroot = strings.TrimSpace(webroot)
	if webroot == "" {
		return nil, errors.New("HTTP-01 需要服务端的 webroot 目录，当前配置为空")
	}
	if !http01TokenPattern.MatchString(token) {
		return nil, errors.New("HTTP-01 挑战标识无效")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(webroot, 0o755); err != nil {
		return nil, fmt.Errorf("创建 ACME webroot 失败: %w", err)
	}
	root, err := os.OpenRoot(webroot)
	if err != nil {
		return nil, fmt.Errorf("打开 ACME webroot 失败: %w", err)
	}
	path := HTTP01FilePath("", token)
	if err := root.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		root.Close()
		return nil, fmt.Errorf("创建 ACME 挑战目录失败: %w", err)
	}
	// Never truncate a file owned by a concurrent order. Keep the descriptor
	// open until cleanup so a replacement cannot reuse the original inode.
	file, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		root.Close()
		return nil, fmt.Errorf("创建 ACME 挑战文件失败: %w", err)
	}
	cleanup := sync.OnceValue(func() error {
		defer root.Close()
		original, statErr := file.Stat()
		current, err := root.Lstat(path)
		closeErr := file.Close()
		if statErr != nil {
			return statErr
		}
		if errors.Is(err, os.ErrNotExist) {
			return closeErr
		}
		if err != nil {
			return err
		}
		if !os.SameFile(original, current) {
			return closeErr
		}
		if err := root.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return closeErr
	})
	if _, err := file.WriteString(keyAuth); err != nil {
		_ = cleanup()
		return nil, fmt.Errorf("写入 ACME 挑战文件失败: %w", err)
	}
	body, err := root.ReadFile(path)
	if err != nil {
		_ = cleanup()
		return nil, fmt.Errorf("读取 ACME 挑战文件失败: %w", err)
	}
	if string(body) != keyAuth {
		_ = cleanup()
		return nil, errors.New("ACME 挑战文件写入后自检失败：内容与 challenge 不一致")
	}
	remove := func(context.Context) error { return cleanup() }
	if logf != nil {
		if err := probeHTTP01(ctx, domain, token, keyAuth); err != nil {
			logf("HTTP-01 公网预检未通过（不阻断，交给 CA 判定）：%v；请确认 %s 的 A/AAAA 记录指向本机且 80 端口对外开放", err, domain)
		}
	}
	return remove, nil
}

// probeHTTP01 fetches the challenge URL through public DNS. It is advisory
// only: hairpin NAT or a firewall that allows the CA but not the host itself
// would fail here while issuance still succeeds.
func probeHTTP01(ctx context.Context, domain, token, keyAuth string) error {
	return probeHTTP01With(ctx, domain, token, keyAuth, lookupHTTP01IPs, nil)
}

func probeHTTP01With(ctx context.Context, domain, token, keyAuth string, lookup func(context.Context, string, string) ([]net.IP, error), dial func(context.Context, string, string) (net.Conn, error)) error {
	probeCtx, cancel := context.WithTimeout(ctx, http01ProbeTimeout)
	defer cancel()
	domain = strings.TrimSpace(domain)
	if domain == "" || strings.ContainsAny(domain, "/\\?#@") {
		return errors.New("invalid HTTP-01 domain")
	}
	ip, err := netip.ParseAddr(domain)
	var ips []net.IP
	if err == nil {
		ips = []net.IP{net.IP(ip.AsSlice())}
	} else {
		ips, err = lookup(probeCtx, "ip", domain)
		if err != nil {
			return err
		}
	}
	if len(ips) == 0 {
		return errors.New("HTTP-01 domain resolved without usable addresses")
	}
	for _, candidate := range ips {
		if !isPublicHTTP01IP(candidate) {
			return errors.New("private or local HTTP-01 domains are not allowed")
		}
	}
	return fetchHTTP01(probeCtx, domain, token, keyAuth, func(ctx context.Context, network, address string) (net.Conn, error) {
		if dial != nil {
			return dial(ctx, network, address)
		}
		_, port, splitErr := net.SplitHostPort(address)
		if splitErr != nil {
			return nil, splitErr
		}
		dialer := &net.Dialer{Timeout: http01ProbeTimeout}
		var lastErr error
		for _, candidate := range ips {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(candidate.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	})
}

// CheckHTTP01 verifies a fresh, short-lived file without placing an ACME order.
// A container's own port 80 proves nothing about a remapped host port. In that
// case only a successful read via the configured public hostname counts.
func CheckHTTP01(ctx context.Context, webroot, domain string, direct bool) error {
	return checkHTTP01(ctx, webroot, domain, direct, lookupHTTP01IPs, nil)
}

func checkHTTP01(ctx context.Context, webroot, domain string, direct bool, lookup func(context.Context, string, string) ([]net.IP, error), dial func(context.Context, string, string) (net.Conn, error)) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	token, proof := "check-"+rand.Text(), rand.Text()
	remove, err := presentHTTP01(ctx, webroot, domain, token, proof, nil)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, remove(ctx)) }()
	if !direct {
		return probeHTTP01With(ctx, domain, token, proof, lookup, dial)
	}
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	// Keep the virtual host, but never resolve or dial it for a local check.
	return fetchHTTP01(ctx, domain, token, proof, func(ctx context.Context, network, _ string) (net.Conn, error) {
		conn, err := dial(ctx, network, "127.0.0.1:80")
		if err != nil {
			return dial(ctx, network, "[::1]:80")
		}
		return conn, nil
	})
}

func fetchHTTP01(ctx context.Context, host, token, keyAuth string, dial func(context.Context, string, string) (net.Conn, error)) error {
	if parsed, err := netip.ParseAddr(host); err == nil && parsed.Is6() {
		host = "[" + host + "]"
	}
	target := &url.URL{Scheme: "http", Host: host, Path: "/.well-known/acme-challenge/" + url.PathEscape(token)}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return err
	}
	transport := &http.Transport{Proxy: nil, DialContext: dial}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: http01ProbeTimeout, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("返回 HTTP %d", resp.StatusCode)
	}
	if strings.TrimSpace(string(body)) != keyAuth {
		return errors.New("响应内容与 challenge 不一致")
	}
	return nil
}

func isPublicHTTP01IP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	for _, value := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"64:ff9b::/96", "64:ff9b:1::/48", "2002::/16", "2001::/32",
		"::/96", "::ffff:0:0:0/96", "100::/64", "2001:db8::/32", "fec0::/10",
	} {
		prefix, _ := netip.ParsePrefix(value)
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}
