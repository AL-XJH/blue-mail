package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	sendQueueStatusQueued    = "queued"
	sendQueueStatusSending   = "sending"
	sendQueueStatusDelivered = "delivered"
	sendQueueStatusFailed    = "failed"
	sendQueueStatusCanceled  = "canceled"

	sendAuditAccepted  = "accepted"
	sendAuditQueued    = "queued"
	sendAuditDelivered = "delivered"
	sendAuditFailed    = "failed"
	sendAuditRetry     = "retry"
	sendAuditCanceled  = "canceled"

	sendSourceWebmail             = "webmail"
	sendSourceSubmission          = "submission"
	sendSourceOpenAPI             = "open_api"
	sendSourceRuleForward         = "rule_forward"
	sendSourceForwardVerification = "forward_verification"

	sendQueueStaleAfter  = 15 * time.Minute
	sendQueueConcurrency = 4

	sendQueueDeliveredMarkerDir = "send_queue_delivered"
)

// errSendQueueInFlight says a resubmission carrying the same Message-ID lost
// the race with the worker claiming the existing row: the new payload was
// never stored, so the caller must not report success.
var errSendQueueInFlight = errors.New("a message with the same Message-ID is being delivered")

type sendQueueInput struct {
	UserID        string
	MailboxID     string
	SentMessageID string
	MessageID     string
	Source        string
	MailFrom      string
	HeaderFrom    string
	Recipients    []string
	MIMEBytes     []byte
	Now           time.Time
}

type sendQueueItem struct {
	ID            string
	UserID        string
	MailboxID     string
	SentMessageID string
	MessageID     string
	Source        string
	MailFrom      string
	HeaderFrom    string
	Recipients    []string
	MIMEBytes     []byte
	AttemptCount  int
	MaxAttempts   int
	LeaseToken    string
}

