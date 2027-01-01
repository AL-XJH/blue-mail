package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

	sendQueueStaleAfter   = 15 * time.Minute
	sendQueueConcurrency  = 4
	sendQueueScanInterval = 10 * time.Second

	sendQueueDeliveredMarkerDir = "send_queue_delivered"
)

// errSendQueueInFlight says a resubmission carrying the same Message-ID lost
// the race with the worker claiming the existing row: the new payload was
// never stored, so the caller must not report success.
var errSendQueueInFlight = errors.New("a message with the same Message-ID is being delivered")

var errSendRelayUnavailable = errors.New("SMTP relay unavailable")

type sendQueueInput struct {
	UserID               string
	MailboxID            string
	SentMessageID        string
	MessageID            string
	Source               string
	MailFrom             string
	HeaderFrom           string
	Recipients           []string
	MIMEBytes            []byte
	Now                  time.Time
	submissionRecipients []string                // 别名展开和本地分流前的 RCPT。
	expectedRelay        *submissionRelayVersion // SMTP DATA 预检时看到的队列版本，空 ID 表示新提交。
	batchSubmissionAudit bool                    // New SQLite submissions have no Sent copy refresh between the events.
}

type sendQueueItem struct {
	ID               string
	UserID           string
	MailboxID        string
	SentMessageID    string
	MessageID        string
	Source           string
	MailFrom         string
	HeaderFrom       string
	Recipients       []string
	MIMEBytes        []byte
	AttemptCount     int
	MaxAttempts      int
	LeaseToken       string
	markerValidAfter string
	legacyMarker     bool // 恢复旧版队列 ID 标记时只清理原文件。
}

func (a *App) enqueueSend(ctx context.Context, in sendQueueInput) (string, error) {
	return a.enqueueDelivery(ctx, &in, nil)
}

// EncodeToString 会为编码结果分配临时字节切片，再复制成数据库所需的字符串。
// 大报文直接分块编码到预留好容量的 Builder，避免同时持有两份完整的 base64。
func encodeSendQueueMIME(raw []byte) string {
	if len(raw) < 24<<10 {
		return base64.StdEncoding.EncodeToString(raw)
	}
	return encodeLargeSendQueueMIME(raw)
}

func encodeLargeSendQueueMIME(raw []byte) string {
	var encoded strings.Builder
	encoded.Grow(base64.StdEncoding.EncodedLen(len(raw)))
	// 中间块按 3 字节对齐，只有最后一块可以产生填充。
	var block [32 << 10]byte
	for len(raw) > 0 {
		n := min(len(raw), len(block)/4*3)
		base64.StdEncoding.Encode(block[:], raw[:n])
		encoded.Write(block[:base64.StdEncoding.EncodedLen(n)])
		raw = raw[n:]
	}
	return encoded.String()
}

