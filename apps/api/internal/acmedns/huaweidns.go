package acmedns

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// huaweiDNSEndpoint is the Huawei Cloud DNS (v2 zones API) endpoint.
const huaweiDNSEndpoint = "https://dns.myhuaweicloud.com"

// huaweiDNS writes TXT records through the Huawei Cloud DNS v2 API. Requests
// are signed with SDK-HMAC-SHA256.
type huaweiDNS struct {
	ak       string
	sk       string
	endpoint string
	client   *http.Client
	now      func() time.Time
}

// newHuaweiDNS takes a token written as "AK:SK".
func newHuaweiDNS(token string) (dnsProvider, error) {
	ak, sk, err := splitKeyPair(token, "AK:SK")
	if err != nil {
		return nil, err
	}
	return &huaweiDNS{ak: ak, sk: sk, endpoint: huaweiDNSEndpoint, client: newProviderHTTPClient(), now: time.Now}, nil
}

// huaweiAuthorization returns the Authorization and X-Sdk-Date values for one
// request. The signed headers are host and x-sdk-date. The canonical URI always
// ends with "/", so a path without the slash signs the same as one with it.
func huaweiAuthorization(ak, sk, method, host, path string, params map[string]string, body []byte, ts time.Time) (string, string) {
	sdkDate := ts.UTC().Format("20060102T150405Z")
	if !strings.HasSuffix(path, "/") {
		path += "/"
	}
	signedHeaders := "host;x-sdk-date"
	canonicalHeaders := "host:" + host + "\n" + "x-sdk-date:" + sdkDate + "\n"
	canonicalRequest := method + "\n" + path + "\n" + canonicalQuery(params) + "\n" +
		canonicalHeaders + "\n" + signedHeaders + "\n" + sha256Hex(body)
	stringToSign := "SDK-HMAC-SHA256\n" + sdkDate + "\n" + sha256Hex([]byte(canonicalRequest))
	signature := hex.EncodeToString(hmacSHA256([]byte(sk), stringToSign))
	authorization := "SDK-HMAC-SHA256 Access=" + ak + ", SignedHeaders=" + signedHeaders + ", Signature=" + signature
	return authorization, sdkDate
}

// call sends one signed request. A non-2xx response becomes an error. A 2xx
// body is decoded into out when out is not nil.
func (h *huaweiDNS) call(ctx context.Context, method, path string, params map[string]string, body any, out any) error {
	var payload []byte
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = raw
	}
	u, err := url.Parse(h.endpoint)
	if err != nil {
		return err
	}
	auth, sdkDate := huaweiAuthorization(h.ak, h.sk, method, u.Host, path, params, payload, h.now())
	target := h.endpoint + path
	if q := canonicalQuery(params); q != "" {
		target += "?" + q
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", auth)
	req.Header.Set("X-Sdk-Date", sdkDate)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return fmt.Errorf("请求华为云 DNS 失败: %w", err)
	}
	defer resp.Body.Close()
	data, err := readResponse(resp)
	if err != nil {
		return fmt.Errorf("读取华为云 DNS 响应失败: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		var apiErr struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &apiErr)
		return fmt.Errorf("华为云 DNS 返回错误（HTTP %d）：%s %s", resp.StatusCode, apiErr.Code, apiErr.Message)
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// findZoneID returns the ID of the longest public zone that contains domain.
func (h *huaweiDNS) findZoneID(ctx context.Context, domain string) (string, error) {
	for _, candidate := range zoneCandidates(domain) {
		var resp struct {
			Zones []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"zones"`
		}
		params := map[string]string{"name": candidate, "type": "public"}
		if err := h.call(ctx, http.MethodGet, "/v2/zones", params, nil, &resp); err != nil {
			return "", fmt.Errorf("查询华为云 DNS 域名失败: %w", err)
		}
		for _, z := range resp.Zones {
			if z.ID != "" && strings.EqualFold(strings.TrimSuffix(z.Name, "."), candidate) {
				return z.ID, nil
			}
		}
	}
	return "", zoneNotFoundError("华为云 DNS", domain)
}

func (h *huaweiDNS) present(ctx context.Context, domain, value string) (func(context.Context) error, error) {
	zoneID, err := h.findZoneID(ctx, domain)
	if err != nil {
		return nil, err
	}
	// Huawei requires TXT values to be wrapped in double quotes.
	body := map[string]any{
		"name":    challengeName(domain) + ".",
		"type":    "TXT",
		"ttl":     300,
		"records": []string{`"` + value + `"`},
	}
	setPath := "/v2/zones/" + url.PathEscape(zoneID) + "/recordsets"
	var created struct {
		ID string `json:"id"`
	}
	if err := h.call(ctx, http.MethodPost, setPath, nil, body, &created); err != nil {
		return nil, fmt.Errorf("写入 DNS TXT 记录失败: %w", err)
	}
	if created.ID == "" {
		return nil, errors.New("华为云 DNS 没有返回记录集 ID")
	}
	recordPath := setPath + "/" + url.PathEscape(created.ID)
	remove := func(ctx context.Context) error {
		return h.call(ctx, http.MethodDelete, recordPath, nil, nil, nil)
	}
	return remove, nil
}