func (a *App) enqueueSend(ctx context.Context, in sendQueueInput) (string, error) {
	if strings.TrimSpace(a.config().SMTPHost) == "" {
		return "", nil
	}
	now := in.Now.UTC()
	if now.IsZero() {
		now = a.now().UTC()
	}
	id := newID("snd")
	messageID := strings.TrimSpace(in.MessageID)
	mimeBase64 := base64.StdEncoding.EncodeToString(in.MIMEBytes)
	recipientsJSON := jsonEncode(dedupeRecipientAddresses(in.Recipients))
	query := insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,next_attempt_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, `(mailbox_id,source,message_id) WHERE message_id<>''`)
	_, err := a.db.ExecContext(ctx, query,
		id, in.UserID, in.MailboxID, in.SentMessageID, messageID, in.Source, normalizeEmail(in.MailFrom), normalizeEmail(in.HeaderFrom), recipientsJSON, mimeBase64, sendQueueStatusQueued, queueTimestamp(now), queueTimestamp(now), queueTimestamp(now))
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(messageID) != "" {
		var existingID, status, updatedAt string
		var attemptCount, maxAttempts int
		if err := a.db.QueryRowContext(ctx, `SELECT id,status,attempt_count,max_attempts,updated_at FROM send_queue WHERE mailbox_id=? AND source=? AND message_id=?`, in.MailboxID, in.Source, messageID).Scan(&existingID, &status, &attemptCount, &maxAttempts, &updatedAt); err != nil {
			return "", err
		}
		if existingID != id {
			// worker 正在投递这一行：新载荷没有可从投递中替换的语义，
			// 只能让调用方稍后重试（以前落到底部的 return existingID, nil，
			// 客户端以为旧报文已经被新的替换掉）。
			if status == sendQueueStatusSending {
				return "", errSendQueueInFlight
			}
			// 同一个 Message-ID 再次提交 = 用户主动重发（客户端重试走的是 delivered 标记，
			// 不会走到这里），因此 delivered 也要重新入队。
			// queued/failed 也要刷新载荷：用户改了收件人或正文再提交同一个
			// Message-ID 时，不能继续拿旧的 MIME 和旧的收件人发出去。
			if status == sendQueueStatusDelivered || status == sendQueueStatusCanceled || status == sendQueueStatusQueued || status == sendQueueStatusFailed {
				// 先清旧痕迹，再把行放回 queued —— 顺序反了就是重复投递：
				// 一旦 UPDATE 先把 status 改成 queued，worker 可能立刻 claim 并发出去，
				// 随后我们这条 DELETE 会把刚写的 delivery_events 抹掉，delivered 标记
				// 也会被删掉，崩溃恢复读不到标记就再发一遍。
				// 标记删不掉就不能重入队：claim 会看到残留标记直接标成 delivered
				// 而不发送，调用方却拿到成功。这里必须失败退出，让用户重试。
				if err := a.deleteSendQueueDeliveredMarker(existingID); err != nil {
					return "", err
				}
				tx, err := a.db.BeginTx(ctx, nil)
				if err != nil {
					return "", err
				}
				defer tx.Rollback()
				// updated_at 一起匹配：并发重投时双方读到的 status 都是 queued，
				// 只比 status 的话两条 UPDATE 都会成功、后提交的载荷静默覆盖前者。
				res, err := tx.ExecContext(ctx, `UPDATE send_queue SET user_id=?,sent_message_id=?,mail_from=?,header_from=?,recipients_json=?,mime_base64=?,status=?,attempt_count=0,next_attempt_at=?,last_error='',updated_at=?,delivered_at=NULL,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status=? AND updated_at=?`,
					in.UserID, in.SentMessageID, normalizeEmail(in.MailFrom), normalizeEmail(in.HeaderFrom), recipientsJSON, mimeBase64, sendQueueStatusQueued, queueTimestamp(now), queueTimestamp(now), existingID, status, updatedAt)
				if err != nil {
					return "", err
				}
				// 读过来的状态在 UPDATE 之前可能已经被 worker claim 成 sending，
				// 这时 WHERE status 不匹配、新载荷根本没落库。以前不看 RowsAffected
				// 就返回 success：邮件按旧正文/旧收件人发出，调用方却以为已更新。
				if n, _ := res.RowsAffected(); n == 0 {
					return "", errSendQueueInFlight
				}
				// 上一轮按收件人写的拒收回执（delivery_events 按 queue_id 关联）
				// 已经描述不了这封信：留着会让状态接口把已全部投递的重投报成
				// partial，也会给新收件人显示旧的拒收原因。与上面的 UPDATE 同事务，
				// 否则 worker 会看到「已重新入队、还挂着旧回执」的中间态。
				if _, err := tx.ExecContext(ctx, `DELETE FROM delivery_events WHERE queue_id=?`, existingID); err != nil {
					return "", err
				}
				if err := tx.Commit(); err != nil {
					return "", err
				}
				a.recordSendAudit(ctx, sendAuditQueued, sendQueueStatusQueued, sendAuditInput{
					QueueID:       existingID,
					UserID:        in.UserID,
					MailboxID:     in.MailboxID,
					SentMessageID: in.SentMessageID,
					Source:        in.Source,
					MailFrom:      in.MailFrom,
					HeaderFrom:    in.HeaderFrom,
					Recipients:    in.Recipients,
				})
			}
			return existingID, nil
		}
	}
	a.recordSendAudit(ctx, sendAuditQueued, sendQueueStatusQueued, sendAuditInput{
		QueueID:       id,
		UserID:        in.UserID,
		MailboxID:     in.MailboxID,
		SentMessageID: in.SentMessageID,
		Source:        in.Source,
		MailFrom:      in.MailFrom,
		HeaderFrom:    in.HeaderFrom,
		Recipients:    in.Recipients,
	})
	return id, nil
}

func (a *App) sendQueueWorker(ctx context.Context) {
	a.log.Info("send queue worker started")
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			a.log.Info("send queue worker stopped")
			return
		default:
		}
		if err := a.processDueSendQueue(ctx); err != nil {
			a.log.Warn("send queue worker failed", "error", err)
		}
		select {
		case <-ctx.Done():
			a.log.Info("send queue worker stopped")
			return
		case <-ticker.C:
		}
	}
}

