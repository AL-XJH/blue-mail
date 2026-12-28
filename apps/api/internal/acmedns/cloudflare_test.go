package acmedns

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestCloudflarePresentAndCleanup(t *testing.T) {
	const value = "dGVzdC12YWx1ZQ"
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if got := r.Header.Get("Authorization"); got != "Bearer cf-token" {
			t.Errorf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/zones":
			if r.URL.Query().Get("status") != "active" {
				t.Errorf("status = %q", r.URL.Query().Get("status"))
			}
			if r.URL.Query().Get("name") == "example.com" {
				fmt.Fprint(w, `{"success":true,"errors":[],"result":[{"id":"zone-1"}]}`)
			} else {
				fmt.Fprint(w, `{"success":true,"errors":[],"result":[]}`)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/zones/zone-1/dns_records":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("请求体不是 JSON: %v", err)
			}
			if body["type"] != "TXT" || body["name"] != "_acme-challenge.www.example.com" || body["content"] != value {
				t.Errorf("记录参数不正确: %v", body)
			}
			fmt.Fprint(w, `{"success":true,"errors":[],"result":{"id":"rec-1"}}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/zones/zone-1/dns_records/rec-1":
			fmt.Fprint(w, `{"success":true,"errors":[],"result":{"id":"rec-1"}}`)
		default:
			t.Errorf("未知请求 %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := newCloudflareDNS("cf-token")
	c.baseURL = srv.URL
	c.client = srv.Client()
	remove, err := c.present(context.Background(), "www.example.com", value)
	if err != nil {
		t.Fatalf("present: %v", err)
	}
	if err := remove(context.Background()); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := "GET /zones,GET /zones,POST /zones/zone-1/dns_records,DELETE /zones/zone-1/dns_records/rec-1"
	if got := strings.Join(calls, ","); got != want {
		t.Fatalf("calls = %s, want %s", got, want)
	}
}

func TestCloudflareProviderRejectsRedirects(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/other" {
					t.Error("followed redirect")
					fmt.Fprint(w, "{\"success\":true}")
					return
				}
				http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			}))
			defer srv.Close()
			c := newCloudflareDNS("synthetic")
			c.baseURL = srv.URL
			if err := c.do(t.Context(), method, "/zones", nil, nil); err == nil {
				t.Fatal("redirect accepted")
			}
		})
	}
}
