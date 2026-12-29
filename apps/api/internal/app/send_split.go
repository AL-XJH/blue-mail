package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

type deliveryDomain struct {
	active     bool
	collection string
}

func deliveryDomainName(address string) string {
	_, domain, ok := strings.Cut(address, "@")
	if !ok || strings.Contains(domain, "@") {
		return ""
	}
	return normalizeDomain(domain)
}

// s 是当前收件域。RCPT 单域查询和 DATA 批量查询共用目标有效性检查。
const deliveryCollectionSQL = `COALESCE((
			SELECT m.id FROM domain_collections c JOIN mailboxes m ON m.id=c.target_mailbox_id
			JOIN domains d ON d.id=m.domain_id JOIN users u ON u.id=m.user_id
			WHERE c.domain_id=s.id AND m.status='active' AND d.status='active' AND u.disabled=0
		),'')`

// 同批收件人和别名分支按域查一次，未命中的外域也缓存。子查询仅在本地域
// 命中时执行，统一收件目标仍需同时满足邮箱、域名和用户的启用条件。
func (a *App) loadDeliveryDomains(ctx context.Context, domains map[string]deliveryDomain, recipients []string) error {
	var names []any
	for _, addr := range recipients {
		name := deliveryDomainName(addr)
		if _, known := domains[name]; known || name == "" {
			continue
		}
		domains[name] = deliveryDomain{}
		names = append(names, name)
	}
	for batch := range slices.Chunk(names, 400) {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := a.db.QueryContext(ctx, `SELECT s.name,`+deliveryCollectionSQL+` FROM domains s WHERE s.status='active' AND s.name IN (`+marks+`)`, batch...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var name, target string
			if err := rows.Scan(&name, &target); err != nil {
				rows.Close()
				return err
			}
			domains[name] = deliveryDomain{active: true, collection: target}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

// splitRecipientsByLocalDomain 按域拆分收件人（决策5）：属于 active 本地域的地址
// （含 catch-all）走本地投递，其余地址进 send_queue 走 SMTP 外发。
// 未配置中继时全部视为本地（外部地址已在调用方提前拒绝）。
func (a *App) splitRecipientsByLocalDomain(ctx context.Context, recipients []string) (local, external []string, err error) {
	if strings.TrimSpace(a.config().SMTPHost) == "" {
		return append([]string(nil), recipients...), nil, nil
	}
	domains := make(map[string]deliveryDomain)
	if err := a.loadDeliveryDomains(ctx, domains, recipients); err != nil {
		return nil, nil, err
	}
	for _, addr := range recipients {
		if domains[deliveryDomainName(addr)].active {
			local = append(local, addr)
		} else {
			external = append(external, addr)
		}
	}
	return local, external, nil
}

// 附件解码可能在 CatchAll 字段前中断。失败回执只读信封，不再分配附件或正文。
func (attempt *localDeliveryAttempt) readReceiptFields(raw []byte) {
	var envelope struct {
		Message  struct{ MessageID string }
		CatchAll []string
	}
	_ = json.Unmarshal(raw, &envelope)
	attempt.rfcMessageID, attempt.catchAll = envelope.Message.MessageID, envelope.CatchAll
}

func (a *App) insertFailedLocalDeliveryEvents(ctx context.Context, db deliveryEventDB, jobID, reason string, attempt localDeliveryAttempt) error {
	if !attempt.loaded {
		// 仅当首次加载失败时，尝试从仍处于失败状态的行恢复回执。
		var raw []byte
		if err := db.QueryRowContext(ctx, `SELECT source_id,target_mailbox_id,payload FROM local_delivery_jobs WHERE id=? AND status='failed'`, jobID).Scan(&attempt.sourceID, &attempt.target, &raw); err != nil {
			return err
		}
		attempt.readReceiptFields(raw)
	}
	recipients := attempt.catchAll
	if attempt.target == localCatchAllJobTarget {
		if !validLocalCatchAll(recipients) {
			// 缺少可信的收件地址时保留失败任务，不写错误的回执。
			return nil
		}
	} else {
		var address string
		if err := db.QueryRowContext(ctx, `SELECT address FROM mailboxes WHERE id=?`, attempt.target).Scan(&address); errors.Is(err, sql.ErrNoRows) {
			// 目标邮箱已删除，无法恢复原地址；不能为此永久阻止任务收尾。
			return nil
		} else if err != nil {
			return err
		}
		recipients = []string{address}
	}
	return a.insertLocalDeliveryEvents(ctx, db, jobID, attempt.sourceID, attempt.rfcMessageID, recipients, "failed", reason)
}

// 成功时任务已清空 payload，使用本次持有租约时读取的信封和 Message-ID。
func (a *App) recordLocalDeliveryEvent(ctx context.Context, jobID, sourceID, messageID string, recipients []string, status, reason string) {
	if err := a.insertLocalDeliveryEvents(ctx, a.db, jobID, sourceID, messageID, recipients, status, reason); err != nil {
		a.log.Warn("failed to record local delivery events", "job_id", jobID, "error", err)
	}
}

func (a *App) insertLocalDeliveryEvents(ctx context.Context, db deliveryEventDB, jobID, sourceID, messageID string, recipients []string, status, reason string) error {
	now := queueTimestamp(a.now().UTC())
	for batch := range slices.Chunk(recipients, deliveryEventBatchSize) {
		args := make([]any, 0, len(batch)*deliveryEventColumns)
		for _, address := range batch {
			rcpt := normalizeEmail(address)
			args = append(args, newID("dev"), "local:"+jobID+":"+status+":"+rcpt, "local", "", sourceID, messageID, rcpt, status, reason, now, now)
		}
		if err := a.insertDeliveryEventBatch(ctx, db, args); err != nil {
			return err
		}
	}
	return nil
}

// 80 rows keep the statement below SQLite's legacy limit of 999 parameters.
const deliveryEventBatchSize = 80
const deliveryEventColumns = 11

type deliveryEventDB interface {
	dbExecutor
	dbQueryer
	dbRowsQueryer
}

func (a *App) insertDeliveryEventBatch(ctx context.Context, db deliveryEventDB, args []any) error {
	values := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?,?,?,?),", len(args)/deliveryEventColumns), ",")
	query := `INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at) VALUES ` + values
	query = insertIgnoreSQL(a.config().DBDriver, query, `(provider,external_id)`)
	res, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(a.config().StatusWebhookURL) == "" {
		return nil
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return nil
	}
	// 每次插入都生成新主键，只通知本批实际写入的回执。按外部键查会把重放
	// 时被去重的回执也取出来，并可能在原通知清理后再次发送。
	ids := make([]any, 0, len(args)/deliveryEventColumns)
	for row := range slices.Chunk(args, deliveryEventColumns) {
		ids = append(ids, row[0])
	}
	if err := a.enqueueReceiptWebhooks(ctx, db, ids); err != nil {
		a.log.Warn("failed to enqueue delivery status webhooks", "error", err)
	}
	return nil
}