func (a *App) processDueSendQueue(ctx context.Context) error {
	if strings.TrimSpace(a.config().SMTPHost) == "" {
		return nil
	}
	if err := a.recoverStaleSendQueueItems(ctx); err != nil {
		return err
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM send_queue WHERE (status=? OR (status=? AND attempt_count<max_attempts)) AND next_attempt_at<=? ORDER BY next_attempt_at, created_at LIMIT 20`, sendQueueStatusQueued, sendQueueStatusFailed, queueTimestamp(a.now().UTC()))
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sem := make(chan struct{}, sendQueueConcurrency)
	done := make(chan struct{}, len(ids))
	for _, id := range ids {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case sem <- struct{}{}:
		}
		go func(id string) {
			defer func() {
				<-sem
				done <- struct{}{}
			}()
			a.processSendQueueItem(ctx, id)
		}(id)
	}
	for range ids {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
	}
	return nil
}

func (a *App) recoverStaleSendQueueItems(ctx context.Context) error {
	cutoff := queueTimestamp(a.now().UTC().Add(-sendQueueStaleAfter))
	nowText := queueTimestamp(a.now().UTC())
	rows, err := a.db.QueryContext(ctx, `SELECT id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,attempt_count,max_attempts,lease_token FROM send_queue WHERE status=? AND (lease_until<=? OR (lease_until IS NULL AND updated_at<=?)) LIMIT 20`, sendQueueStatusSending, nowText, cutoff)
	if err != nil {
		return err
	}
	defer rows.Close()
	var items []sendQueueItem
	// 这里不再把邮件正文（mime_base64）读出来：恢复要的是租约和尝试次数，
	// 一次捞 20 封带大附件的邮件就是几百 MB 内存。载荷在 claim 时单行读取，
	// 真坏了也在那一步收尾成失败。
	for rows.Next() {
		var item sendQueueItem
		var recipientsJSON string
		if err := rows.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.SentMessageID, &item.MessageID, &item.Source, &item.MailFrom, &item.HeaderFrom, &recipientsJSON, &item.AttemptCount, &item.MaxAttempts, &item.LeaseToken); err != nil {
			return err
		}
		item.Recipients = jsonDecodeSlice(recipientsJSON)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	now := queueTimestamp(a.now().UTC())
	for _, item := range items {
		delivered, deferred, err := a.readSendQueueMarker(item.ID)
		if err != nil {
			// 单行标记读不出来（比如权限错误）不能让整轮恢复失败：否则下面
			// 到期的正常队列行每 10 秒都被跳过，和这行无关的信全部饿死。
			a.log.Warn("failed to inspect send queue delivered marker", "id", item.ID, "error", err)
			continue
		}
		if delivered && len(deferred) > 0 {
			if err := a.deferSendQueueRecipients(ctx, item, deferred); err != nil {
				a.log.Warn("failed to reschedule recovered deferred recipients", "id", item.ID, "error", err)
			}
			continue
		}
		if delivered {
			if err := a.markSendQueueDelivered(ctx, item); err != nil {
				a.log.Warn("failed to mark recovered send delivered", "id", item.ID, "error", err)
			}
			continue
		}
		if item.AttemptCount >= item.MaxAttempts {
			// 最后一次尝试时进程崩了，没有投递标记 —— 结果未知。
			// 以前这类行永远停在 sending（查询里被 attempt_count<max_attempts 过滤掉），
			// 既不发也不报失败。这里收尾成 failed，交给人工/审计。
			a.failSendQueueRow(ctx, item, "send attempt interrupted after the last allowed attempt")
			continue
		}
		// 这里必须重新核对租约期限：SELECT 之后 worker 可能已经续租，续租只改
		// lease_until/updated_at，lease_token 和 status 都不变。只比 token 会把
		// 仍在 sendSMTP 的行重置成 queued，被另一个 worker 再投一次。
		res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,next_attempt_at=?,last_error=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status=? AND lease_token=? AND (lease_until<=? OR (lease_until IS NULL AND updated_at<=?))`, sendQueueStatusQueued, now, "send attempt interrupted", now, item.ID, sendQueueStatusSending, item.LeaseToken, nowText, cutoff)
		if err != nil {
			a.log.Warn("failed to recover stale send queue item", "id", item.ID, "error", err)
			continue
		}
		if n, _ := res.RowsAffected(); n > 0 {
			a.recordSendAudit(ctx, sendAuditRetry, sendQueueStatusQueued, sendAuditInputFromQueue(item, "send attempt interrupted"))
		}
	}
	return nil
}

// renewSendQueueLease 把仍属于本次投递的行租约往后推。租约已被别的 worker 接管
// （lease_token 变了）或行已进入终态时返回 false，调用方据此停止续租。
func (a *App) renewSendQueueLease(item sendQueueItem) (bool, error) {
	return a.renewSendQueueLeaseCtx(context.Background(), item)
}

