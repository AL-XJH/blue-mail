package acmedns

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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

// presentHTTP01 writes the key authorization to the webroot and returns a
// function that removes it. The write is followed by a local read-back check;
// the public probe only produces a warning through opts.Logf.
func presentHTTP01(ctx context.Context, webroot, domain, token, keyAuth string, logf func(string, ...any)) (func(context.Context) error, error) {
	webroot = strings.TrimSpace(webroot)
	if webroot == "" {
		return nil, errors.New("HTTP-01 需要服务端的 webroot 目录，当前配置为空")
	}
	path := HTTP01FilePath(webroot, token)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("创建 ACME 挑战目录失败: %w", err)
	}
	if err := os.WriteFile(path, []byte(keyAuth), 0o644); err != nil {
		return nil, fmt.Errorf("写入 ACME 挑战文件失败: %w", err)
	}
	remove := func(_ context.Context) error {
		err := os.Remove(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		_ = remove(context.Background())
		return nil, fmt.Errorf("读取 ACME 挑战文件失败: %w", err)
	}
	if strings.TrimSpace(string(body)) != keyAuth {
		_ = remove(context.Background())
		return nil, errors.New("ACME 挑战文件写入后自检失败：内容与 challenge 不一致")
	}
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
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), http01ProbeTimeout)
	defer cancel()
	url := "http://" + domain + "/.well-known/acme-challenge/" + token
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: http01ProbeTimeout}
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
