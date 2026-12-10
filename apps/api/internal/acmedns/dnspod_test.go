package acmedns

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestTC3AuthorizationIsReproducible checks the TC3-HMAC-SHA256 header for
// reproducibility and format. No official TC3 test vector was compared, so this
// test does not prove the signature matches Tencent's server output.
func TestTC3AuthorizationIsReproducible(t *testing.T) {
	ts := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	payload := []byte(`{"Keyword":"example.com","Limit":100}`)
	const host = "dnspod.tencentcloudapi.com"
	first := tc3Authorization("AKIDtest", "keytest", host, "DescribeDomainList", payload, ts)
	again := tc3Authorization("AKIDtest", "keytest", host, "DescribeDomainList", payload, ts)
	if first != again {
		t.Fatalf("同一输入两次签名不一致:\n%s\n%s", first, again)
	}
	format := regexp.MustCompile(`^TC3-HMAC-SHA256 Credential=AKIDtest/2026-12-10/dnspod/tc3_request, SignedHeaders=content-type;host;x-tc-action, Signature=[0-9a-f]{64}$`)
	if !format.MatchString(first) {
		t.Fatalf("Authorization 格式不正确: %s", first)
	}
	if got := tc3Authorization("AKIDtest", "keytest", host, "DescribeDomainList", []byte(`{}`), ts); got == first {
		t.Fatal("请求体变化后签名没有变化")
	}
	if got := tc3Authorization("AKIDtest", "keytest", host, "DescribeDomainList", payload, ts.Add(24*time.Hour)); got == first {
		t.Fatal("日期变化后签名没有变化")
	}
	if got := tc3Authorization("AKIDtest", "keytest", host, "CreateRecord", payload, ts); got == first {
		t.Fatal("Action 变化后签名没有变化")
	}
}

func TestDNSPodPresentAndCleanup(t *testing.T) {
	const (
		secretID  = "AKIDtest"
		secretKey = "keytest"
		value     = "dGVzdC12YWx1ZQ"
	)
	ts := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var actions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("读取请求体: %v", err)
			return
		}
		action := r.Header.Get("X-TC-Action")
		mu.Lock()
		actions = append(actions, action)
		mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/" {
			t.Errorf("请求 %s %s，期望 POST /", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("X-TC-Version"); got != dnspodVersion {
			t.Errorf("X-TC-Version = %q", got)
		}
		if got := r.Header.Get("X-TC-Timestamp"); got != strconv.FormatInt(ts.Unix(), 10) {
			t.Errorf("X-TC-Timestamp = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
			t.Errorf("Content-Type = %q", got)
		}
		want := tc3Authorization(secretID, secretKey, r.Host, action, body, ts)
		if got := r.Header.Get("Authorization"); got != want {
			t.Errorf("Authorization 与服务端按同一请求复算的结果不一致")
		}
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("请求体不是 JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		switch action {
		case "DescribeDomainList":
			if req["Keyword"] == "example.com" {
				io.WriteString(w, `{"Response":{"DomainList":[{"Name":"example.com"}]}}`)
			} else {
				io.WriteString(w, `{"Response":{"DomainList":[]}}`)
			}
		case "CreateRecord":
			if req["Domain"] != "example.com" || req["SubDomain"] != "_acme-challenge.www" ||
				req["RecordType"] != "TXT" || req["Value"] != value {
				t.Errorf("CreateRecord 参数不正确: %v", req)
			}
			io.WriteString(w, `{"Response":{"RecordId":7}}`)
		case "DeleteRecord":
			if req["RecordId"] != float64(7) {
				t.Errorf("DeleteRecord RecordId = %v", req["RecordId"])
			}
			io.WriteString(w, `{"Response":{}}`)
		default:
			t.Errorf("未知 Action %q", action)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	p := &dnspodClient{
		secretID:  secretID,
		secretKey: secretKey,
		endpoint:  srv.URL + "/",
		client:    srv.Client(),
		now:       func() time.Time { return ts },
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
	want := "DescribeDomainList,DescribeDomainList,CreateRecord,DeleteRecord"
	if got := strings.Join(actions, ","); got != want {
		t.Fatalf("API calls = %s, want %s", got, want)
	}
}

func TestDNSPodAPIErrorIsReturned(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"Response":{"Error":{"Code":"AuthFailure.SignatureFailure","Message":"签名错误"},"RequestId":"r1"}}`)
	}))
	defer srv.Close()
	p := &dnspodClient{secretID: "a", secretKey: "b", endpoint: srv.URL + "/", client: srv.Client(), now: time.Now}
	_, err := p.present(context.Background(), "example.com", "v")
	if err == nil || !strings.Contains(err.Error(), "AuthFailure.SignatureFailure") {
		t.Fatalf("API 错误没有返回: %v", err)
	}
}