// 同一封 SMTP 邮件的本地和外发任务必须同时可见。先检查并写入中继，
// 避免将本次混合投递的本地任务误判为并发提交。标记清理和审计留到提交后。
func (a *App) enqueueDelivery(ctx context.Context, in *sendQueueInput, jobs []localDeliveryJob) (string, error) {
	var mimeBase64 string
	if in != nil {
		// 上游已按外发收件人扣额度。此时停用中继必须进入失败补偿路径，
		// 否则 Webmail 和 Open API 会在没有队列任务时返回发送成功。
		if strings.TrimSpace(a.config().SMTPHost) == "" {
			return "", errSendRelayUnavailable
		}
		// 部分地址无效时不能只交接剩余地址和本地任务。先检查原始换行，
		// 避免归一化删除换行后变成另一个有效地址。
		for _, rcpt := range in.Recipients {
			if strings.ContainsAny(rcpt, "\r\n") || strings.TrimSpace(rcpt) == "" {
				return "", errInvalidRecipient
			}
		}
		recipients, dropped := dedupeRecipientAddressesWithDropped(in.Recipients)
		if len(recipients) == 0 || len(dropped) > 0 {
			return "", errInvalidRecipient
		}
		normalized := *in
		normalized.Recipients = recipients
		in = &normalized
		mimeBase64 = encodeSendQueueMIME(in.MIMEBytes)
	} else if len(jobs) == 0 {
		return "", nil
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var id string
	var resubmitted bool
	if in != nil {
		id, resubmitted, err = a.enqueueSendTx(ctx, tx, *in, mimeBase64)
		if err != nil {
			return "", err
		}
	}
	if len(jobs) > 0 {
		if err := a.enqueueLocalJobs(ctx, tx, jobs); err != nil {
			return "", err
		}
	}
	if in == nil {
		return "", tx.Commit()
	}
	// accepted 审计在提交后尽力写入，不能作为重放判断的唯一依据。
	if in.submissionRecipients != nil && a.config().DBDriver == databaseDriverSQLite {
		if _, err := tx.ExecContext(ctx, `INSERT INTO relay_submission_envelopes(queue_id,recipients_json) VALUES(?,?)
   ON CONFLICT(queue_id) DO UPDATE SET recipients_json=excluded.recipients_json`, id, jsonEncode(in.submissionRecipients)); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	if resubmitted {
		// The marker lives outside the database transaction. Remove it only after
		// commit so a failed commit cannot erase evidence for the previous attempt.
		_ = a.deleteSendQueueDeliveredMarker(id)
	}
	audit := sendAuditInput{
		QueueID:       id,
		UserID:        in.UserID,
		MailboxID:     in.MailboxID,
		SentMessageID: in.SentMessageID,
		Source:        in.Source,
		MailFrom:      in.MailFrom,
		HeaderFrom:    in.HeaderFrom,
		Recipients:    in.Recipients,
	}
	if in.batchSubmissionAudit {
		a.recordNewSubmissionAudits(ctx, audit, in.submissionRecipients)
	} else {
		a.recordSendAudit(ctx, sendAuditQueued, sendQueueStatusQueued, audit)
	}
	return id, nil
}

func insertSendQueueRow(ctx context.Context, tx *sql.Tx, driver, query string, args []any) (int64, error) {
	// MySQL 的 INSERT IGNORE 也会将字段截断等错误降为警告。正常插入，
	// 仅在唯一键冲突时按未插入处理，交给原有的重投校验。
	if driver != databaseDriverMySQL {
		query = insertIgnoreSQL(driver, query, `(mailbox_id,source,message_id) WHERE message_id<>''`)
	}
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		if driver == databaseDriverMySQL && isUniqueViolation(err) {
			return 0, nil
		}
		return 0, err
	}
	return res.RowsAffected()
}

func (a *App) enqueueSendTx(ctx context.Context, tx *sql.Tx, in sendQueueInput, mimeBase64 string) (string, bool, error) {
	if prior := in.expectedRelay; prior != nil && prior.adoptFolderID != "" {
		if _, err := a.lockSubmissionCopy(ctx, tx, in.SentMessageID, in.MailboxID, prior.adoptFolderID, in.MessageID); err != nil {
			return "", false, err
		}
	}
	now := in.Now.UTC()
	if now.IsZero() {
		now = a.now().UTC()
	}
	id := newID("snd")
	messageID := strings.TrimSpace(in.MessageID)

	recipientsJSON := jsonEncode(in.Recipients)
	query := `INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,next_attempt_at,created_at,updated_at)`
	args := []any{id, in.UserID, in.MailboxID, in.SentMessageID, messageID, in.Source, normalizeEmail(in.MailFrom), normalizeEmail(in.HeaderFrom), recipientsJSON, mimeBase64, sendQueueStatusQueued, queueTimestamp(now), queueTimestamp(now), queueTimestamp(now)}
	newRelay := in.expectedRelay != nil && in.expectedRelay.id == ""
	driver := a.config().DBDriver
	if newRelay && messageID != "" && driver == databaseDriverSQLite {
		query += ` SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,? WHERE ` + submissionLocalHandoffGuard
		args = append(args, in.SentMessageID, in.MailboxID, messageID)
	} else {
		query += ` VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	}
	// 预检没有中继时必须新建成功。已有中继或有效的本地任务都表示预检已失效。
	inserted, err := insertSendQueueRow(ctx, tx, driver, query, args)
	if err != nil {
		return "", false, err
	}
	if inserted > 0 {
		if in.expectedRelay != nil && in.expectedRelay.id != "" {
			return "", false, errSendQueueInFlight
		}
		return id, false, nil
	}
	if newRelay {
		return "", false, errSendQueueInFlight
	}
	if messageID == "" {
		return "", false, sql.ErrNoRows
	}
	// 转发的唯一键标识规则和本地原件。预查询之后可能已有另一方完成投递，
	// 不能沿用客户端重投的覆盖逻辑，取消和失败状态也必须保留。
	if isRuleForwardSource(in.Source) {
		return "", false, errRuleForwardAlreadyQueued
	}
	var existingID, status, updatedAt string
	if err := tx.QueryRowContext(ctx, `SELECT id,status,updated_at FROM send_queue WHERE mailbox_id=? AND source=? AND message_id=? AND message_id<>''`, in.MailboxID, in.Source, messageID).Scan(&existingID, &status, &updatedAt); err != nil {
		return "", false, err
	}
	if expected := in.expectedRelay; expected != nil && (expected.id != existingID || expected.status != status || expected.updatedAt != updatedAt) {
		return "", false, errSendQueueInFlight
	}
	// 只能替换未投递中的已知状态。否则不能把未写入的新载荷报告为成功。
	switch status {
	case sendQueueStatusDelivered, sendQueueStatusCanceled, sendQueueStatusQueued, sendQueueStatusFailed:
	default:
		return "", false, errSendQueueInFlight
	}
	// updated_at 一起匹配：并发重投时双方读到的 status 都是 queued，
	// 只比 status 的话两条 UPDATE 都会成功、后提交的载荷静默覆盖前者。
	// 调用方可能复用上次的 Now，版本仍须前进，不能推迟实际投递时间。
	version := now
	if previous := parseTime(updatedAt); !version.After(previous) {
		version = previous.Add(time.Nanosecond)
	}
	guard := ""
	if in.expectedRelay != nil {
		guard = " AND " + a.submissionReplayGuard()
	}
	res, err := tx.ExecContext(ctx, `UPDATE send_queue SET user_id=?,sent_message_id=?,mail_from=?,header_from=?,recipients_json=?,mime_base64=?,status=?,attempt_count=0,next_attempt_at=?,last_error='',updated_at=?,marker_valid_after=?,delivered_at=NULL,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status=? AND updated_at=? AND (lease_until IS NULL OR lease_until<=?)`+guard,
		in.UserID, in.SentMessageID, normalizeEmail(in.MailFrom), normalizeEmail(in.HeaderFrom), recipientsJSON, mimeBase64, sendQueueStatusQueued, queueTimestamp(now), queueTimestamp(version), queueTimestamp(version), existingID, status, updatedAt, queueTimestamp(a.now()))
	if err != nil {
		return "", false, err
	}
	// 读过来的状态在 UPDATE 之前可能已经被 worker claim 成 sending，
	// 这时 WHERE status 不匹配、新载荷根本没落库。以前不看 RowsAffected
	// 就返回 success：邮件按旧正文/旧收件人发出，调用方却以为已更新。
	if n, _ := res.RowsAffected(); n == 0 {
		return "", false, errSendQueueInFlight
	}
	// 上一轮按收件人写的拒收回执（delivery_events 按 queue_id 关联）
	// 已经描述不了这封信：留着会让状态接口把已全部投递的重投报成
	// partial，也会给新收件人显示旧的拒收原因。与上面的 UPDATE 同事务，
	// 否则 worker 会看到「已重新入队、还挂着旧回执」的中间态。
	if _, err := tx.ExecContext(ctx, `DELETE FROM delivery_events WHERE queue_id=?`, existingID); err != nil {
		return "", false, err
	}
	// 返回标记清理请求，由外层在提交成功后执行。数据库回滚时旧投递结果
	// 仍是当前队列行的恢复依据，不能提前删除。
	return existingID, true, nil
}

func (a *App) sendQueueWorker(ctx context.Context) {
	a.log.Info("send queue worker started")
	ticker := time.NewTicker(sendQueueScanInterval)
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

// 与管理端一致，历史行即使状态不一致也以 delivered_at 为准，领取和恢复时再次复核。
// 重试分支与部分索引共用条件，已耗尽次数的历史记录不参与每轮扫描。
// 即使历史终态排期已到，也不能重新提交结果未知的报文。
// 轮询、原子领取和管理员手动重试共用结果未知的守卫。
const unknownDeliveryReason = "delivery outcome unknown"
const interruptedFinalReason = "send attempt interrupted after the last allowed attempt"
const sendQueueUnknownSQL = "(INSTR(COALESCE(last_error,''),'" + unknownDeliveryReason + "')>0 OR INSTR(COALESCE(last_error,''),'" + interruptedFinalReason + "')>0)"

// A stable terminal value preserves attempt counts and remains a future date
// for older binaries. Check it explicitly wherever failed rows can be claimed.
const sendQueueNoAutoRetryAt = "9999-12-31T23:59:59.000000000Z"
const sendQueueAutoRetrySQL = "attempt_count<max_attempts AND next_attempt_at<>'" + sendQueueNoAutoRetryAt + "' AND NOT " + sendQueueUnknownSQL

func (a *App) sendQueueOutcomeSQL(query string) string {
	if a.config().DBDriver == databaseDriverPostgres {
		return strings.ReplaceAll(query, "INSTR(", "STRPOS(")
	}
	return query
}

const sendQueueRetryWhere = "status='failed' AND delivered_at IS NULL AND " + sendQueueAutoRetrySQL
const sendQueuePollSQL = `SELECT id FROM (
  SELECT id,next_attempt_at,created_at FROM send_queue WHERE status='queued' AND delivered_at IS NULL AND next_attempt_at<=? AND (lease_until IS NULL OR lease_until<=?)
  UNION ALL
  SELECT id,next_attempt_at,created_at FROM send_queue WHERE ` + sendQueueRetryWhere + ` AND next_attempt_at<=? AND (lease_until IS NULL OR lease_until<=?)
  ORDER BY next_attempt_at,created_at LIMIT 20
 ) AS due`

func (a *App) dueSendQueueIDs(ctx context.Context) ([]string, error) {
	// 两个分支按排期合并，先排除仍有租约的行，领取时再原子复核。
	now := queueTimestamp(a.now())
	rows, err := a.db.QueryContext(ctx, a.sendQueueOutcomeSQL(sendQueuePollSQL), now, now, now, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func (a *App) processDueSendQueue(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	started := time.Now()
	// 恢复只写回已发生的投递结果。即使重启时停用了中继，也要处理
	// 已接受、部分成功和结果未知的旧任务，不能让它们一直停在 sending。
	if err := a.recoverStaleSendQueueItems(ctx); err != nil {
		return err
	}
	attempted := make(map[string]struct{})
	for {
		more, err := a.processDueSendQueueBatch(ctx, attempted)
		if err != nil {
			return err
		}
		// Finish the batch before yielding; continue only after a full batch with a successful claim.
		if !more || time.Since(started) >= sendQueueScanInterval {
			return ctx.Err()
		}
	}
}

func (a *App) processDueSendQueueBatch(ctx context.Context, attempted map[string]struct{}) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if strings.TrimSpace(a.config().SMTPHost) == "" {
		return false, nil
	}
	ids, err := a.dueSendQueueIDs(ctx)
	if err != nil || len(ids) == 0 {
		return false, err
	}
	sem := make(chan struct{}, sendQueueConcurrency)
	var claimed atomic.Bool
	// App.Close 会在 worker 退出后关闭数据库。取消时停止派发，
	// 已提交 DATA 的连接必须等到最终答复并写回，外层仍有整体停机时限。
	var active sync.WaitGroup
dispatch:
	for _, id := range ids {
		// A released claim can remain due; leave it for the next scan.
		if _, seen := attempted[id]; seen {
			continue
		}
		select {
		case <-ctx.Done():
			break dispatch
		case sem <- struct{}{}:
		}
		attempted[id] = struct{}{}
		active.Go(func() {
			defer func() { <-sem }()
			if ctx.Err() == nil && strings.TrimSpace(a.config().SMTPHost) != "" {
				if a.processSendQueueItem(ctx, id) {
					claimed.Store(true)
				}
			}
		})
	}
	active.Wait()
	return len(ids) == 20 && claimed.Load(), ctx.Err()
}

const (
	sendQueueClaimPrefix    = "claim_"
	sendQueueDataPrefix     = "smtp_data_"
	sendQueueRecoveryPrefix = "recovery_"
	sendQueueRecoveryWait   = time.Minute
)

// 恢复只接管写回权限，不是一次新 SMTP 投递。首次接管把原投递 token
// 固定在恢复租约里，后续接管只换前缀，崩溃或回执写失败后仍能识别标记。
// newID 的 URL 安全字符集不含冒号，两个 token 合计小于租约列的 128 字节。
func sendQueueAttemptToken(lease string) string {
	if strings.HasPrefix(lease, sendQueueRecoveryPrefix) {
		if _, attempt, ok := strings.Cut(lease, ":"); ok {
			return attempt
		}
	}
	return lease
}

const sendQueueRecoveryDue = "(lease_until<=? OR (lease_until IS NULL AND updated_at<=?))"

func (a *App) recoverStaleSendQueueItems(ctx context.Context) error {
	cutoff := queueTimestamp(a.now().UTC().Add(-sendQueueStaleAfter))
	nowText := queueTimestamp(a.now().UTC())
	columns := `id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,attempt_count,max_attempts,lease_token,marker_valid_after`
	rows, err := a.db.QueryContext(ctx, `SELECT `+columns+` FROM send_queue WHERE status=? AND delivered_at IS NULL AND lease_until<=?
		UNION ALL SELECT `+columns+` FROM send_queue WHERE status=? AND delivered_at IS NULL AND lease_until IS NULL AND updated_at<=? LIMIT 20`,
		sendQueueStatusSending, nowText, sendQueueStatusSending, cutoff)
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
		if err := rows.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.SentMessageID, &item.MessageID, &item.Source, &item.MailFrom, &item.HeaderFrom, &recipientsJSON, &item.AttemptCount, &item.MaxAttempts, &item.LeaseToken, &item.markerValidAfter); err != nil {
			return err
		}
		item.Recipients = jsonDecodeSlice(recipientsJSON)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	recoveryTime := a.now().UTC()
	now := queueTimestamp(recoveryTime)
	for _, item := range items {
		// 先按扫描时的期限接管，再检查标记。原 worker 续租不会换 token，
		// 所以所有分支（包括末次失败、部分成功）都必须在这里复核期限。
		// 短租约也让坏标记暂时退出候选集，避免占满每轮的 20 个名额。
		previousLease := item.LeaseToken
		attempt := sendQueueAttemptToken(previousLease)
		token := newID("recovery") + ":" + attempt
		res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET lease_owner=?,lease_token=?,lease_until=?
			WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=? AND `+sendQueueRecoveryDue,
			a.workerID, token, queueTimestamp(recoveryTime.Add(sendQueueRecoveryWait)), item.ID, sendQueueStatusSending, item.LeaseToken, nowText, cutoff)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			continue
		}
		item.LeaseToken = token
		handled, markerErr := a.recoverSendQueueMarker(ctx, item)
		if markerErr != nil {
			a.log.Warn("failed to recover send queue marker", "id", item.ID, "error", markerErr)
			continue
		}
		if handled {
			continue
		}
		switch {
		case strings.HasPrefix(attempt, sendQueueDataPrefix):
			// The first takeover gives the relay time to answer. No later
			// worker may retry delivery without a definitive result marker.
			if strings.HasPrefix(previousLease, sendQueueRecoveryPrefix) {
				a.markSendQueueFailed(ctx, item, fmt.Errorf("%w: SMTP DATA interrupted", errDeliveryUnknown))
			}
			continue
		case strings.HasPrefix(attempt, sendQueueClaimPrefix):
			a.releaseUnsentClaim(ctx, item.ID, token)
			continue
		}
		// Older binaries did not distinguish a claim from an active DATA transfer.
		if item.AttemptCount >= item.MaxAttempts {
			// 最后一次尝试时进程崩了，没有投递标记 —— 结果未知。
			// 以前这类行永远停在 sending（查询里被 attempt_count<max_attempts 过滤掉），
			// 既不发也不报失败。这里收尾成 failed，交给人工/审计。
			a.failSendQueueRow(ctx, item, interruptedFinalReason)
			continue
		}
		res, err = a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,next_attempt_at=?,last_error=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=?`, sendQueueStatusQueued, now, "send attempt interrupted", now, item.ID, sendQueueStatusSending, item.LeaseToken)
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
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET lease_until=?,updated_at=? WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=? AND lease_until>?`,
		queueTimestamp(now.Add(sendQueueLeaseDuration)), queueTimestamp(now), item.ID, sendQueueStatusSending, item.LeaseToken, queueTimestamp(now))
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	return true, nil
}