// renewSendQueueLeaseCtx 续租时使用调用方 ctx 并限时 10s，停机或 SQLite 卡住时不会无限阻塞（BUG-019/030/042）。
func (a *App) renewSendQueueLeaseCtx(ctx context.Context, item sendQueueItem) (bool, error) {
	now := a.now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET lease_until=?,updated_at=? WHERE id=? AND status=? AND lease_token=?`,
		queueTimestamp(now.Add(sendQueueLeaseDuration)), queueTimestamp(now), item.ID, sendQueueStatusSending, item.LeaseToken)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	return true, nil
}

// startSendLeaseRenewal 在投递期间定期续租，返回停止函数和「租约已丢」信号。
// 信号必须在投递结束后被检查：租约在 SMTP 对话中途丢失时，另一个 worker 可能
// 已经接管这一行并重新投递，本次发送的结果无论成功失败都不能再当作唯一真相。
func (a *App) startSendLeaseRenewal(ctx context.Context, item sendQueueItem) (func(), <-chan struct{}) {
	done := make(chan struct{})
	lost := make(chan struct{})
	go func() {
		ticker := time.NewTicker(sendQueueLeaseRenewalInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				ok, err := a.renewSendQueueLeaseCtx(ctx, item)
				if err != nil {
					a.log.Warn("failed to renew send queue lease", "id", item.ID, "error", err)
					continue
				}
				if !ok {
					// 已被接管/已终态：继续续租只会拖住别人的恢复逻辑。
					close(lost)
					return
				}
			}
		}
	}()
	stop := func() {
		select {
		case <-done:
		default:
			close(done)
		}
	}
	return stop, lost
}

// sendQueueLeaseHeld 在真正开始 SMTP 对话前再确认一次租约仍在自己手上。
// 续租走的是每分钟一次的后台协程，最长有 1 分钟的空窗：如果这段时间里本行被
// 取消/重排/接管，接着投递就是一次重复投递。
func (a *App) sendQueueLeaseHeld(ctx context.Context, item sendQueueItem) bool {
	var n int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM send_queue WHERE id=? AND status=? AND lease_token=?`, item.ID, sendQueueStatusSending, item.LeaseToken).Scan(&n); err != nil {
		// 查不出来时不投递（fail-closed）：租约到期后恢复逻辑会重新排期，宁可延迟也不重复发信（BUG-018）。
		a.log.Warn("failed to confirm send queue lease; skipping delivery", "id", item.ID, "error", err)
		return false
	}
	return n > 0
}

func (a *App) processSendQueueItem(ctx context.Context, id string) {
	item, err := a.claimSendQueueItem(ctx, id)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to claim send queue item", "id", id, "error", err)
		}
		return
	}
	stopRenewal, leaseLost := a.startSendLeaseRenewal(ctx, item)
	defer stopRenewal()
	if !a.sendQueueLeaseHeld(ctx, item) {
		a.log.Warn("send queue lease changed before delivery; skipping", "id", item.ID)
		return
	}
	// 入队后用户被禁用、邮箱或域名被停用时，不能继续从该身份外发。
	if ok, serr := a.sendQueueSenderActive(ctx, item); serr != nil || !ok {
		if serr != nil {
			a.log.Warn("failed to verify send queue sender state", "id", item.ID, "error", serr)
		}
		a.failSendQueueRow(ctx, item, "sender domain/mailbox disabled")
		return
	}
	result, err := a.sendSMTP(item.MailFrom, item.Recipients, item.MIMEBytes)
	leaseGone := false
	select {
	case <-leaseLost:
		leaseGone = true
	default:
	}
	// 即使整封最终失败（比如所有收件人都是 5xx），5xx 的地址也要留回执；
	// 只记 queue.last_error 的话状态接口仍然看不到哪个地址被永久拒绝。
	permanentRejected := map[string]string{}
	for rcpt, reason := range result.Rejected {
		if _, deferred := result.Deferred[rcpt]; !deferred {
			permanentRejected[rcpt] = reason
		}
	}
	if len(permanentRejected) > 0 {
		a.recordRejectedSendRecipients(ctx, item, permanentRejected)
	}
	if err != nil {
		a.markSendQueueFailed(ctx, item, err)
		return
	}
	if len(result.Deferred) > 0 && !leaseGone {
		// 已接受的收件人这次已经收到；本行只保留 4xx 地址和报文，按退避重试，
		// 避免整封重发造成重复投递，也避免 4xx 地址被永久丢弃（BUG-027）。
		if err := a.deferSendQueueRecipients(ctx, item, result.Deferred); err != nil {
			a.log.Warn("failed to reschedule deferred recipients", "id", item.ID, "error", err)
		}
		return
	}
	if len(result.Deferred) > 0 && leaseGone {
		// 租约丢了但仍有 4xx 收件人：标记里带上剩余收件人，接管者只重投这部分，
		// 既不重复投给已接受的地址，也不把 4xx 地址当成已投递（r08 BUG-004）。
		if err := a.writeSendQueueDeferredMarker(item.ID, result.Deferred); err != nil {
			a.log.Warn("failed to persist send queue deferred marker", "id", item.ID, "error", err)
		}
		a.log.Error("send queue lease lost during delivery; deferred recipients recorded in marker", "id", item.ID, "message", item.SentMessageID)
		if err := a.deferSendQueueRecipients(ctx, item, result.Deferred); err != nil && !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to reschedule deferred recipients", "id", item.ID, "error", err)
		}
		return
	}
	if err := a.writeSendQueueDeliveredMarker(item.ID); err != nil {
		a.log.Warn("failed to persist send queue delivered marker", "id", item.ID, "error", err)
	}
	if leaseGone {
		// 租约在对话中途丢了：信可能已经投出去，但这一行已归别人。写下的
		// delivered 标记是唯一能阻止对方重复投递的依据，必须留下来。
		a.log.Error("send queue lease lost during delivery; delivered marker written to prevent duplicate send", "id", item.ID, "message", item.SentMessageID)
	}
	if err := a.markSendQueueDelivered(ctx, item); err != nil {
		a.log.Warn("failed to mark send queue delivered", "id", item.ID, "error", err)
		return
	}
}

