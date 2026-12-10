package acmedns

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// paramsFromQuery takes the first value of each query key.
func paramsFromQuery(q url.Values) map[string]string {
	params := map[string]string{}
	for k := range q {
		params[k] = q.Get(k)
	}
	return params
}

// TestHuaweiAuthorizationIsReproducible checks the SDK-HMAC-SHA256 header for
// reproducibility and format. No official vector was compared.
func TestHuaweiAuthorizationIsReproducible(t *testing.T) {
	ts := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	params := map[string]string{"name": "example.com", "type": "public"}
	auth1, date1 := huaweiAuthorization("AKtest", "SKtest", http.MethodGet, "dns.myhuaweicloud.com", "/v2/zones", params, nil, ts)
	auth2, _ := huaweiAuthorization("AKtest", "SKtest", http.MethodGet, "dns.myhuaweicloud.com", "/v2/zones", params, nil, ts)
	if auth1 != auth2 {
		t.Fatalf("同一输入两次签名不一致:\n%s\n%s", auth1, auth2)
	}
	if date1 != "20261210T080000Z" {
		t.Fatalf("X-Sdk-Date = %q", date1)
	}
	format := regexp.MustCompile(`^SDK-HMAC-SHA256 Access=AKtest, SignedHeaders=host;x-sdk-date, Signature=[0-9a-f]{64}$`)
	if !format.MatchString(auth1) {
		t.Fatalf("Authorization 格式不正确: %s", auth1)
	}
	withSlash, _ := huaweiAuthorization("AKtest", "SKtest", http.MethodGet, "dns.myhuaweicloud.com", "/v2/zones/", params, nil, ts)
	if withSlash != auth1 {
		t.Fatal("带与不带结尾斜杠的路径签名不一致，规范 URI 应统一补 /")
	}
	if got, _ := huaweiAuthorization("AKtest", "SKtest", http.MethodPost, "dns.myhuaweicloud.com", "/v2/zones", params, []byte(`{}`), ts); got == auth1 {
		t.Fatal("请求方法与请求体变化后签名没有变化")
	}
}

func TestHuaweiPresentAndCleanup(t *testing.T) {
	const (
		ak    = "AKtest"
		sk    = "SKtest"
		value = "dGVzdC12YWx1ZQ"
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
		sdkDate := r.Header.Get("X-Sdk-Date")
		if sdkDate != ts.Format("20060102T150405Z") {
			t.Errorf("X-Sdk-Date = %q", sdkDate)
		}
		parsed, err := time.Parse("20060102T150405Z", sdkDate)
		if err != nil {
			t.Errorf("X-Sdk-Date 格式错误: %v", err)
		}
		want, _ := huaweiAuthorization(ak, sk, r.Method, r.Host, r.URL.Path, paramsFromQuery(r.URL.Query()), body, parsed)
		if got := r.Header.Get("Authorization"); got != want {
			t.Errorf("Authorization 与服务端复算结果不一致")
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v2/zones":
			if r.URL.Query().Get("name") == "example.com" {
				fmt.Fprint(w, `{"zones":[{"id":"zone-1","name":"example.com."}]}`)
			} else {
				fmt.Fprint(w, `{"zones":[]}`)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v2/zones/zone-1/recordsets":
			var req struct {
				Name    string   `json:"name"`
				Type    string   `json:"type"`
				Records []string `json:"records"`
			}
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("请求体不是 JSON: %v", err)
			}
			if req.Name != "_acme-challenge.www.example.com." || req.Type != "TXT" ||
				len(req.Records) != 1 || req.Records[0] != `"`+value+`"` {
				t.Errorf("recordset 参数不正确: %+v", req)
			}
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"id":"rs-1"}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/v2/zones/zone-1/recordsets/rs-1":
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{}`)
		default:
			t.Errorf("未知请求 %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	h := &huaweiDNS{ak: ak, sk: sk, endpoint: srv.URL, client: srv.Client(), now: func() time.Time { return ts }}
	remove, err := h.present(context.Background(), "www.example.com", value)
	if err != nil {
		t.Fatalf("present: %v", err)
	}
	if err := remove(context.Background()); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := "GET /v2/zones,GET /v2/zones,POST /v2/zones/zone-1/recordsets,DELETE /v2/zones/zone-1/recordsets/rs-1"
	if got := strings.Join(calls, ","); got != want {
		t.Fatalf("calls = %s, want %s", got, want)
	}
}
