package app

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

// 崩溃时卡在 sending 的定时信会被收尾成 failed，让用户在列表里看得见。
// 旧实现一条 UPDATE 只改状态，payload 里的附件 base64 原样留在库里（失败行
// 又不在清理任务的删除范围内），一封 30MB 附件的定时信就永久占 30MB。
func TestRecoveredStaleScheduledSendStripsAttachmentPayload(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	mailboxID := adminMailboxIDForTest(t, a)
	var userID string
	if err := a.db.QueryRow(`SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		t.Fatal(err)
	}

	body := make([]byte, 200*1024)
	for i := range body {
		body[i] = byte(i % 251)
	}
	payload := scheduledSendPayload{
		MailboxID: mailboxID,
		To:        []string{"rcpt@example.test"},
		Subject:   "stale subject kept",
		Text:      "body kept",
		Attachments: []AttachmentInput{{
			Filename:      "big.bin",
			ContentType:   "application/octet-stream",
			ContentBase64: base64.StdEncoding.EncodeToString(body),
		}},
	}
	raw := jsonEncode(payload)
	staleAt := a.now().UTC().Add(-30 * time.Minute).Format(time.RFC3339Nano)
	freshAt := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,batch_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,NULL,'',?,?,'sending',?,?)`,
		"stale-1", userID, mailboxID, raw, freshAt, staleAt, staleAt); err != nil {
		t.Fatal(err)
	}
	// 还在 grace 窗口里的行不能被动：发送本身可能仍在进行。
	if _, err := a.db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,batch_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,NULL,'',?,?,'sending',?,?)`,
		"fresh-1", userID, mailboxID, raw, freshAt, freshAt, freshAt); err != nil {
		t.Fatal(err)
	}

	a.recoverStaleScheduledSends(context.Background())

	var status, message, storedPayload string
	if err := a.db.QueryRow(`SELECT status,error,payload_json FROM scheduled_sends WHERE id='stale-1'`).Scan(&status, &message, &storedPayload); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || !strings.Contains(message, "发送过程被中断") {
		t.Fatalf("stale row status=%q error=%q", status, message)
	}
	if strings.Contains(storedPayload, "contentBase64") {
		t.Fatalf("recovered payload still carries attachment base64 (%d bytes)", len(storedPayload))
	}
	if len(storedPayload) > 8192 {
		t.Fatalf("recovered payload=%d bytes, want preview only", len(storedPayload))
	}
	if !strings.Contains(storedPayload, "stale subject kept") || !strings.Contains(storedPayload, "rcpt@example.test") {
		t.Fatalf("recovered payload lost preview fields: %s", storedPayload)
	}
	var freshStatus string
	if err := a.db.QueryRow(`SELECT status FROM scheduled_sends WHERE id='fresh-1'`).Scan(&freshStatus); err != nil {
		t.Fatal(err)
	}
	if freshStatus != "sending" {
		t.Fatalf("in-grace row status=%q, want sending", freshStatus)
	}
}