// recordRejectedSendRecipients persists permanent 5xx RCPT failures. Without this
// the queue row is marked delivered and the status API reports every recipient as
// relayed, even though one address was never accepted.
func (a *App) recordRejectedSendRecipients(ctx context.Context, item sendQueueItem, rejected map[string]string) {
	now := queueTimestamp(a.now().UTC())
	for recipient, reason := range rejected {
		externalID := "smtp-reject:" + item.ID + ":" + normalizeEmail(recipient)
		_, err := a.db.ExecContext(ctx, `INSERT OR IGNORE INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`, newID("dev"), externalID, "smtp", item.ID, item.SentMessageID, item.MessageID, normalizeEmail(recipient), "rejected", reason, now, now)
		if err != nil {
			a.log.Warn("failed to record rejected recipient", "queue", item.ID, "recipient", recipient, "error", err)
		}
	}
}

// deferSendQueueRecipients 把本行收窄为只剩临时失败（4xx）的收件人，保留报文，
// 状态置 failed 并按退避排期；达到最大次数时为终态。
func (a *App) deferSendQueueRecipients(ctx context.Context, item sendQueueItem, deferred map[string]string) error {
	remaining := make([]string, 0, len(deferred))
	reasons := make([]string, 0, len(deferred))
	for _, rcpt := range item.Recipients {
		if reason, ok := deferred[rcpt]; ok {
			remaining = append(remaining, rcpt)
			reasons = append(reasons, rcpt+": "+reason)
		}
	}
	if len(remaining) == 0 {
		for rcpt, reason := range deferred {
			remaining = append(remaining, rcpt)
			reasons = append(reasons, rcpt+": "+reason)
		}
	}
	now := a.now().UTC()
	nextAttempt := now.Add(sendRetryDelay(item.AttemptCount))
	terminal := item.AttemptCount >= item.MaxAttempts
	if terminal {
		nextAttempt = now.Add(365 * 24 * time.Hour)
	}
	lastError := "recipients deferred: " + strings.Join(reasons, "; ")
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,recipients_json=?,next_attempt_at=?,last_error=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status=? AND lease_token=?`,
		sendQueueStatusFailed, jsonEncode(remaining), queueTimestamp(nextAttempt), lastError, queueTimestamp(now), item.ID, sendQueueStatusSending, item.LeaseToken)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	_ = a.deleteSendQueueDeliveredMarker(item.ID)
	event := sendAuditRetry
	if terminal {
		event = sendAuditFailed
	}
	auditItem := item
	auditItem.Recipients = remaining
	a.recordSendAudit(ctx, event, sendQueueStatusFailed, sendAuditInputFromQueue(auditItem, lastError))
	return nil
}

func (a *App) markSendQueueDelivered(ctx context.Context, item sendQueueItem) error {
	now := queueTimestamp(a.now().UTC())
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,delivered_at=?,updated_at=?,last_error='',mime_base64='',lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status=? AND lease_token=?`, sendQueueStatusDelivered, now, now, item.ID, sendQueueStatusSending, item.LeaseToken)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	_ = a.deleteSendQueueDeliveredMarker(item.ID)
	a.recordSendAudit(ctx, sendAuditDelivered, sendQueueStatusDelivered, sendAuditInputFromQueue(item, ""))
	return nil
}

// sendQueueSenderActive 复核投递前发件身份仍有效：用户未禁用、邮箱与域名均 active。
func (a *App) sendQueueSenderActive(ctx context.Context, item sendQueueItem) (bool, error) {
	var n int
	err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM mailboxes mb JOIN users u ON u.id=mb.user_id JOIN domains d ON d.id=mb.domain_id WHERE mb.id=? AND mb.status='active' AND d.status='active' AND COALESCE(u.disabled,0)=0`, item.MailboxID).Scan(&n)
	return n > 0, err
}

// domainActive 报告域名是否仍为 active。
func (a *App) domainActive(ctx context.Context, domainID string) (bool, error) {
	var n int
	err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM domains WHERE id=? AND status='active'`, domainID).Scan(&n)
	return n > 0, err
}