// startSendLeaseRenewal 在投递期间定期续租，返回停止函数和「租约已丢」信号。
// 接管后结果由恢复 worker 读取，原连接不能直接写回队列行。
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
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM send_queue WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=? AND lease_until>?`, item.ID, sendQueueStatusSending, item.LeaseToken, queueTimestamp(a.now())).Scan(&n); err != nil {
		// 查不出来时不投递，调用方按本次 token 尝试释放，不能覆盖接管者。
		a.log.Warn("failed to confirm send queue lease; skipping delivery", "id", item.ID, "error", err)
		return false
	}
	return n > 0
}

// beginSendQueueDATA persists the phase with the same lease check as renewal.
// The new token prevents an old claim from writing back after a takeover.
func (a *App) beginSendQueueDATA(ctx context.Context, item sendQueueItem) (string, error) {
	now := a.now().UTC()
	token := newID("smtp_data")
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET lease_token=?,lease_until=?,updated_at=?
 WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=? AND lease_until>?`,
		token, queueTimestamp(now.Add(sendQueueLeaseDuration)), queueTimestamp(now),
		item.ID, sendQueueStatusSending, item.LeaseToken, queueTimestamp(now))
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", sql.ErrNoRows
	}
	return token, nil
}

// 只在尚未写入 SMTP 正文时退还中断的尝试。否则最后一次领取会在
// 租约过期后被当成投递结果未知，导致从未发出的邮件无法重试。
func (a *App) releaseUnsentClaim(parent context.Context, id, token string) {
	if !strings.HasPrefix(sendQueueAttemptToken(token), sendQueueClaimPrefix) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	if _, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,attempt_count=attempt_count-1,
 updated_at=?,lease_owner='',lease_token='',lease_until=NULL
 WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=? AND attempt_count>0`,
		sendQueueStatusQueued, queueTimestamp(a.now()), id, sendQueueStatusSending, token); err != nil {
		a.log.Warn("failed to release unsent queue item", "id", id, "error", err)
	}
}

// 返回是否成功领取，让扫描在整批无法领取时结束并等待下一次轮询。
func (a *App) processSendQueueItem(ctx context.Context, id string) (claimed bool) {
	item, err := a.claimSendQueueItem(ctx, id)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to claim send queue item", "id", id, "error", err)
		}
		return
	}
	claimed = true
	stopRenewal, leaseLost := a.startSendLeaseRenewal(ctx, item)
	defer func() { stopRenewal() }()
	// 已入库的旧信封也必须完整有效。缺失或损坏的 RCPT 不应连接中继。
	if len(item.Recipients) == 0 || slices.ContainsFunc(item.Recipients, func(rcpt string) bool { return !validRecipientAddress(rcpt) }) {
		a.failSendQueueRow(ctx, item, "stored recipient envelope is invalid")
		return
	}
	ok, err := a.sendQueueSenderActive(ctx, item)
	if ctx.Err() != nil {
		a.releaseUnsentClaim(ctx, item.ID, item.LeaseToken)
		return
	}
	if err != nil {
		a.log.Warn("failed to verify send queue sender state", "id", item.ID, "error", err)
		// 查询故障时不投递，也不能把暂时无法核实的身份判成永久停用。
		a.markSendQueueFailed(ctx, item, errors.New("sender authorization check failed"))
		return
	}
	if !ok {
		a.failSendQueueRow(ctx, item, "sender or forwarding authorization no longer valid")
		return
	}
	held := a.sendQueueLeaseHeld(ctx, item)
	if ctx.Err() != nil {
		a.releaseUnsentClaim(ctx, item.ID, item.LeaseToken)
		return
	}
	if !held {
		// 预检期间即使租约已经过期，只要尚未被接管，仍可确认本次未发信。
		a.releaseUnsentClaim(ctx, item.ID, item.LeaseToken)
		a.log.Warn("send queue lease unavailable before delivery; skipping", "id", item.ID)
		return
	}
	// 扫描到领取之间可能已停用中继。用同一份配置判断并拨号，避免
	// 空主机被解析成本机地址，或消耗一次从未发出的尝试。
	cfg := a.config()
	if strings.TrimSpace(cfg.SMTPHost) == "" {
		a.releaseUnsentClaim(ctx, item.ID, item.LeaseToken)
		return
	}
	envelopeFrom := item.MailFrom
	if item.Source == sendSourceVacation {
		// RFC 3834 §3.3：信封使用空反向路径，保留队列中的邮箱身份用于鉴权和审计。
		envelopeFrom = ""
	}
	var dataPhaseErr error
	hooks := &smtpDataHooks{
		beforeData: func() error {
			token, err := a.beginSendQueueDATA(ctx, item)
			if err != nil {
				dataPhaseErr = err
				return err
			}
			stopRenewal()
			item.LeaseToken = token
			stopRenewal, leaseLost = a.startSendLeaseRenewal(ctx, item)
			return nil
		},
		onAccepted: func(result smtpSendResult) {
			a.finishSendQueueAttempt(ctx, item, leaseLost, result, nil)
		},
	}
	result, err := sendSMTPWithConfig(*cfg, envelopeFrom, item.Recipients, item.MIMEBytes, hooks)
	if dataPhaseErr != nil {
		// No bytes were sent. The prior token can refund only an unchanged claim.
		a.releaseUnsentClaim(ctx, item.ID, item.LeaseToken)
		a.log.Warn("failed to record SMTP DATA phase", "id", item.ID, "error", dataPhaseErr)
		return
	}
	if err != nil {
		a.finishSendQueueAttempt(ctx, item, leaseLost, result, err)
	}
	return
}

func (a *App) finishSendQueueAttempt(ctx context.Context, item sendQueueItem, leaseLost <-chan struct{}, result smtpSendResult, err error) {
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
	// RCPT 阶段被临时拒绝的地址没有参与 DATA。明确的 DATA 5xx 只适用于
	// 已通过 RCPT 的地址，转为逐地址回执后，沿用部分投递的标记与重试流程。
	if len(result.Deferred) > 0 && permanentSMTPFailure(err) && !errors.Is(err, errDeliveryUnknown) {
		for _, rcpt := range item.Recipients {
			if _, rejected := result.Rejected[rcpt]; !rejected {
				permanentRejected[rcpt] = err.Error()
			}
		}
		err = nil
	}
	// 已收信后停机不能丢失拒收回执及终态，给写回单独的有限预算。
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	ctx = persist
	markerSaved := false
	// 明确的 5xx 也必须跨崩溃保留，否则恢复会重发整封。临时失败中
	// 已有永久拒收时保留完整结果，确保先补齐回执再收窄重试信封。
	marker := sendQueueMarkerPayload{LeaseToken: item.LeaseToken, Rejected: permanentRejected}
	if err == nil {
		marker.Deferred = result.Deferred
	} else if errors.Is(err, errDeliveryUnknown) {
		marker.Unknown = true
	} else if strings.HasPrefix(item.LeaseToken, sendQueueDataPrefix) || permanentSMTPFailure(err) || len(permanentRejected) > 0 {
		// A definite 4xx after DATA also lets recovery retry safely.
		marker.Failure = &sendQueueFailure{Reason: err.Error(), Permanent: permanentSMTPFailure(err)}
	}
	if err == nil || marker.Unknown || marker.Failure != nil {
		markerErr := a.writeSendQueueMarker(item.ID, marker)
		markerSaved = markerErr == nil
		if markerErr != nil {
			a.log.Warn("failed to persist send queue delivery marker", "id", item.ID, "error", markerErr)
		}
		if leaseGone {
			a.log.Error("send queue lease lost during delivery", "id", item.ID, "message", item.SentMessageID)
		}
	}
	if len(permanentRejected) > 0 {
		if receiptErr := a.recordRejectedSendRecipients(ctx, item, permanentRejected); receiptErr != nil {
			if markerSaved {
				if errors.Is(receiptErr, sql.ErrNoRows) {
					a.discardSupersededMarker(ctx, item)
				}
				// 保留 sending 和结果标记。恢复时只补回执，绝不再次提交 DATA。
				return
			}
			if err == nil || errors.Is(err, errDeliveryUnknown) {
				// DATA 已被接受，但回执和结果标记都无法持久化。禁止重试整封邮件。
				a.markSendQueueFailed(ctx, item, errDeliveryUnknown)
				return
			}
			// SMTP 已明确拒绝 DATA 时，沿用原响应分类和收件人收窄逻辑。
		}
	}
	if err != nil {
		if marker.Failure != nil {
			a.persistSendQueueFailure(ctx, item, *marker.Failure, permanentRejected)
		} else {
			a.markSendQueueFailed(ctx, item, err)
		}
		return
	}
	if len(result.Deferred) > 0 {
		if err := a.deferSendQueueRecipients(ctx, item, result.Deferred); err != nil && !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to reschedule deferred recipients", "id", item.ID, "error", err)
		}
		return
	}
	if err := a.markSendQueueDelivered(ctx, item); err != nil {
		a.log.Warn("failed to mark send queue delivered", "id", item.ID, "error", err)
		return
	}
}

// recordRejectedSendRecipients persists permanent 5xx RCPT failures. Without this
// the queue row is marked delivered and the status API reports every recipient as
// relayed, even though one address was never accepted.
func (a *App) recordRejectedSendRecipients(ctx context.Context, item sendQueueItem, rejected map[string]string) error {
	now := queueTimestamp(a.now())
	if strings.TrimSpace(item.LeaseToken) != "" {
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		// Renew under the write transaction before inserting receipts.
		leaseUntil := queueTimestamp(a.now().UTC().Add(sendQueueLeaseDuration))
		res, err := tx.ExecContext(ctx, "UPDATE send_queue SET lease_until=?,updated_at=? WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=? AND lease_until>?", leaseUntil, now, item.ID, sendQueueStatusSending, item.LeaseToken, now)
		if err != nil {
			return err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return sql.ErrNoRows
		}
		if err := a.recordRejectedSendRecipientsInDB(ctx, tx, item, rejected, now); err != nil {
			return err
		}
		return tx.Commit()
	}
	return a.recordRejectedSendRecipientsInDB(ctx, a.db, item, rejected, now)
}

func (a *App) recordRejectedSendRecipientsInDB(ctx context.Context, db deliveryEventDB, item sendQueueItem, rejected map[string]string, now string) error {
	args := make([]any, 0, min(len(rejected), deliveryEventBatchSize)*deliveryEventColumns)
	var firstErr error
	flush := func() {
		if err := a.recordSMTPRejectionBatch(ctx, db, item.ID, args); err != nil && firstErr == nil {
			firstErr = err
		}
		args = args[:0]
	}
	for recipient, reason := range rejected {
		recipient = normalizeRecipientAddress(recipient)
		externalID := "smtp-reject:" + item.ID + ":" + strings.ToLower(recipient)
		args = append(args, newID("dev"), externalID, "smtp", item.ID, item.SentMessageID, item.MessageID, recipient, "rejected", reason, now, now)
		if len(args) == cap(args) {
			flush()
		}
	}
	if len(args) > 0 {
		flush()
	}
	return firstErr
}

func (a *App) recordSMTPRejectionBatch(ctx context.Context, db deliveryEventDB, queueID string, args []any) error {
	err := a.insertDeliveryEventBatch(ctx, db, args)
	if err == nil {
		return nil
	}
	if len(args) == deliveryEventColumns || ctx.Err() != nil {
		a.log.Warn("failed to record rejected recipient", "queue", queueID, "error", err)
		return err
	}
	// 单条拒收回执出错仍应保留其余地址。重放由 provider + external_id 去重。
	var firstErr error
	for row := range slices.Chunk(args, deliveryEventColumns) {
		if err := a.insertDeliveryEventBatch(ctx, db, row); err != nil {
			a.log.Warn("failed to record rejected recipient", "queue", queueID, "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// 与租约校验和队列状态一起写入。审计可能写入失败，取消和后续 451 也会覆盖
// last_error。标记只禁止客户端重投完整信封，worker 仍可重试剩余收件人。
func (a *App) blockSubmissionReplaySQL(item sendQueueItem, block bool) string {
	if block && item.Source == sendSourceSubmission && a.config().DBDriver == databaseDriverSQLite {
		return `,submission_replay_blocked=1`
	}
	return ""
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
	if len(remaining) == 0 || len(remaining) != len(deferred) {
		return errors.New("deferred recipients do not match send queue envelope")
	}
	now := a.now().UTC()
	nextAttempt := queueTimestamp(now.Add(sendRetryDelay(item.AttemptCount)))
	terminal := item.AttemptCount >= item.MaxAttempts
	if terminal {
		nextAttempt = sendQueueNoAutoRetryAt
	}
	lastError := "recipients deferred: " + strings.Join(reasons, "; ")
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,recipients_json=?,next_attempt_at=?,last_error=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL`+a.blockSubmissionReplaySQL(item, true)+` WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=? AND lease_until>?`,
		sendQueueStatusFailed, jsonEncode(remaining), nextAttempt, lastError, queueTimestamp(now), item.ID, sendQueueStatusSending, item.LeaseToken, queueTimestamp(now))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		a.discardSupersededMarker(ctx, item)
		return sql.ErrNoRows
	}
	_ = a.deleteSendQueueResultMarker(item)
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
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,delivered_at=?,updated_at=?,last_error='',mime_base64='',lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=? AND lease_until>?`, sendQueueStatusDelivered, now, now, item.ID, sendQueueStatusSending, item.LeaseToken, now)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		a.discardSupersededMarker(ctx, item)
		return sql.ErrNoRows
	}
	_ = a.deleteSendQueueResultMarker(item)
	a.recordSendAudit(ctx, sendAuditDelivered, sendQueueStatusDelivered, sendAuditInputFromQueue(item, ""))
	return nil
}

// 发送前按入队时的归属复核授权。自动转发保留原信 From，只校验信封发件人。
func (a *App) sendQueueSenderActive(ctx context.Context, item sendQueueItem) (bool, error) {
	mb := Mailbox{ID: item.MailboxID, UserID: item.UserID}
	user := User{ID: item.UserID}
	err := a.db.QueryRowContext(ctx, `SELECT mb.address,u.role FROM mailboxes mb JOIN users u ON u.id=mb.user_id
 JOIN domains d ON d.id=mb.domain_id WHERE mb.id=? AND mb.user_id=? AND mb.status='active' AND d.status='active' AND u.disabled=0`, mb.ID, mb.UserID).Scan(&mb.Address, &user.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if user.Role != "admin" {
		auth, err := a.authorizationForUser(ctx, user.ID, user.Role)
		if err != nil {
			return false, err
		}
		user.Permissions = auth.Permissions
	}
	if !userHasPermission(&user, PermissionMailSend) || item.MailFrom == "" {
		return false, nil
	}
	from, _, err := a.authorizedSender(ctx, &mb, item.MailFrom)
	if errors.Is(err, errSenderNotAuthorized) {
		return false, nil
	}
	if err != nil || from != item.MailFrom {
		return false, err
	}
	if item.Source == sendSourceForwardVerification {
		if !userHasPermission(&user, PermissionMailRules) || !userHasPermission(&user, PermissionMailAccess) {
			return false, nil
		}
		return a.forwardVerificationActive(ctx, item)
	}
	if item.Source == sendSourceVacation {
		return a.vacationRelayActive(ctx, &user, mb, item)
	}
	if isRuleForwardSource(item.Source) {
		if !userHasPermission(&user, PermissionMailRules) || !userHasPermission(&user, PermissionMailAccess) || !userHasPermission(&user, PermissionMailRead) {
			return false, nil
		}
		return a.ruleForwardAddressesVerified(ctx, user.ID, item.Recipients)
	}
	return true, nil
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
	leaseToken := newID("claim")
	leaseUntil := queueTimestamp(nowTime.Add(sendQueueLeaseDuration))
	// 读取完整信封和载荷后才提交领取。读取失败或被取消时，回滚到
	// 原有的排队或失败状态，避免耗尽最后一次尚未开始的 SMTP 尝试。
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return sendQueueItem{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE send_queue SET status=?,attempt_count=attempt_count+1,updated_at=?,lease_owner=?,lease_token=?,lease_until=? WHERE id=? AND (status=? OR (status=? AND `+a.sendQueueOutcomeSQL(sendQueueAutoRetrySQL)+`)) AND delivered_at IS NULL AND next_attempt_at<=? AND (lease_until IS NULL OR lease_until<=?)`, sendQueueStatusSending, now, a.workerID, leaseToken, leaseUntil, id, sendQueueStatusQueued, sendQueueStatusFailed, now, now)
	if err != nil {
		return sendQueueItem{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return sendQueueItem{}, err
	} else if n == 0 {
		return sendQueueItem{}, sql.ErrNoRows
	}
	var item sendQueueItem
	var recipientsJSON, mimeBase64 string
	var priorRejections int
	row := tx.QueryRowContext(ctx, `SELECT id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,attempt_count,max_attempts,lease_token,marker_valid_after,
 CASE WHEN attempt_count=1 AND EXISTS (SELECT 1 FROM delivery_events e WHERE e.queue_id=send_queue.id AND e.provider='smtp' AND e.status='rejected') THEN 1 ELSE 0 END
 FROM send_queue WHERE id=? AND lease_token=?`, id, leaseToken)
	if err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.SentMessageID, &item.MessageID, &item.Source, &item.MailFrom, &item.HeaderFrom, &recipientsJSON, &mimeBase64, &item.AttemptCount, &item.MaxAttempts, &item.LeaseToken, &item.markerValidAfter, &priorRejections); err != nil {
		return sendQueueItem{}, err
	}
	item.Recipients = jsonDecodeSlice(recipientsJSON)
	// 管理端和用户端手工重试都会重置次数。只撤掉本轮信封内地址的旧拒收，
	// 之前已从信封移除的永久失败地址仍需保留回执。清理失败则回滚领取。
	if priorRejections != 0 {
		for batch := range slices.Chunk(item.Recipients, 400) {
			args := make([]any, 1, len(batch)+1)
			args[0] = item.ID
			for _, rcpt := range batch {
				args = append(args, rcpt)
			}
			marks := strings.Repeat("?,", len(batch)-1) + "?"
			if _, err := tx.ExecContext(ctx, `DELETE FROM delivery_events WHERE queue_id=? AND provider='smtp' AND status='rejected' AND recipient IN (`+marks+`)`, args...); err != nil {
				return sendQueueItem{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return sendQueueItem{}, err
	}
	// 兼容按队列 ID 保存的历史标记。新标记由保留原尝试 token 的恢复租约处理。
	if handled, err := a.recoverSendQueueMarker(ctx, item); err != nil {
		return sendQueueItem{}, err
	} else if handled {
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
	return strings.Contains(lastError, unknownDeliveryReason) ||
		strings.Contains(lastError, interruptedFinalReason)
}

func (a *App) markSendQueueFailed(ctx context.Context, item sendQueueItem, sendErr error) {
	a.persistSendQueueFailure(ctx, item, sendQueueFailure{Reason: sendErr.Error(), Permanent: permanentSMTPFailure(sendErr), unknown: errors.Is(sendErr, errDeliveryUnknown)}, nil)
}

// 现场处理和租约恢复使用相同的失败分类。结果未知单独使用旧版 Unknown
// 标记，避免将传输错误详情写入该标记。
type sendQueueFailure struct {
	Reason    string `json:"reason"`
	Permanent bool   `json:"permanent"`
	unknown   bool
}

func (a *App) persistSendQueueFailure(ctx context.Context, item sendQueueItem, failure sendQueueFailure, rejected map[string]string) {
	if len(rejected) > 0 && !failure.Permanent {
		item.Recipients = slices.DeleteFunc(item.Recipients, func(rcpt string) bool { _, bad := rejected[rcpt]; return bad })
	}
	now := a.now().UTC()
	status := sendQueueStatusFailed
	nextAttempt := queueTimestamp(now.Add(sendRetryDelay(item.AttemptCount)))
	terminal := item.AttemptCount >= item.MaxAttempts || failure.Permanent
	if terminal {
		nextAttempt = sendQueueNoAutoRetryAt
	}
	// 只有「正文已写完但没读到 250」这类结果未知的行才清掉报文：重发等于
	// 重复投递，报文再留着也没人会发。普通 5xx 终态保留报文——列表页的
	// 手工「重试」要靠它，7 天后由清理任务统一清空（清空后接口标不可重试）。
	clearMIME := 0
	if failure.unknown {
		clearMIME = 1
	}
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,recipients_json=?,next_attempt_at=?,last_error=?,updated_at=?,mime_base64=CASE WHEN ?=1 THEN '' ELSE mime_base64 END,lease_owner='',lease_token='',lease_until=NULL`+a.blockSubmissionReplaySQL(item, clearMIME == 1)+` WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=? AND lease_until>?`, status, jsonEncode(item.Recipients), nextAttempt, failure.Reason, queueTimestamp(now), clearMIME, item.ID, sendQueueStatusSending, item.LeaseToken, queueTimestamp(now))
	if err != nil {
		a.log.Warn("failed to mark send queue failed", "id", item.ID, "error", err)
		return
	}
	hasResult := strings.HasPrefix(sendQueueAttemptToken(item.LeaseToken), sendQueueDataPrefix) || failure.Permanent || len(rejected) > 0
	if n, _ := res.RowsAffected(); n == 0 {
		if hasResult {
			a.discardSupersededMarker(ctx, item)
		}
		return
	}
	if hasResult {
		_ = a.deleteSendQueueResultMarker(item)
	}
	event := sendAuditRetry
	if terminal {
		event = sendAuditFailed
	}
	a.recordSendAudit(ctx, event, status, sendAuditInputFromQueue(item, failure.Reason))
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
	res, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status=?,next_attempt_at=?,last_error=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL`+a.blockSubmissionReplaySQL(item, sendQueueFailureOutcomeUnknown(reason))+` WHERE id=? AND status=? AND delivered_at IS NULL AND lease_token=? AND lease_until>?`,
		sendQueueStatusFailed, sendQueueNoAutoRetryAt, reason, queueTimestamp(now), item.ID, sendQueueStatusSending, item.LeaseToken, queueTimestamp(now))
	if err != nil {
		a.log.Warn("failed to mark send queue row failed", "id", item.ID, "error", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	a.recordSendAudit(ctx, sendAuditFailed, sendQueueStatusFailed, sendAuditInputFromQueue(item, reason))
}

// 旧版用远期排期表示终态。保留 48 小时的判断以兼容历史数据。
const sendQueueTerminalAttemptHorizon = 48 * time.Hour

// sendQueueRetryState 是前端文案、重试按钮与服务端调度共用的唯一判断：
// 不要在前端再各自猜 next_attempt_at 的哨兵值。
func sendQueueRetryState(status string, attemptCount, maxAttempts int, nextAttemptAt, now time.Time) string {
	if status != sendQueueStatusFailed {
		return ""
	}
	if attemptCount >= maxAttempts || nextAttemptAt.Equal(parseTime(sendQueueNoAutoRetryAt)) {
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
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		a.log.Warn("failed to start send audit transaction", "event", event, "error", err)
		return
	}
	defer tx.Rollback()
	if err := a.insertSendAuditTx(ctx, tx, event, status, in); err != nil {
		a.log.Warn("failed to record send audit", "event", event, "error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.log.Warn("failed to commit send audit", "event", event, "error", err)
	}
}

const sendAuditRow = "(?,?,?,?,?,?,?,?,?,?,?,?,?)"
const insertSendAuditSQL = `INSERT INTO send_audit_events(id,queue_id,user_id,mailbox_id,sent_message_id,source,event,status,mail_from,header_from,recipients_json,error,created_at)
		VALUES ` + sendAuditRow

func (a *App) newSendAuditEvent(event, status string, in sendAuditInput) SendAuditEvent {
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "unknown"
	}
	return SendAuditEvent{ID: newID("audit"), QueueID: in.QueueID, MailboxID: in.MailboxID, SentMessageID: in.SentMessageID, Source: source, Event: event, Status: status, MailFrom: normalizeEmail(in.MailFrom), HeaderFrom: normalizeEmail(in.HeaderFrom), Recipients: dedupeRecipientAddresses(in.Recipients), Error: in.Error, CreatedAt: a.now().UTC()}
}

func appendSendAuditArgs(args []any, userID string, item SendAuditEvent) []any {
	return append(args, item.ID, item.QueueID, userID, item.MailboxID, item.SentMessageID, item.Source, item.Event, item.Status, item.MailFrom, item.HeaderFrom, jsonEncode(item.Recipients), item.Error, queueTimestamp(item.CreatedAt))
}

func (a *App) insertSendAuditTx(ctx context.Context, tx *sql.Tx, event, status string, in sendAuditInput) error {
	item := a.newSendAuditEvent(event, status, in)
	if _, err := tx.ExecContext(ctx, insertSendAuditSQL, appendSendAuditArgs(nil, in.UserID, item)...); err != nil {
		return err
	}
	if err := a.enqueueStatusWebhook(ctx, tx, "audit:"+item.ID, "send."+event, in.MailboxID, item); err != nil {
		// webhook 只是外发通知，入队失败不能把审计行一起回滚：
		// 审计是本地唯一可信记录，丢了就查不到这封信发生过什么。
		a.log.Warn("failed to enqueue send status webhook", "event", event, "error", err)
	}
	return nil
}

// The queue handoff has already committed. Keep these records best effort and
// fall back to separate transactions on write errors to isolate each event.
func (a *App) recordNewSubmissionAudits(ctx context.Context, queued sendAuditInput, originalRecipients []string) {
	accepted := queued
	accepted.Recipients = originalRecipients
	tx, err := a.db.BeginTx(ctx, nil)
	if err == nil {
		defer tx.Rollback()
		queueEvent := a.newSendAuditEvent(sendAuditQueued, sendQueueStatusQueued, queued)
		acceptedEvent := a.newSendAuditEvent(sendAuditAccepted, sendQueueStatusQueued, accepted)
		args := appendSendAuditArgs(make([]any, 0, 26), queued.UserID, queueEvent)
		args = appendSendAuditArgs(args, accepted.UserID, acceptedEvent)
		_, err = tx.ExecContext(ctx, insertSendAuditSQL+","+sendAuditRow, args...)
		if err == nil && strings.TrimSpace(a.config().StatusWebhookURL) != "" {
			hooks := a.appendStatusWebhook(make([]any, 0, 2*statusWebhookColumns), "audit:"+queueEvent.ID, "send."+queueEvent.Event, queueEvent.MailboxID, queueEvent)
			hooks = a.appendStatusWebhook(hooks, "audit:"+acceptedEvent.ID, "send."+acceptedEvent.Event, acceptedEvent.MailboxID, acceptedEvent)
			err = a.insertStatusWebhookBatch(ctx, tx, hooks)
		}
		if err == nil {
			// A failed commit can have an ambiguous outcome. Never replay it here.
			if err := tx.Commit(); err != nil {
				a.log.Warn("failed to commit SMTP submission audit", "error", err)
			}
			return
		}
		_ = tx.Rollback()
	}
	a.recordSendAudit(ctx, sendAuditQueued, sendQueueStatusQueued, queued)
	a.recordSendAudit(ctx, sendAuditAccepted, sendQueueStatusQueued, accepted)
}

func (a *App) sendQueueDeliveredMarkerPath(id string) string {
	safeID := filepath.Base(strings.TrimSpace(id))
	if safeID == "" || safeID == "." {
		safeID = "unknown"
	}
	return filepath.Join(a.config().DataDir, sendQueueDeliveredMarkerDir, safeID+".marker")
}

// 不同 SMTP 尝试不能共享一个可覆盖的文件。旧连接的 DATA 应答可能比
// 新连接更晚，校验文件内容中的 token 时新结果已被覆盖。恢复租约沿用原尝试的路径。
func (a *App) sendQueueAttemptMarkerPath(id, token string) string {
	path := a.sendQueueDeliveredMarkerPath(id)
	attempt := sendQueueAttemptToken(token)
	if attempt == "" {
		return path
	}
	digest := sha256.Sum256([]byte(attempt))
	return path + "." + base64.RawURLEncoding.EncodeToString(digest[:])
}

// 只有写回失去资格才查询。仅租约过期或正在恢复同一次投递时仍需要标记，
// 数据库不可用也必须保留它。已换代的迟到结果只能清理自己的文件。
func (a *App) discardSupersededMarker(ctx context.Context, item sendQueueItem) {
	if item.legacyMarker || sendQueueAttemptToken(item.LeaseToken) == "" {
		return
	}
	var status, token string
	err := a.db.QueryRowContext(ctx, `SELECT status,lease_token FROM send_queue WHERE id=?`, item.ID).Scan(&status, &token)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (status != sendQueueStatusSending || sendQueueAttemptToken(token) != sendQueueAttemptToken(item.LeaseToken)) {
		_ = a.deleteSendQueueResultMarker(item)
	}
}

// 历史标记仅有时间戳，按整封投递成功处理。新标记还绑定本次租约，避免
// 已丢租约的 worker 把结果写给接管后的另一个投递尝试。Unknown 不记录传输错误详情。
type sendQueueMarkerPayload struct {
	Failure    *sendQueueFailure `json:"failure,omitempty"`
	WrittenAt  string            `json:"writtenAt"`
	LeaseToken string            `json:"leaseToken,omitempty"`
	Rejected   map[string]string `json:"rejected,omitempty"`
	Deferred   map[string]string `json:"deferred,omitempty"`
	Unknown    bool              `json:"unknown,omitempty"`
}

// 恢复标记只描述本次尝试，不能扩展收件人或同时宣称同一地址临时和永久失败。
// 任何冲突都跟损坏的 JSON 一样留待核对，不能先写部分回执或清空 MIME。
func (m sendQueueMarkerPayload) consistentWith(recipients []string) bool {
	if (m.Unknown && m.Failure != nil) || (len(m.Deferred) > 0 && (m.Unknown || m.Failure != nil)) {
		return false
	}
	if len(m.Deferred) == 0 && len(m.Rejected) == 0 {
		return true
	}
	envelope := make(map[string]bool, len(recipients))
	for _, addr := range recipients {
		envelope[addr] = true
	}
	for addr := range m.Rejected {
		if !envelope[addr] {
			return false
		}
		delete(envelope, addr)
	}
	for addr := range m.Deferred {
		if !envelope[addr] {
			return false
		}
	}
	return true
}

func (a *App) writeSendQueueDeliveredMarker(id string) error {
	return a.writeSendQueueMarker(id, sendQueueMarkerPayload{})
}

func (a *App) writeSendQueueDeferredMarker(id string, deferred map[string]string) error {
	return a.writeSendQueueMarker(id, sendQueueMarkerPayload{Deferred: deferred})
}

func (a *App) writeSendQueueMarker(id string, marker sendQueueMarkerPayload) error {
	path := a.sendQueueAttemptMarkerPath(id, marker.LeaseToken)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	marker.WrittenAt = a.now().UTC().Format(time.RFC3339Nano)
	body, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, filepath.Base(path)+"."+newID("tmp"))
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// 只有确实没有标记时才允许继续投递。写回失败时保留原标记等下次恢复。
func (a *App) recoverSendQueueMarker(ctx context.Context, item sendQueueItem) (bool, error) {
	body, err := os.ReadFile(a.sendQueueAttemptMarkerPath(item.ID, item.LeaseToken))
	if errors.Is(err, os.ErrNotExist) && sendQueueAttemptToken(item.LeaseToken) != "" {
		item.legacyMarker = true
		body, err = os.ReadFile(a.sendQueueDeliveredMarkerPath(item.ID))
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	payload := sendQueueMarkerPayload{WrittenAt: strings.TrimSpace(string(body))}
	if strings.HasPrefix(payload.WrittenAt, "{") {
		if err := json.Unmarshal(body, &payload); err != nil {
			return false, err
		}
	}
	if _, err := time.Parse(time.RFC3339Nano, payload.WrittenAt); err != nil {
		return false, errors.New("invalid send queue marker timestamp")
	}
	// A legacy marker may survive a resubmission when its file cannot be removed.
	// The resubmission records a durable cutoff, so stale evidence cannot complete
	// the new payload. Current attempts use token-specific marker files.
	if item.legacyMarker && payload.LeaseToken == "" && item.markerValidAfter != "" {
		writtenAt, _ := time.Parse(time.RFC3339Nano, payload.WrittenAt)
		validAfter, parseErr := time.Parse(time.RFC3339Nano, item.markerValidAfter)
		if parseErr == nil && !writtenAt.After(validAfter) {
			return false, nil
		}
	}
	if payload.LeaseToken != "" && payload.LeaseToken != sendQueueAttemptToken(item.LeaseToken) {
		if !item.legacyMarker {
			return false, errors.New("send queue marker attempt mismatch")
		}
		// Marker 可能来自已经丢失租约的 worker。它不能结束当前 attempt，
		// 也不能留到下一轮再次误判，删除失败则保守地阻止继续投递。
		if err := a.deleteSendQueueDeliveredMarker(item.ID); err != nil {
			return false, err
		}
		return false, nil
	}
	if !payload.consistentWith(item.Recipients) {
		return false, errors.New("inconsistent send queue marker results")
	}
	if len(payload.Rejected) > 0 {
		if err := a.recordRejectedSendRecipients(ctx, item, payload.Rejected); err != nil {
			return true, err
		}
	}
	if payload.Unknown {
		a.markSendQueueFailed(ctx, item, errDeliveryUnknown)
		return true, nil
	}
	if payload.Failure != nil {
		a.persistSendQueueFailure(ctx, item, *payload.Failure, payload.Rejected)
		return true, nil
	}
	if len(payload.Deferred) > 0 {
		return true, a.deferSendQueueRecipients(ctx, item, payload.Deferred)
	}
	return true, a.markSendQueueDelivered(ctx, item)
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
	return a.deleteSendQueueResultMarker(sendQueueItem{ID: id})
}

func (a *App) deleteSendQueueResultMarker(item sendQueueItem) error {
	id, token := item.ID, item.LeaseToken
	if item.legacyMarker {
		token = ""
	}
	err := os.Remove(a.sendQueueAttemptMarkerPath(id, token))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		a.log.Warn("failed to remove send queue delivered marker", "id", id, "error", err)
		return err
	}
	return nil
}

func (a *App) authorizedSender(ctx context.Context, mb *Mailbox, from string) (string, string, error) {
	// 发件身份只能做大小写和首尾空白归一化，不能删掉字符后匹配另一地址。
	if strings.ContainsAny(from, "\r\n") {
		return "", "", errSenderNotAuthorized
	}
	from, err := normalizeEmailStrict(from)
	if err != nil {
		return "", "", errSenderNotAuthorized
	}
	if from == "" {
		from = normalizeEmail(mb.Address)
	}
	if from == normalizeEmail(mb.Address) {
		return normalizeEmail(mb.Address), mb.DisplayName, nil
	}
	var displayName string
	var enabled int
	err = a.db.QueryRowContext(ctx, `SELECT display_name,enabled FROM send_as_grants WHERE mailbox_id=? AND address=?`, mb.ID, from).Scan(&displayName, &enabled)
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
	err = a.db.QueryRowContext(ctx, `SELECT al.destination FROM aliases al JOIN domains d ON d.id=al.domain_id
 WHERE al.source=? AND al.enabled=1 AND d.status='active' AND d.name=?`, from, deliveryDomainName(from)).Scan(&aliasDestination)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	if err == nil {
		for _, destination := range strings.Split(aliasDestination, ",") {
			if strings.EqualFold(strings.TrimSpace(destination), mb.Address) && !strings.ContainsAny(destination, "\r\n") {
				return from, mb.DisplayName, nil
			}
		}
	}
	return "", "", errSenderNotAuthorized
}
