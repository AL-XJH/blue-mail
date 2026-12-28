package acmedns

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestAliDNSSignatureMatchesOfficialExample checks the RPC signature against
// the worked example in the Alibaba Cloud RPC signing documentation
// (help.aliyun.com, RPC 签名机制). The example signs DescribeDedicatedHosts
// with the documentation key pair testid / testsecret. The algorithm is the
// same for every AliDNS action, so the example covers the signer.
func TestAliDNSSignatureMatchesOfficialExample(t *testing.T) {
	params := map[string]string{
		"AccessKeyId":      "testid",
		"Action":           "DescribeDedicatedHosts",
		"Format":           "JSON",
		"RegionId":         "cn-beijing",
		"SignatureMethod":  "HMAC-SHA1",
		"SignatureNonce":   "edb2b34af0af9a6d14deaf7c1a5315eb",
		"SignatureVersion": "1.0",
		"Timestamp":        "2023-03-13T08:34:30Z",
		"Version":          "2014-05-26",
	}
	const wantStringToSign = "GET&%2F&AccessKeyId%3Dtestid%26Action%3DDescribeDedicatedHosts%26Format%3DJSON%26RegionId%3Dcn-beijing%26SignatureMethod%3DHMAC-SHA1%26SignatureNonce%3Dedb2b34af0af9a6d14deaf7c1a5315eb%26SignatureVersion%3D1.0%26Timestamp%3D2023-03-13T08%253A34%253A30Z%26Version%3D2014-05-26"
	if got := aliStringToSign(params); got != wantStringToSign {
		t.Fatalf("stringToSign = %q\nwant %q", got, wantStringToSign)
	}
	if got, want := aliSignature(params, "testsecret"), "9NaGiOspFP5UPcwX8Iwt2YJXXuk="; got != want {
		t.Fatalf("Signature = %q, want %q", got, want)
	}
}

func TestAliDNSParseTokenRejectsBadFormat(t *testing.T) {
	if _, err := newAliDNS("LTAIkey:secret"); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	for _, bad := range []string{"LTAIkey", "LTAIkey:", ":secret", "a:b:c", ""} {
		if _, err := newAliDNS(bad); err == nil {
			t.Fatalf("token %q accepted", bad)
		}
	}
}

func TestAliDNSPresentAndCleanup(t *testing.T) {
	const (
		keyID     = "test-key-id"
		keySecret = "test-key-secret"
		value     = "dGVzdC12YWx1ZQ"
	)
	var mu sync.Mutex
	var actions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		actions = append(actions, q.Get("Action"))
		mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/" {
			t.Errorf("请求 %s %s，期望 GET /", r.Method, r.URL.Path)
		}
		params := map[string]string{}
		for k := range q {
			if k != "Signature" {
				params[k] = q.Get(k)
			}
		}
		if got, want := q.Get("Signature"), aliSignature(params, keySecret); got != want {
			t.Errorf("Signature = %q，根据请求参数复算得到 %q", got, want)
		}
		if q.Get("AccessKeyId") != keyID || q.Get("SignatureMethod") != "HMAC-SHA1" || q.Get("Version") != aliDNSVersion {
			t.Errorf("公共参数不正确: %v", q)
		}
		w.Header().Set("Content-Type", "application/json")
		switch q.Get("Action") {
		case "DescribeDomains":
			if q.Get("SearchMode") != "EXACT" {
				t.Errorf("SearchMode = %q", q.Get("SearchMode"))
			}
			switch q.Get("KeyWord") {
			case "www.example.com":
				fmt.Fprint(w, `{"Domains":{"Domain":[]}}`)
			case "example.com":
				fmt.Fprint(w, `{"Domains":{"Domain":[{"DomainName":"example.com"}]}}`)
			default:
				t.Errorf("KeyWord = %q", q.Get("KeyWord"))
			}
		case "AddDomainRecord":
			if q.Get("DomainName") != "example.com" || q.Get("RR") != "_acme-challenge.www" ||
				q.Get("Type") != "TXT" || q.Get("Value") != value {
				t.Errorf("AddDomainRecord 参数不正确: %v", q)
			}
			fmt.Fprint(w, `{"RecordId":"42","RequestId":"r-add"}`)
		case "DeleteDomainRecord":
			if q.Get("RecordId") != "42" {
				t.Errorf("RecordId = %q", q.Get("RecordId"))
			}
			fmt.Fprint(w, `{"RequestId":"r-del"}`)
		default:
			t.Errorf("未知 Action %q", q.Get("Action"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	p := &aliDNS{
		accessKeyID:     keyID,
		accessKeySecret: keySecret,
		endpoint:        srv.URL + "/",
		client:          srv.Client(),
		now:             func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) },
		nonce:           func() (string, error) { return "nonce-1", nil },
	}
	remove, err := p.present(context.Background(), "www.example.com", value)
	if err != nil {
		t.Fatalf("present: %v", err)
	}
	if err := remove(context.Background()); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := "DescribeDomains,DescribeDomains,AddDomainRecord,DeleteDomainRecord"
	if got := strings.Join(actions, ","); got != want {
		t.Fatalf("API calls = %s, want %s", got, want)
	}
}

func TestAliDNSZoneNotFoundCreatesNoRecord(t *testing.T) {
	var mu sync.Mutex
	var actions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		actions = append(actions, r.URL.Query().Get("Action"))
		mu.Unlock()
		fmt.Fprint(w, `{"Domains":{"Domain":[]}}`)
	}))
	defer srv.Close()
	p := &aliDNS{
		accessKeyID: "k", accessKeySecret: "s", endpoint: srv.URL + "/", client: srv.Client(),
		now: time.Now, nonce: func() (string, error) { return "n", nil },
	}
	if _, err := p.present(context.Background(), "www.example.com", "v"); err == nil {
		t.Fatal("present succeeded without a zone")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range actions {
		if a == "AddDomainRecord" {
			t.Fatal("AddDomainRecord was called without a zone")
		}
	}
}

func TestAliDNSFailureOmitsSignedRequest(t *testing.T) {
	provider, err := newAliDNS("test-key-id:test-secret")
	if err != nil {
		t.Fatal(err)
	}
	client := provider.(*aliDNS)
	client.endpoint = "http://127.0.0.1/"
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = client.call(ctx, "AddDomainRecord", map[string]string{"Value": "test-challenge"}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
	for _, field := range []string{"Signature=", "test-key-id", "test-challenge", "SignatureNonce="} {
		if strings.Contains(err.Error(), field) {
			t.Errorf("transport error contained %q", field)
		}
	}
}
