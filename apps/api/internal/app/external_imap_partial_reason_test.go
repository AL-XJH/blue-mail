package app

import (
	"errors"
	"strings"
	"testing"
)

// 手工「同步此文件夹」以前在单封失败时把 nil 写成 run.error：界面显示
// 「部分成功」但没有任何原因。partial 必须带可读的失败计数。
func TestExternalIMAPRunFailureReasonForPartialFolderSync(t *testing.T) {
	boom := errors.New(`INBOX: fetch failed`)
	cases := []struct {
		name   string
		status string
		failed int
		err    error
		want   string
	}{
		{"partial with per-message failures", "partial", 2, nil, "2 封邮件导入失败"},
		{"partial without failures", "partial", 0, nil, ""},
		{"ok", "ok", 0, nil, ""},
		{"folder error wins", "failed", 0, boom, "INBOX: fetch failed"},
		{"folder error wins even when partial", "partial", 3, boom, "INBOX: fetch failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := externalIMAPRunFailureReason(tc.status, tc.failed, tc.err)
			if tc.want == "" {
				if got != nil {
					t.Fatalf("expected nil reason, got %v", got)
				}
				return
			}
			if got == nil || !strings.Contains(got.Error(), tc.want) {
				t.Fatalf("reason=%v, want contains %q", got, tc.want)
			}
		})
	}
}
