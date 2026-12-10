package acmedns

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// cloudflareAPIBase is the root of the Cloudflare v4 API.
const cloudflareAPIBase = "https://api.cloudflare.com/client/v4"

// cloudflareDNS creates and deletes DNS-01 TXT records through the Cloudflare
// API. The token is sent only in the Authorization header.
type cloudflareDNS struct {
	token   string
	baseURL string
	client  *http.Client
}

// newCloudflareProvider takes a Cloudflare API token with Zone:Read and DNS:Edit
// permission. Cloudflare tokens have no key-pair format, so only emptiness is
// checked here.
func newCloudflareProvider(token string) (dnsProvider, error) {
	if token == "" {
		return nil, errors.New("DNS API Token 为空")
	}
	return newCloudflareDNS(token), nil
}

func newCloudflareDNS(token string) *cloudflareDNS {
	return &cloudflareDNS{
		token:   token,
		baseURL: cloudflareAPIBase,
		client:  &http.Client{Timeout: 30 * time.Second},
	}
}

// cfError is one entry of the errors array in a Cloudflare response.
type cfError struct {
	Message string `json:"message"`
}

// cfEnvelope is the wrapper that every Cloudflare v4 endpoint returns.
type cfEnvelope struct {
	Success bool            `json:"success"`
	Errors  []cfError       `json:"errors"`
	Result  json.RawMessage `json:"result"`
}

type cfZone struct {
	ID string `json:"id"`
}

type cfRecord struct {
	ID string `json:"id"`
}

// do sends one API request. When out is not nil, it decodes the result field
// into out. A non-success response becomes an error that carries Cloudflare's
// first message and the HTTP status.
func (c *cloudflareDNS) do(ctx context.Context, method, path string, body, out any) error {
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("请求 Cloudflare 失败: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("读取 Cloudflare 响应失败: %w", err)
	}
	var env cfEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("Cloudflare 返回了无法解析的响应（HTTP %d）", resp.StatusCode)
	}
	if resp.StatusCode/100 != 2 || !env.Success {
		msg := "无详细信息"
		if len(env.Errors) > 0 {
			msg = env.Errors[0].Message
		}
		return fmt.Errorf("Cloudflare 返回错误（HTTP %d）：%s", resp.StatusCode, msg)
	}
	if out != nil && len(env.Result) > 0 {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

// zoneID returns the ID of the active Cloudflare zone that contains domain. It
// tries the domain itself and then each parent name, from longest to shortest,
// and it stops before a bare top-level label.
func (c *cloudflareDNS) zoneID(ctx context.Context, domain string) (string, error) {
	labels := strings.Split(domain, ".")
	for i := 0; i < len(labels)-1; i++ {
		name := strings.Join(labels[i:], ".")
		q := url.Values{}
		q.Set("name", name)
		q.Set("status", "active")
		var zones []cfZone
		if err := c.do(ctx, http.MethodGet, "/zones?"+q.Encode(), nil, &zones); err != nil {
			return "", fmt.Errorf("查询 Cloudflare zone 失败: %w", err)
		}
		if len(zones) > 0 && zones[0].ID != "" {
			return zones[0].ID, nil
		}
	}
	return "", errors.New("Cloudflare 中找不到该域名所在的 zone，请确认域名已托管在 Cloudflare，且 API Token 有 Zone:Read 权限")
}

// present creates the TXT record _acme-challenge.<domain> with the given value.
// It returns a function that deletes the record.
func (c *cloudflareDNS) present(ctx context.Context, domain, value string) (func(context.Context) error, error) {
	zoneID, err := c.zoneID(ctx, domain)
	if err != nil {
		return nil, err
	}
	name := "_acme-challenge." + domain
	body := map[string]any{"type": "TXT", "name": name, "content": value, "ttl": 120}
	var rec cfRecord
	if err := c.do(ctx, http.MethodPost, "/zones/"+url.PathEscape(zoneID)+"/dns_records", body, &rec); err != nil {
		return nil, fmt.Errorf("写入 DNS TXT 记录失败: %w", err)
	}
	if rec.ID == "" {
		return nil, errors.New("Cloudflare 没有返回 DNS 记录 ID")
	}
	recordPath := "/zones/" + url.PathEscape(zoneID) + "/dns_records/" + url.PathEscape(rec.ID)
	remove := func(ctx context.Context) error {
		return c.do(ctx, http.MethodDelete, recordPath, nil, nil)
	}
	return remove, nil
}
