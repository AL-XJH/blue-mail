package acmedns

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// route53Change is the subset of a ChangeResourceRecordSets body the test reads.
type route53Change struct {
	Action string `xml:"ChangeBatch>Changes>Change>Action"`
	Name   string `xml:"ChangeBatch>Changes>Change>ResourceRecordSet>Name"`
	Type   string `xml:"ChangeBatch>Changes>Change>ResourceRecordSet>Type"`
	Value  string `xml:"ChangeBatch>Changes>Change>ResourceRecordSet>ResourceRecords>ResourceRecord>Value"`
}

// TestSigV4MatchesAWSGetVanillaVector checks the signing key and string to sign
// against the AWS SigV4 test-suite case get-vanilla: secret
// wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY, time 20150830T123600Z, service
// "service", region us-east-1. The expected value is the signature I recall for
// that case. The test-suite files were not downloaded in this session, so this
// is a check against the recalled value, not against the published file.
func TestSigV4MatchesAWSGetVanillaVector(t *testing.T) {
	const secret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
	canonicalRequest := "GET\n/\n\nhost:example.amazonaws.com\nx-amz-date:20150830T123600Z\n\nhost;x-amz-date\n" + sha256Hex(nil)
	got := sigV4Signature(secret, "20150830", "us-east-1", "service", "20150830T123600Z", canonicalRequest)
	const want = "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got != want {
		t.Fatalf("signature = %s, want %s", got, want)
	}
}

func TestRoute53SigV4IsReproducible(t *testing.T) {
	ts := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	params := map[string]string{"dnsname": "example.com", "maxitems": "10"}
	first, _ := sigV4Authorization("AKIDtest", "secret", route53Region, route53Service, http.MethodGet, "route53.amazonaws.com", "/2013-04-01/hostedzonesbyname", params, "text/xml", nil, ts)
	again, _ := sigV4Authorization("AKIDtest", "secret", route53Region, route53Service, http.MethodGet, "route53.amazonaws.com", "/2013-04-01/hostedzonesbyname", params, "text/xml", nil, ts)
	if first != again {
		t.Fatalf("同一输入两次签名不一致:\n%s\n%s", first, again)
	}
	format := regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=AKIDtest/20261210/us-east-1/route53/aws4_request, SignedHeaders=content-type;host;x-amz-date, Signature=[0-9a-f]{64}$`)
	if !format.MatchString(first) {
		t.Fatalf("Authorization 格式不正确: %s", first)
	}
}

func TestRoute53PresentAndCleanup(t *testing.T) {
	const (
		accessKeyID = "AKIDtest"
		secretKey   = "secret"
		value       = "dGVzdC12YWx1ZQ"
	)
	ts := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("读取请求体: %v", err)
			return
		}
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		amzDate := r.Header.Get("X-Amz-Date")
		parsed, err := time.Parse("20060102T150405Z", amzDate)
		if err != nil {
			t.Errorf("X-Amz-Date 格式错误: %q", amzDate)
		}
		want, _ := sigV4Authorization(accessKeyID, secretKey, route53Region, route53Service,
			r.Method, r.Host, r.URL.Path, paramsFromQuery(r.URL.Query()), r.Header.Get("Content-Type"), body, parsed)
		if got := r.Header.Get("Authorization"); got != want {
			t.Errorf("Authorization 与服务端复算结果不一致")
		}
		w.Header().Set("Content-Type", "text/xml")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/2013-04-01/hostedzonesbyname":
			if r.URL.Query().Get("dnsname") == "example.com" {
				fmt.Fprint(w, `<ListHostedZonesByNameResponse><HostedZones><HostedZone><Id>/hostedzone/Z123</Id><Name>example.com.</Name><Config><PrivateZone>false</PrivateZone></Config></HostedZone></HostedZones></ListHostedZonesByNameResponse>`)
			} else {
				fmt.Fprint(w, `<ListHostedZonesByNameResponse><HostedZones></HostedZones></ListHostedZonesByNameResponse>`)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/2013-04-01/hostedzone/Z123/rrset/":
			var change route53Change
			if err := xml.Unmarshal(body, &change); err != nil {
				t.Errorf("请求体不是合法 XML: %v", err)
			}
			if change.Type != "TXT" || change.Name != "_acme-challenge.www.example.com." || change.Value != `"`+value+`"` {
				t.Errorf("变更内容不正确: %+v", change)
			}
			if change.Action != "UPSERT" && change.Action != "DELETE" {
				t.Errorf("Action = %q", change.Action)
			}
			fmt.Fprint(w, `<ChangeResourceRecordSetsResponse><ChangeInfo><Id>/change/C1</Id><Status>PENDING</Status></ChangeInfo></ChangeResourceRecordSetsResponse>`)
		default:
			t.Errorf("未知请求 %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := &route53{accessKeyID: accessKeyID, secretKey: secretKey, endpoint: srv.URL, client: srv.Client(), now: func() time.Time { return ts }}
	remove, err := p.present(context.Background(), "www.example.com", value)
	if err != nil {
		t.Fatalf("present: %v", err)
	}
	if err := remove(context.Background()); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := "GET /2013-04-01/hostedzonesbyname,GET /2013-04-01/hostedzonesbyname,POST /2013-04-01/hostedzone/Z123/rrset/,POST /2013-04-01/hostedzone/Z123/rrset/"
	if got := strings.Join(calls, ","); got != want {
		t.Fatalf("calls = %s, want %s", got, want)
	}
}
