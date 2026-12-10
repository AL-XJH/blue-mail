package app

import (
	"context"
	"strings"
	"testing"
	"time"
)

// DATA 的正文读取不受命令上下文约束（由 submissionDeadlineReader 控制，最长
// 15 分钟），但数据库/入队阶段以前复用同一个 90 秒上下文。慢速上行把整封传完
// 之后 ctx 已过期，客户端收到 451，重试又是一整轮上传。这里用「进入函数时
// ctx 已过期」模拟一次超时的上传，修复后正文读完会重新起命令预算。
func TestSubmissionDatabaseWorkOutlivesUploadDeadline(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })

	user, mb, err := a.authenticateSubmission(context.Background(), "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		t.Fatalf("authenticateSubmission: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	time.Sleep(25 * time.Millisecond) // 模拟正文传输吃掉了命令预算
	raw := submissionRaw("admin@blue-mail.local", "person@example.test", "<slow-upload@example.test>")
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"person@example.test"}, strings.NewReader(raw)); err != nil {
		t.Fatalf("submit after long body read: %v", err)
	}
	var queued int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_queue WHERE message_id=?`, "<slow-upload@example.test>").Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("queued rows=%d, want 1", queued)
	}
}