func (a *App) claimSendQueueItem(ctx context.Context, id string) (sendQueueItem, error) {
	nowTime := a.now().UTC()
	now := queueTimestamp(nowTime)
	leaseToken := newID("lease")
	leaseUntil := queueTimestamp(nowTime.Add(sendQueueLeaseDuration))
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,attempt_count=attempt_count+1,updated_at=?,lease_owner=?,lease_token=?,lease_until=? WHERE id=? AND (status=? OR (status=? AND attempt_count<max_attempts)) AND next_attempt_at<=? AND (lease_until IS NULL OR lease_until<=?)`, sendQueueStatusSending, now, a.workerID, leaseToken, leaseUntil, id, sendQueueStatusQueued, sendQueueStatusFailed, now, now)
	if err != nil {
		return sendQueueItem{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sendQueueItem{}, sql.ErrNoRows
	}
	var item sendQueueItem
	var recipientsJSON, mimeBase64 string
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,attempt_count,max_attempts,lease_token FROM send_queue WHERE id=? AND lease_token=?`, id, leaseToken)
	if err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.SentMessageID, &item.MessageID, &item.Source, &item.MailFrom, &item.HeaderFrom, &recipientsJSON, &mimeBase64, &item.AttemptCount, &item.MaxAttempts, &item.LeaseToken); err != nil {
		return sendQueueItem{}, err
	}
	item.Recipients = jsonDecodeSlice(recipientsJSON)
	// 上一次投递其实已经成功、只是没来得及把行标成 delivered：这时不能重发。
	// 标记按 queue id 存，与 lease_token 无关，接管者也能看见。
	if delivered, deferred, markerErr := a.readSendQueueMarker(item.ID); markerErr == nil && delivered {
		if len(deferred) > 0 {
			if err := a.deferSendQueueRecipients(ctx, item, deferred); err != nil {
				a.log.Warn("failed to reschedule recovered deferred recipients", "id", item.ID, "error", err)
			}
			return sendQueueItem{}, sql.ErrNoRows
		}
		if err := a.markSendQueueDelivered(ctx, item); err != nil {
			a.log.Warn("failed to mark recovered send delivered", "id", item.ID, "error", err)
		}
		return sendQueueItem{}, sql.ErrNoRows
	}
	if strings.TrimSpace(mimeBase64) == "" {
		// 报文被清理（或写坏）的行仍可能被 claim（failed + 重试）：这时发出去
		// 就是一封空信，直接判失败，等用户重新发送。
		a.failSendQueueRow(ctx, item, "stored message payload is missing")
		return sendQueueItem{}, sql.ErrNoRows
	}
	mimeBytes, err := base64.StdEncoding.DecodeString(mimeBase64)
	if err != nil {
		// 载荷坏了就别再放回队列：否则每 10 秒重试一次、永远是这条。
		a.failSendQueueRow(ctx, item, "stored message payload is corrupt")
		return sendQueueItem{}, sql.ErrNoRows
	}
	item.MIMEBytes = mimeBytes
	return item, nil
}

// sendQueueFailureOutcomeUnknown 判断失败原因是不是「正文已写完但没读到最终 250」。
// 这种状态服务器很可能已经把信收下了，任何重试都可能变成重复投递。
// 崩溃恢复在最后一次尝试时也会留下「send attempt interrupted after the last
// allowed attempt」——同样是结果未知，必须和 delivery outcome unknown 同等对待，
// 否则队列行会渲染可点的「重试」，用户一点就重复投递。
func sendQueueFailureOutcomeUnknown(lastError string) bool {
	return strings.Contains(lastError, "delivery outcome unknown") ||
		strings.Contains(lastError, "send attempt interrupted after the last allowed attempt")
}

