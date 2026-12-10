package app

import "testing"

// R6 BUG-005：Subject 控制字符归一化。
func TestNormalizeMailSubjectStripsControlChars(t *testing.T) {
	cases := map[string]string{
		"hi\r\nBcc: victim@evil.test\r\nX-Inj: 1": "hi  Bcc: victim@evil.test  X-Inj: 1",
		"a\x00b\x7fc":  "a b c",
		"tab\tkept 中文": "tab\tkept 中文",
	}
	for in, want := range cases {
		if got := normalizeMailSubject(in); got != want {
			t.Errorf("normalizeMailSubject(%q)=%q want %q", in, got, want)
		}
	}
}
