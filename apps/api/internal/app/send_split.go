package app

import (
	"context"
	"encoding/json"
	"strings"
)

// splitRecipientsByLocalDomain 按域拆分收件人（决策5）：属于 active 本地域的地址
// （含 catch-all）走本地投递，其余地址进 send_queue 走 SMTP 外发。
// 未配置中继时全部视为本地（外部地址已在调用方提前拒绝）。
func (a *App) splitRecipientsByLocalDomain(ctx context.Context, recipients []string) (local, external []string, err error) {
	if strings.TrimSpace(a.config().SMTPHost) == "" {
		return append([]string(nil), recipients...), nil, nil
	}
	for _, addr := range recipients {
		ok, err := a.localDomainIsActive(ctx, addr)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			local = append(local, addr)
		} else {
			external = append(external, addr)
		}
	}
	return local, external, nil
}

// recordLocalDeliveryEvent 为本地投递任务写 provider=local 的回执（决策5），
// 让发送状态能同时看到 local 与 smtp 两部分结果。只记地址与错误码，不记正文。
func (a *App) recordLocalDeliveryEvent(ctx context.Context, jobID, status, reason string) {
	var sourceID, target, raw string
	if err := a.db.QueryRowContext(ctx, `SELECT source_id,target_mailbox_id,payload FROM local_delivery_jobs WHERE id=?`, jobID).Scan(&sourceID, &target, &raw); err != nil {
		return
	}
	var payload localDeliveryPayload
	_ = json.Unmarshal([]byte(raw), &payload)
	recipients := payload.CatchAll
	if len(recipients) == 0 {
		var address string
		if err := a.db.QueryRowContext(ctx, `SELECT address FROM mailboxes WHERE id=?`, target).Scan(&address); err != nil {
			return
		}
		recipients = []string{address}
	}
	now := queueTimestamp(a.now().UTC())
	for _, rcpt := range recipients {
		rcpt = normalizeEmail(rcpt)
		if _, err := a.db.ExecContext(ctx, `INSERT OR IGNORE INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			newID("dev"), "local:"+jobID+":"+status+":"+rcpt, "local", "", sourceID, payload.Message.MessageID, rcpt, status, reason, now, now); err != nil {
			a.log.Warn("failed to record local delivery event", "job_id", jobID, "error", err)
		}
	}
}