func (a *App) markSendQueueFailed(ctx context.Context, item sendQueueItem, sendErr error) {
	now := a.now().UTC()
	status := sendQueueStatusFailed
	permanent := permanentSMTPFailure(sendErr)
	nextAttempt := now.Add(sendRetryDelay(item.AttemptCount))
	terminal := item.AttemptCount >= item.MaxAttempts || permanent
	if terminal {
		nextAttempt = now.Add(365 * 24 * time.Hour)
	}
	// 只有「正文已写完但没读到 250」这类结果未知的行才清掉报文：重发等于
	// 重复投递，报文再留着也没人会发。普通 5xx 终态保留报文——列表页的
	// 手工「重试」要靠它，7 天后由清理任务统一清空（清空后接口标不可重试）。
	clearMIME := 0
	if terminal && errors.Is(sendErr, errDeliveryUnknown) {
		clearMIME = 1
	}
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,next_attempt_at=?,last_error=?,updated_at=?,mime_base64=CASE WHEN ?=1 THEN '' ELSE mime_base64 END,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status=? AND lease_token=?`, status, queueTimestamp(nextAttempt), sendErr.Error(), queueTimestamp(now), clearMIME, item.ID, sendQueueStatusSending, item.LeaseToken)
	if err != nil {
		a.log.Warn("failed to mark send queue failed", "id", item.ID, "error", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	event := sendAuditRetry
	if terminal {
		event = sendAuditFailed
	}
	a.recordSendAudit(ctx, event, status, sendAuditInputFromQueue(item, sendErr.Error()))
}

// permanentSMTPFailure 判断是不是「重试也没用」的 5xx（收件人不存在、被拒收等）。
// 421/450/451/452/455 是临时性错误，仍按退避重试。
func permanentSMTPFailure(err error) bool {
	// 「已经写完正文、但没读到最终 250」：服务器很可能已经收下，重试等于重复投递。
	if errors.Is(err, errDeliveryUnknown) {
		return true
	}
	var smtpErr *textproto.Error
	if !errors.As(err, &smtpErr) {
		return false
	}
	switch smtpErr.Code {
	case 421, 450, 451, 452, 455:
		return false
	}
	return smtpErr.Code >= 500 && smtpErr.Code < 600
}

// failSendQueueRow 把一行直接收尾成失败（不再重试）：载荷损坏、或者最后一次
// 尝试时进程崩溃导致结果未知。以前这两种情况会让行永远停在 sending。
func (a *App) failSendQueueRow(ctx context.Context, item sendQueueItem, reason string) {
	now := a.now().UTC()
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,next_attempt_at=?,last_error=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status=? AND lease_token=?`,
		sendQueueStatusFailed, queueTimestamp(now.Add(365*24*time.Hour)), reason, queueTimestamp(now), item.ID, sendQueueStatusSending, item.LeaseToken)
	if err != nil {
		a.log.Warn("failed to mark send queue row failed", "id", item.ID, "error", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	a.recordSendAudit(ctx, sendAuditFailed, sendQueueStatusFailed, sendAuditInputFromQueue(item, reason))
}

// sendQueueTerminalAttemptHorizon 用来区分「退避重试已排期」和「不会再自动重试」：
// 自动重试的退避最长 6 小时，终态行由 markSendQueueFailed / failSendQueueRow 把
// next_attempt_at 推到 365 天后。48 小时足够覆盖退避，又不会把终态误判成待重试。
const sendQueueTerminalAttemptHorizon = 48 * time.Hour

// sendQueueRetryState 是前端文案、重试按钮与服务端调度共用的唯一判断：
// 不要在前端再各自猜 next_attempt_at 的哨兵值。
func sendQueueRetryState(status string, attemptCount, maxAttempts int, nextAttemptAt, now time.Time) string {
	if status != sendQueueStatusFailed {
		return ""
	}
	if attemptCount >= maxAttempts {
		return "terminal"
	}
	if !nextAttemptAt.IsZero() && nextAttemptAt.After(now.Add(sendQueueTerminalAttemptHorizon)) {
		return "terminal"
	}
	return "scheduled"
}

func sendRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delays := []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour, 6 * time.Hour}
	if attempt > len(delays) {
		return delays[len(delays)-1]
	}
	return delays[attempt-1]
}

type sendAuditInput struct {
	QueueID       string
	UserID        string
	MailboxID     string
	SentMessageID string
	Source        string
	MailFrom      string
	HeaderFrom    string
	Recipients    []string
	Error         string
}

func sendAuditInputFromQueue(item sendQueueItem, errorText string) sendAuditInput {
	return sendAuditInput{
		QueueID:       item.ID,
		UserID:        item.UserID,
		MailboxID:     item.MailboxID,
		SentMessageID: item.SentMessageID,
		Source:        item.Source,
		MailFrom:      item.MailFrom,
		HeaderFrom:    item.HeaderFrom,
		Recipients:    item.Recipients,
		Error:         errorText,
	}
}

