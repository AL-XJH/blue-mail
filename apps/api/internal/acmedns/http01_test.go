package acmedns

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
