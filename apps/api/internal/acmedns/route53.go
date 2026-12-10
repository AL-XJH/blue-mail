package acmedns

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	route53Endpoint = "https://route53.amazonaws.com"
	// route53Region is fixed because Route53 is a global service that SigV4
	// signs under us-east-1.
	route53Region  = "us-east-1"
	route53Service = "route53"
	route53APIPath = "/2013-04-01"
	route53XMLNS   = "https://route53.amazonaws.com/doc/2013-04-01/"
)

// route53 writes TXT records through the Route53 REST API. Requests are signed
// with AWS Signature Version 4.
type route53 struct {
	accessKeyID string
	secretKey   string
	endpoint    string
	client      *http.Client
	now         func() time.Time
}

// newRoute53 takes a token written as "AccessKeyId:SecretAccessKey".
func newRoute53(token string) (dnsProvider, error) {
	id, secret, err := splitKeyPair(token, "AccessKeyId:SecretAccessKey")
	if err != nil {
		return nil, err
	}
	return &route53{
		accessKeyID: id,
		secretKey:   secret,
		endpoint:    route53Endpoint,
		client:      newProviderHTTPClient(),
		now:         time.Now,
	}, nil
}

// sigV4Signature returns the hex signature of canonicalRequest. date is the
// YYYYMMDD credential date, and amzDate is the YYYYMMDDTHHMMSSZ request time.
func sigV4Signature(secretKey, date, region, service, amzDate, canonicalRequest string) string {
	scope := date + "/" + region + "/" + service + "/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonicalRequest))
	kDate := hmacSHA256([]byte("AWS4"+secretKey), date)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "aws4_request")
	return hex.EncodeToString(hmacSHA256(kSigning, stringToSign))
}

// sigV4Authorization returns the Authorization and X-Amz-Date values for one
// request. The signed headers are content-type, host and x-amz-date. body is
// hashed as the payload.
func sigV4Authorization(accessKeyID, secretKey, region, service, method, host, path string,
	params map[string]string, contentType string, body []byte, ts time.Time) (string, string) {
	amzDate := ts.UTC().Format("20060102T150405Z")
	date := ts.UTC().Format("20060102")
	signedHeaders := "content-type;host;x-amz-date"
	canonicalHeaders := "content-type:" + contentType + "\n" + "host:" + host + "\n" + "x-amz-date:" + amzDate + "\n"
	canonicalRequest := method + "\n" + path + "\n" + canonicalQuery(params) + "\n" +
		canonicalHeaders + "\n" + signedHeaders + "\n" + sha256Hex(body)
	scope := date + "/" + region + "/" + service + "/aws4_request"
	signature := sigV4Signature(secretKey, date, region, service, amzDate, canonicalRequest)
	authorization := "AWS4-HMAC-SHA256 Credential=" + accessKeyID + "/" + scope +
		", SignedHeaders=" + signedHeaders + ", Signature=" + signature
	return authorization, amzDate
}

// call sends one signed request. A 2xx XML body is decoded into out when out
// is not nil.
func (r *route53) call(ctx context.Context, method, path string, params map[string]string, body []byte, out any) error {
	u, err := url.Parse(r.endpoint)
	if err != nil {
		return err
	}
	auth, amzDate := sigV4Authorization(r.accessKeyID, r.secretKey, route53Region, route53Service,
		method, u.Host, path, params, "text/xml", body, r.now())
	target := r.endpoint + path
	if q := canonicalQuery(params); q != "" {
		target += "?" + q
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/xml")
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("Authorization", auth)
	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("请求 Route53 失败: %w", err)
	}
	defer resp.Body.Close()
	data, err := readResponse(resp)
	if err != nil {
		return fmt.Errorf("读取 Route53 响应失败: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		var apiErr struct {
			Code    string `xml:"Error>Code"`
			Message string `xml:"Error>Message"`
		}
		_ = xml.Unmarshal(data, &apiErr)
		return fmt.Errorf("Route53 返回错误（HTTP %d）：%s %s", resp.StatusCode, apiErr.Code, apiErr.Message)
	}
	if out != nil {
		return xml.Unmarshal(data, out)
	}
	return nil
}

// findZoneID returns the ID of the longest public hosted zone that contains
// domain. The ID has the "/hostedzone/" prefix removed.
func (r *route53) findZoneID(ctx context.Context, domain string) (string, error) {
	for _, candidate := range zoneCandidates(domain) {
		var resp struct {
			Zones []struct {
				ID     string `xml:"Id"`
				Name   string `xml:"Name"`
				Config struct {
					Private bool `xml:"PrivateZone"`
				} `xml:"Config"`
			} `xml:"HostedZones>HostedZone"`
		}
		params := map[string]string{"dnsname": candidate, "maxitems": "10"}
		if err := r.call(ctx, http.MethodGet, route53APIPath+"/hostedzonesbyname", params, nil, &resp); err != nil {
			return "", fmt.Errorf("查询 Route53 zone 失败: %w", err)
		}
		for _, z := range resp.Zones {
			if z.Config.Private || z.ID == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSuffix(z.Name, "."), candidate) {
				return strings.TrimPrefix(z.ID, "/hostedzone/"), nil
			}
		}
	}
	return "", zoneNotFoundError("AWS Route53", domain)
}

func (r *route53) present(ctx context.Context, domain, value string) (func(context.Context) error, error) {
	zoneID, err := r.findZoneID(ctx, domain)
	if err != nil {
		return nil, err
	}
	path := route53APIPath + "/hostedzone/" + url.PathEscape(zoneID) + "/rrset/"
	name := challengeName(domain) + "."
	if err := r.change(ctx, path, "UPSERT", name, value); err != nil {
		return nil, fmt.Errorf("写入 DNS TXT 记录失败: %w", err)
	}
	remove := func(ctx context.Context) error {
		return r.change(ctx, path, "DELETE", name, value)
	}
	return remove, nil
}

// change sends one ChangeResourceRecordSets request for a single TXT record.
func (r *route53) change(ctx context.Context, path, action, name, value string) error {
	return r.call(ctx, http.MethodPost, path, nil, route53ChangeXML(action, name, value), nil)
}

// route53ChangeXML builds the ChangeResourceRecordSets body for one TXT record.
// Route53 requires TXT values to be wrapped in double quotes.
func route53ChangeXML(action, name, value string) []byte {
	var buf bytes.Buffer
	buf.WriteString(`<ChangeResourceRecordSetsRequest xmlns="` + route53XMLNS + `"><ChangeBatch><Changes><Change><Action>`)
	buf.WriteString(action)
	buf.WriteString(`</Action><ResourceRecordSet><Name>`)
	_ = xml.EscapeText(&buf, []byte(name))
	buf.WriteString(`</Name><Type>TXT</Type><TTL>300</TTL><ResourceRecords><ResourceRecord><Value>`)
	_ = xml.EscapeText(&buf, []byte(`"`+value+`"`))
	buf.WriteString(`</Value></ResourceRecord></ResourceRecords></ResourceRecordSet></Change></Changes></ChangeBatch></ChangeResourceRecordSetsRequest>`)
	return buf.Bytes()
}