func (a *App) recordSendAudit(ctx context.Context, event, status string, in sendAuditInput) {
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "unknown"
	}
	id := newID("audit")
	createdAt := a.now().UTC()
	item := SendAuditEvent{ID: id, QueueID: in.QueueID, MailboxID: in.MailboxID, SentMessageID: in.SentMessageID, Source: source, Event: event, Status: status, MailFrom: normalizeEmail(in.MailFrom), HeaderFrom: normalizeEmail(in.HeaderFrom), Recipients: dedupeRecipientAddresses(in.Recipients), Error: in.Error, CreatedAt: createdAt}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		a.log.Warn("failed to start send audit transaction", "event", event, "error", err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO send_audit_events(id,queue_id,user_id,mailbox_id,sent_message_id,source,event,status,mail_from,header_from,recipients_json,error,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, in.QueueID, in.UserID, in.MailboxID, in.SentMessageID, source, event, status, item.MailFrom, item.HeaderFrom, jsonEncode(item.Recipients), in.Error, createdAt.Format(time.RFC3339Nano)); err != nil {
		a.log.Warn("failed to record send audit", "event", event, "error", err)
		return
	}
	if err := a.enqueueStatusWebhook(ctx, tx, "audit:"+id, "send."+event, in.MailboxID, item); err != nil {
		// webhook 只是外发通知，入队失败不能把审计行一起回滚：
		// 审计是本地唯一可信记录，丢了就查不到这封信发生过什么。
		a.log.Warn("failed to enqueue send status webhook", "event", event, "error", err)
	}
	if err := tx.Commit(); err != nil {
		a.log.Warn("failed to commit send audit", "event", event, "error", err)
	}
}

func (a *App) sendQueueDeliveredMarkerPath(id string) string {
	safeID := filepath.Base(strings.TrimSpace(id))
	if safeID == "" || safeID == "." {
		safeID = "unknown"
	}
	return filepath.Join(a.config().DataDir, sendQueueDeliveredMarkerDir, safeID+".marker")
}

func (a *App) writeSendQueueDeliveredMarker(id string) error {
	path := a.sendQueueDeliveredMarkerPath(id)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, filepath.Base(path)+"."+newID("tmp"))
	if err := os.WriteFile(tmp, []byte(a.now().UTC().Format(time.RFC3339Nano)), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// sendQueueMarkerPayload 是投递标记的 JSON 形式。Deferred 非空表示：已接受的收件人
// 已投出，但这些 4xx 收件人仍需重投（r08 BUG-004）。旧标记只有时间戳，视为整封已投递。
type sendQueueMarkerPayload struct {
	WrittenAt string            `json:"writtenAt"`
	Deferred  map[string]string `json:"deferred,omitempty"`
}

// writeSendQueueDeferredMarker 在租约丢失时写入带剩余收件人的标记，接管者据此只重投这部分。
func (a *App) writeSendQueueDeferredMarker(id string, deferred map[string]string) error {
	path := a.sendQueueDeliveredMarkerPath(id)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	body, err := json.Marshal(sendQueueMarkerPayload{WrittenAt: a.now().UTC().Format(time.RFC3339Nano), Deferred: deferred})
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, filepath.Base(path)+"."+newID("tmp"))
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// readSendQueueMarker 返回标记是否存在，以及其中记录的待重投收件人（可能为空）。
func (a *App) readSendQueueMarker(id string) (bool, map[string]string, error) {
	body, err := os.ReadFile(a.sendQueueDeliveredMarkerPath(id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil, nil
		}
		return false, nil, err
	}
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "{") {
		var payload sendQueueMarkerPayload
		if json.Unmarshal([]byte(trimmed), &payload) == nil && len(payload.Deferred) > 0 {
			return true, payload.Deferred, nil
		}
	}
	return true, nil, nil
}

func (a *App) hasSendQueueDeliveredMarker(id string) (bool, error) {
	_, err := os.Stat(a.sendQueueDeliveredMarkerPath(id))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (a *App) deleteSendQueueDeliveredMarker(id string) error {
	err := os.Remove(a.sendQueueDeliveredMarkerPath(id))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		a.log.Warn("failed to remove send queue delivered marker", "id", id, "error", err)
		return err
	}
	return nil
}

func (a *App) authorizedSender(ctx context.Context, mb *Mailbox, from string) (string, string, error) {
	from = normalizeEmail(from)
	if from == "" {
		from = normalizeEmail(mb.Address)
	}
	if from == normalizeEmail(mb.Address) {
		return normalizeEmail(mb.Address), mb.DisplayName, nil
	}
	var displayName string
	var enabled int
	err := a.db.QueryRowContext(ctx, `SELECT display_name,enabled FROM send_as_grants WHERE mailbox_id=? AND address=?`, mb.ID, from).Scan(&displayName, &enabled)
	if err == nil {
		if enabled == 0 {
			return "", "", errSenderNotAuthorized
		}
		return from, strings.TrimSpace(displayName), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	var aliasDestination string
	err = a.db.QueryRowContext(ctx, `SELECT destination FROM aliases WHERE source=? AND enabled=1`, from).Scan(&aliasDestination)
	if err == nil {
		for _, destination := range strings.Split(aliasDestination, ",") {
			if normalizeEmail(destination) == normalizeEmail(mb.Address) {
				return from, mb.DisplayName, nil
			}
		}
	}
	return "", "", errSenderNotAuthorized
}
