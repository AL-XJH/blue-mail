package app

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeEmailStrictDecision7(t *testing.T) {
	ok := map[string]string{
		"Alice@Example.com":        "alice@example.com",
		"  bob.smith@example.com ": "bob.smith@example.com",
		"a+tag@sub.example.org":    "a+tag@sub.example.org",
	}
	for in, want := range ok {
		got, err := normalizeEmailStrict(in)
		if err != nil || got != want {
			t.Fatalf("normalizeEmailStrict(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		"o'brien@example.com",
		"john doe@example.com",
		".alice@example.com",
		"alice.@example.com",
		"alice@example.com.",
		"ali​ce@example.com", // 零宽空格
	}
	for _, in := range bad {
		if _, err := normalizeEmailStrict(in); !errors.Is(err, errEmailRewritten) {
			t.Fatalf("normalizeEmailStrict(%q) err = %v; want errEmailRewritten", in, err)
		}
	}
}

func TestValidDomainNameDecision7(t *testing.T) {
	label63 := strings.Repeat("a", 63)
	label64 := strings.Repeat("a", 64)
	good := []string{"example.com", "a-b.example.org", label63 + ".com"}
	for _, d := range good {
		if !validDomainName(d) {
			t.Fatalf("validDomainName(%q) = false; want true", d)
		}
	}
	// 三个 63 字节 label + 一个 62 字节 label + 三个点 = 254 字节，超过 253 上限。
	tooLong := strings.Join([]string{label63, label63, label63, strings.Repeat("a", 62)}, ".")
	if len(tooLong) != 254 {
		t.Fatalf("fixture length %d", len(tooLong))
	}
	bad := []string{"", label64 + ".com", tooLong, "-a.com", "a-.com", "a..com", "../x.com", "a/b.com", "a.com\r\n", "Example.com"}
	for _, d := range bad {
		if validDomainName(d) {
			t.Fatalf("validDomainName(%q) = true; want false", d)
		}
	}
}
