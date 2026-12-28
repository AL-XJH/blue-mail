package acmedns

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// aliDNSEndpoint is the AliDNS (阿里云云解析) RPC endpoint.
const aliDNSEndpoint = "https://alidns.aliyuncs.com/"

// aliDNSVersion is the API version sent with every AliDNS request.
const aliDNSVersion = "2015-01-09"

// aliDNS writes TXT records through the AliDNS RPC API. Each call is a GET
// request whose query string carries an HMAC-SHA1 signature (version 1.0).
type aliDNS struct {
	accessKeyID     string
	accessKeySecret string
	endpoint        string
	client          *http.Client
	now             func() time.Time
	nonce           func() (string, error)
}

// newAliDNS takes a token written as "AccessKeyId:AccessKeySecret".
func newAliDNS(token string) (dnsProvider, error) {
	id, secret, err := splitKeyPair(token, "AccessKeyId:AccessKeySecret")
	if err != nil {
		return nil, err
	}
	return &aliDNS{
		accessKeyID:     id,
		accessKeySecret: secret,
		endpoint:        aliDNSEndpoint,
		client:          newProviderHTTPClient(),
		now:             time.Now,
		nonce:           func() (string, error) { return randomHex(16) },
	}, nil
}

// aliStringToSign builds the string to sign for a GET request to "/".
func aliStringToSign(params map[string]string) string {
	return "GET&" + rfc3986Escape("/") + "&" + rfc3986Escape(canonicalQuery(params))
}

// aliSignature returns the RPC signature of params. params must not contain
// Signature. The HMAC key is the secret followed by "&".
func aliSignature(params map[string]string, secret string) string {
	mac := hmac.New(sha1.New, []byte(secret+"&"))
	mac.Write([]byte(aliStringToSign(params)))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// call sends one signed RPC request. A success body is decoded into out, which
// may be nil.
func (a *aliDNS) call(ctx context.Context, action string, params map[string]string, out any) error {
	nonce, err := a.nonce()
	if err != nil {
		return err
	}
	query := map[string]string{
		"AccessKeyId":      a.accessKeyID,
		"Action":           action,
		"Format":           "JSON",
		"SignatureMethod":  "HMAC-SHA1",
		"SignatureNonce":   nonce,
		"SignatureVersion": "1.0",
		"Timestamp":        a.now().UTC().Format("2006-01-02T15:04:05Z"),
		"Version":          aliDNSVersion,
	}
	for k, v := range params {
		query[k] = v
	}
	signature := aliSignature(query, a.accessKeySecret)
	target := a.endpoint + "?" + canonicalQuery(query) + "&Signature=" + rfc3986Escape(signature)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return errors.New("创建阿里云 DNS 请求失败")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		// net/http includes the full signed query in transport errors. These
		// errors are persisted as the last issuance error and shown to admins.
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
			if errors.Is(err, cause) {
				return fmt.Errorf("请求阿里云 DNS 失败: %w", cause)
			}
		}
		return errors.New("请求阿里云 DNS 失败，请检查网络连接")
	}
	defer resp.Body.Close()
	data, err := readResponse(resp)
	if err != nil {
		return fmt.Errorf("读取阿里云 DNS 响应失败: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		var apiErr struct {
			Code    string `json:"Code"`
			Message string `json:"Message"`
		}
		_ = json.Unmarshal(data, &apiErr)
		return fmt.Errorf("阿里云 DNS 返回错误（HTTP %d）：%s %s", resp.StatusCode, apiErr.Code, apiErr.Message)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// findZone returns the longest parent of domain that AliDNS hosts as a zone.
func (a *aliDNS) findZone(ctx context.Context, domain string) (string, error) {
	for _, candidate := range zoneCandidates(domain) {
		var resp struct {
			Domains struct {
				Domain []struct {
					DomainName string `json:"DomainName"`
				} `json:"Domain"`
			} `json:"Domains"`
		}
		params := map[string]string{"KeyWord": candidate, "SearchMode": "EXACT", "PageSize": "20"}
		if err := a.call(ctx, "DescribeDomains", params, &resp); err != nil {
			return "", fmt.Errorf("查询阿里云 DNS 域名失败: %w", err)
		}
		for _, d := range resp.Domains.Domain {
			if strings.EqualFold(strings.TrimSpace(d.DomainName), candidate) {
				return candidate, nil
			}
		}
	}
	return "", zoneNotFoundError("阿里云 DNS", domain)
}

func (a *aliDNS) present(ctx context.Context, domain, value string) (func(context.Context) error, error) {
	zone, err := a.findZone(ctx, domain)
	if err != nil {
		return nil, err
	}
	var rec struct {
		RecordID string `json:"RecordId"`
	}
	params := map[string]string{
		"DomainName": zone,
		"RR":         relativeRecordName(domain, zone),
		"Type":       "TXT",
		"Value":      value,
		"TTL":        "600",
	}
	if err := a.call(ctx, "AddDomainRecord", params, &rec); err != nil {
		return nil, fmt.Errorf("写入 DNS TXT 记录失败: %w", err)
	}
	if rec.RecordID == "" {
		return nil, errors.New("阿里云 DNS 没有返回记录 ID")
	}
	remove := func(ctx context.Context) error {
		return a.call(ctx, "DeleteDomainRecord", map[string]string{"RecordId": rec.RecordID}, nil)
	}
	return remove, nil
}
