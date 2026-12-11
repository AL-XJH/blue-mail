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
	"strconv"
	"strings"
	"time"
)

// dnspodEndpoint is the DNSPod API 3.0 endpoint on Tencent Cloud.
const dnspodEndpoint = "https://dnspod.tencentcloudapi.com/"

const (
	// dnspodService is the service name in the TC3 credential scope.
	dnspodService = "dnspod"
	// dnspodVersion is the API version sent in X-TC-Version.
	dnspodVersion = "2021-03-23"
	// dnspodTTL is the TXT record TTL in seconds.
	dnspodTTL = 600
)

// dnspodClient writes TXT records through the DNSPod API 3.0. Every request is
// a POST with a JSON body, signed with TC3-HMAC-SHA256.
type dnspodClient struct {
	secretID  string
	secretKey string
	endpoint  string
	client    *http.Client
	now       func() time.Time
}

// newDNSPod takes a token written as "SecretId:SecretKey".
func newDNSPod(token string) (dnsProvider, error) {
	id, key, err := splitKeyPair(token, "SecretId:SecretKey")
	if err != nil {
		return nil, err
	}
	return &dnspodClient{
		secretID:  id,
		secretKey: key,
		endpoint:  dnspodEndpoint,
		client:    newProviderHTTPClient(),
		now:       time.Now,
	}, nil
}

// tc3Authorization returns the Authorization header for one DNSPod request. The
// request is a POST to "/" with a JSON payload. The signed headers are
// content-type, host and x-tc-action.
func tc3Authorization(secretID, secretKey, host, action string, payload []byte, ts time.Time) string {
	date := ts.UTC().Format("2006-01-02")
	signedHeaders := "content-type;host;x-tc-action"
	canonicalHeaders := "content-type:application/json; charset=utf-8\n" +
		"host:" + host + "\n" +
		"x-tc-action:" + strings.ToLower(action) + "\n"
	// Method, URI, empty query string, canonical headers (each ends in a
	// newline), a blank line, signed header names, and the payload hash.
	canonicalRequest := "POST\n/\n\n" + canonicalHeaders + "\n" + signedHeaders + "\n" + sha256Hex(payload)
	credentialScope := date + "/" + dnspodService + "/tc3_request"
	stringToSign := "TC3-HMAC-SHA256\n" +
		strconv.FormatInt(ts.Unix(), 10) + "\n" +
		credentialScope + "\n" +
		sha256Hex([]byte(canonicalRequest))
	secretDate := hmacSHA256([]byte("TC3"+secretKey), date)
	secretService := hmacSHA256(secretDate, dnspodService)
	secretSigning := hmacSHA256(secretService, "tc3_request")
	signature := hex.EncodeToString(hmacSHA256(secretSigning, stringToSign))
	return "TC3-HMAC-SHA256 Credential=" + secretID + "/" + credentialScope +
		", SignedHeaders=" + signedHeaders + ", Signature=" + signature
}

// call sends one signed API request and decodes the response body into out. An
// error object in the response becomes a Go error.
func (d *dnspodClient) call(ctx context.Context, action string, params map[string]any, out any) error {
	payload, err := json.Marshal(params)
	if err != nil {
		return err
	}
	u, err := url.Parse(d.endpoint)
	if err != nil {
		return err
	}
	ts := d.now().UTC()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", tc3Authorization(d.secretID, d.secretKey, u.Host, action, payload, ts))
	req.Header.Set("X-TC-Action", action)
	req.Header.Set("X-TC-Version", dnspodVersion)
	req.Header.Set("X-TC-Timestamp", strconv.FormatInt(ts.Unix(), 10))
	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("请求 DNSPod 失败: %w", err)
	}
	defer resp.Body.Close()
	data, err := readResponse(resp)
	if err != nil {
		return fmt.Errorf("读取 DNSPod 响应失败: %w", err)
	}
	var envelope struct {
		Response struct {
			Error *struct {
				Code    string `json:"Code"`
				Message string `json:"Message"`
			} `json:"Error"`
		} `json:"Response"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return fmt.Errorf("DNSPod 返回了无法解析的响应（HTTP %d）", resp.StatusCode)
	}
	if e := envelope.Response.Error; e != nil {
		return fmt.Errorf("DNSPod 返回错误（HTTP %d）：%s %s", resp.StatusCode, e.Code, e.Message)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("DNSPod 返回错误（HTTP %d）", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// findZone returns the longest parent of domain that the DNSPod account hosts.
func (d *dnspodClient) findZone(ctx context.Context, domain string) (string, error) {
	for _, candidate := range zoneCandidates(domain) {
		var resp struct {
			Response struct {
				DomainList []struct {
					Name string `json:"Name"`
				} `json:"DomainList"`
			} `json:"Response"`
		}
		params := map[string]any{"Keyword": candidate, "Limit": 100}
		if err := d.call(ctx, "DescribeDomainList", params, &resp); err != nil {
			return "", fmt.Errorf("查询 DNSPod 域名失败: %w", err)
		}
		for _, item := range resp.Response.DomainList {
			if strings.EqualFold(strings.TrimSpace(item.Name), candidate) {
				return candidate, nil
			}
		}
	}
	return "", zoneNotFoundError("DNSPod", domain)
}

func (d *dnspodClient) present(ctx context.Context, domain, value string) (func(context.Context) error, error) {
	zone, err := d.findZone(ctx, domain)
	if err != nil {
		return nil, err
	}
	var created struct {
		Response struct {
			RecordID int64 `json:"RecordId"`
		} `json:"Response"`
	}
	params := map[string]any{
		"Domain":     zone,
		"SubDomain":  relativeRecordName(domain, zone),
		"RecordType": "TXT",
		"RecordLine": "默认",
		"Value":      value,
		"TTL":        dnspodTTL,
	}
	if err := d.call(ctx, "CreateRecord", params, &created); err != nil {
		return nil, fmt.Errorf("写入 DNS TXT 记录失败: %w", err)
	}
	recordID := created.Response.RecordID
	if recordID == 0 {
		return nil, errors.New("DNSPod 没有返回记录 ID")
	}
	remove := func(ctx context.Context) error {
		return d.call(ctx, "DeleteRecord", map[string]any{"Domain": zone, "RecordId": recordID}, nil)
	}
	return remove, nil
}
