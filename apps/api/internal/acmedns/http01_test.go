package acmedns

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCheckHTTP01VerifiesCurrentWebrootAndCleansUp(t *testing.T) {
	root := t.TempDir()
	var serving atomic.Bool
	files := http.FileServer(http.Dir(root))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "mail.example.test" || !strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/check-") {
			t.Error("unexpected virtual host or path")
		}
		if !serving.Load() {
			_, _ = w.Write([]byte("another site"))
			return
		}
		files.ServeHTTP(w, r)
	}))
	defer server.Close()
	for _, direct := range []bool{true, false} {
		lookup := func(context.Context, string, string) ([]net.IP, error) {
			if direct {
				t.Error("local check performed DNS lookup")
			}
			return []net.IP{net.ParseIP("8.8.8.8")}, nil
		}
		dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
			if direct && addr == "127.0.0.1:80" {
				return nil, errors.New("IPv6 only")
			}
			if (direct && addr != "[::1]:80") || (!direct && addr != "mail.example.test:80") {
				t.Errorf("unexpected target %q", addr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		}
		for _, up := range []bool{false, true, false} {
			serving.Store(up)
			err := checkHTTP01(t.Context(), root, "mail.example.test", direct, lookup, dial)
			if (err == nil) != up {
				t.Fatalf("direct=%v serving=%v err=%v", direct, up, err)
			}
			entries, err := os.ReadDir(HTTP01FilePath(root, ""))
			if err != nil || len(entries) != 0 {
				t.Fatal("probe left challenge files behind", err)
			}
		}
	}
}

func TestProbeHTTP01RejectsPrivateAndMixedDNSAnswers(t *testing.T) {
	for _, addresses := range [][]net.IP{{net.ParseIP("127.0.0.1")}, {net.ParseIP("8.8.8.8"), net.ParseIP("10.0.0.1")}} {
		dialCalled := false
		err := probeHTTP01With(context.Background(), "challenge.example", "token", "key", func(context.Context, string, string) ([]net.IP, error) { return addresses, nil }, func(context.Context, string, string) (net.Conn, error) { dialCalled = true; return nil, nil })
		if err == nil {
			t.Fatalf("addresses %v should be rejected", addresses)
		}
		if dialCalled {
			t.Fatal("dial must not run for a private or mixed DNS answer")
		}
	}
}

func TestProbeHTTP01DoesNotFollowRedirects(t *testing.T) {
	redirected := false
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { redirected = true }))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	defer origin.Close()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(origin.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	err = probeHTTP01With(context.Background(), "challenge.example", "token", "key", func(context.Context, string, string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil }, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
	})
	if err == nil || !strings.Contains(err.Error(), "返回 HTTP 302") {
		t.Fatalf("probe error = %v, want redirect status", err)
	}
	if redirected {
		t.Fatal("probe followed redirect")
	}
}

func TestNormalizeChallenge(t *testing.T) {
	cases := []struct {
		in   string
		want string
		err  bool
	}{
		{"", ChallengeDNS01, false},
		{"dns-01", ChallengeDNS01, false},
		{"DNS-01", ChallengeDNS01, false},
		{" http-01 ", ChallengeHTTP01, false},
		{"http-02", "", true},
	}
	for _, c := range cases {
		got, err := NormalizeChallenge(c.in)
		if c.err {
			if err == nil {
				t.Fatalf("NormalizeChallenge(%q) 期望报错，实际返回 %q", c.in, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Fatalf("NormalizeChallenge(%q) = %q, %v; 期望 %q", c.in, got, err, c.want)
		}
	}
}

func TestPresentHTTP01WritesAndRemoves(t *testing.T) {
	webroot := t.TempDir()
	const (
		token   = "tok-123"
		keyAuth = "tok-123.thumbprint"
	)
	remove, err := presentHTTP01(context.Background(), webroot, "mail.example.com", token, keyAuth, nil)
	if err != nil {
		t.Fatalf("presentHTTP01: %v", err)
	}
	path := HTTP01FilePath(webroot, token)
	if want := filepath.Join(webroot, ".well-known", "acme-challenge", token); path != want {
		t.Fatalf("HTTP01FilePath = %q, 期望 %q", path, want)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取挑战文件: %v", err)
	}
	if string(body) != keyAuth {
		t.Fatalf("挑战文件内容 = %q, 期望 %q", body, keyAuth)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o644 {
		t.Fatalf("挑战文件权限 = %o, 期望 644", perm)
	}
	if err := remove(context.Background()); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("挑战文件应已删除，stat err = %v", err)
	}
}

func TestPresentHTTP01RequiresWebroot(t *testing.T) {
	if _, err := presentHTTP01(context.Background(), "  ", "mail.example.com", "t", "t.k", nil); err == nil {
		t.Fatal("webroot 为空时应当报错")
	} else if !strings.Contains(err.Error(), "webroot") {
		t.Fatalf("错误信息应提到 webroot，实际: %v", err)
	}
}

func TestPresentHTTP01PreservesOtherOrders(t *testing.T) {
	root := t.TempDir()
	const token = "tok-duplicate_1"
	path := HTTP01FilePath(root, token)
	present := func(value string) (func(context.Context) error, error) {
		return presentHTTP01(t.Context(), root, "mail.example.com", token, value, nil)
	}
	remove, err := present("first")
	if err != nil {
		t.Fatal(err)
	}
	defer remove(t.Context())
	if _, err := present("second"); err == nil {
		t.Fatal("duplicate presentation overwrote active order")
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != "first" {
		t.Fatal("first order changed", err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := remove(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != "replacement" {
		t.Fatal("stale cleanup removed replacement", err)
	}
}

func TestPresentHTTP01RejectsInvalidOrCancelledChallenges(t *testing.T) {
	root := t.TempDir()
	for _, token := range []string{"", ".", "part/part", "abc=", "bad token"} {
		if _, err := presentHTTP01(t.Context(), root, "mail.example.com", token, "unused", nil); err == nil {
			t.Fatalf("accepted token %q", token)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := presentHTTP01(ctx, root, "mail.example.com", "cancelled", "unused", nil); err != context.Canceled {
		t.Fatalf("cancelled presentation returned %v", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected challenge files: %v %v", entries, err)
	}
}
