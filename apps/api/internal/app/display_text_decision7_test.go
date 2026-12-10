package app

import (
	"errors"
	"strings"
	"testing"
)

// 决策7：显示名/签名文本校验（合成样本）。不可见字符用码点数值构造，源码中不出现原始不可见字符。
func wrapRune(r rune) string { return "a" + string(r) + "b" }

func TestDisplayTextAcceptsNormal(t *testing.T) {
	for _, s := range []string{"Alice Smith", "张三", "Team - Ops", ""} {
		if err := validateDisplayText(s, 80, false); err != nil {
			t.Fatalf("expected %q accepted, got %v", s, err)
		}
	}
}

func TestDisplayTextRejectsControlAndInvisible(t *testing.T) {
	bad := []string{"a\r\nBcc: x@example.test", "a\nb", "a\tb", "a\x00b", "a\x7fb", "a\xffb"}
	for _, r := range []rune{0x0085, 0x202E, 0x2066, 0x061C, 0x200B, 0xFEFF, 0x2060} {
		bad = append(bad, wrapRune(r))
	}
	for _, s := range bad {
		if err := validateDisplayText(s, 80, false); !errors.Is(err, errInvalidDisplayText) {
			t.Fatalf("expected %q rejected as invalid, got %v", s, err)
		}
	}
}

func TestDisplayTextNewlineAllowedForSignature(t *testing.T) {
	if err := validateDisplayText("Best,\r\n\tAlice", 2000, true); err != nil {
		t.Fatalf("expected multiline signature accepted, got %v", err)
	}
	if err := validateDisplayText(wrapRune(0x202E)+"\n", 2000, true); !errors.Is(err, errInvalidDisplayText) {
		t.Fatalf("expected bidi control rejected even with newlines allowed, got %v", err)
	}
}

func TestDisplayTextLengthCountsRunes(t *testing.T) {
	if err := validateDisplayText(strings.Repeat("名", 80), 80, false); err != nil {
		t.Fatalf("expected 80 runes accepted, got %v", err)
	}
	if err := validateDisplayText(strings.Repeat("名", 81), 80, false); !errors.Is(err, errDisplayTextTooLong) {
		t.Fatalf("expected 81 runes rejected as too long, got %v", err)
	}
}
