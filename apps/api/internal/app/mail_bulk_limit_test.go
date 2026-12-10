package app

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// 批量接口上限 200 封。以前第 201 个 id 直接 break 掉：请求返回 ok=true，
// 调用方按「全部处理完」记账，被丢掉的那些邮件既没动也没报错。现在超限直接
// 400，让调用方自己分批；去重后不超限（同一个 id 重复很多次）仍放行。
func TestBulkMessageActionRejectsOversizedBatch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, _ = defaultAdminUserAndMailbox(t, a)

	uniqueIDs := func(n int) []string {
		ids := make([]string, 0, n)
		for i := 0; i < n; i++ {
			ids = append(ids, fmt.Sprintf("mail_bulk_missing_%03d", i))
		}
		return ids
	}

	var errBody struct {
		Error string `json:"error"`
	}
	if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{
		"ids":    uniqueIDs(bulkMessageMaxIDs + 1),
		"action": "read",
	}, &errBody); code != http.StatusBadRequest {
		t.Fatalf("%d ids code=%d, want 400", bulkMessageMaxIDs+1, code)
	}
	if !strings.Contains(errBody.Error, fmt.Sprint(bulkMessageMaxIDs)) {
		t.Fatalf("oversize error %q does not mention the limit", errBody.Error)
	}

	// 正好 200 封仍然允许（边界不能被顺手改掉）。
	var atLimit struct {
		OK      bool     `json:"ok"`
		Missing []string `json:"missing"`
	}
	if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{
		"ids":    uniqueIDs(bulkMessageMaxIDs),
		"action": "read",
	}, &atLimit); code != http.StatusOK {
		t.Fatalf("%d ids code=%d, want 200", bulkMessageMaxIDs, code)
	}
	if len(atLimit.Missing) != bulkMessageMaxIDs {
		t.Fatalf("missing=%d, want %d", len(atLimit.Missing), bulkMessageMaxIDs)
	}

	// 上限按去重后的邮件数算：同一个 id 重复 250 次不是 250 封。
	repeated := make([]string, 0, bulkMessageMaxIDs+50)
	for i := 0; i < bulkMessageMaxIDs+50; i++ {
		repeated = append(repeated, "mail_repeated_missing")
	}
	var deduped struct {
		Missing []string `json:"missing"`
	}
	if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{
		"ids":    repeated,
		"action": "read",
	}, &deduped); code != http.StatusOK {
		t.Fatalf("repeated ids code=%d, want 200 (dedupe first)", code)
	}
	if len(deduped.Missing) != 1 {
		t.Fatalf("repeated ids produced %d missing rows, want 1", len(deduped.Missing))
	}
}
