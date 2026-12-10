package app

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

// 黑/白名单查询失败以前用 `_ = ...Scan` 吞掉：数据库报错等价于「没拉黑」，
// 邮件直接进收件箱，日志里一个字都没有。查询失败仍按未命中处理（不能因为
// 数据库抖动把正常邮件全搬进垃圾箱），但必须留下可检索的告警。
func TestSenderListsLogDatabaseErrors(t *testing.T) {
	a := newTestApp(t)
	var logs bytes.Buffer
	a.log = slog.New(slog.NewTextHandler(&logs, nil))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if a.senderBlocked(ctx, "user-1", "mailbox-1", "sender@example.test") {
		t.Fatal("blocked lookup with a failing database must not report a block")
	}
	if a.senderAllowed(ctx, "user-1", "mailbox-1", "sender@example.test") {
		t.Fatal("allowed lookup with a failing database must not report an allow")
	}

	output := logs.String()
	if !strings.Contains(output, "failed to check blocked senders") {
		t.Fatalf("blocked sender query failure was not logged: %q", output)
	}
	if !strings.Contains(output, "failed to check allowed senders") {
		t.Fatalf("allowed sender query failure was not logged: %q", output)
	}
}
