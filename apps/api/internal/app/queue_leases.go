package app

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const (
	outboxLeaseDuration    = time.Minute
	sendQueueLeaseDuration = 15 * time.Minute
	// 投递期间按这个间隔续租。租约 15 分钟短于大附件在慢链路上的实际投递时间，
	// 不续租时 recoverStaleSendQueueItems 会把仍在发信的行重置成 queued 并二次
	// 投递，收件人收到两封一模一样的邮件。
	sendQueueLeaseRenewalInterval = time.Minute
)

// SQLite 匹配部分索引时需要轮询条件中出现相同的常量。只拼接编译期的重试上限，
// 时间和租约仍用绑定参数，领取时再复核剩余次数。
var (
	webhookReadyWhere  = fmt.Sprintf("delivered_at IS NULL AND attempt_count<%d", statusWebhookMaxAttempts)
	telegramReadyWhere = fmt.Sprintf("delivered_at IS NULL AND attempt_count<%d", telegramNotificationMaxAttempts)
)

func (a *App) migrateQueueLeases(ctx context.Context) error {
	for _, table := range []string{"send_queue", "status_webhook_outbox", "telegram_notification_outbox"} {
		for _, column := range []struct{ name, definition string }{
			{"lease_owner", "TEXT NOT NULL DEFAULT ''"},
			{"lease_token", "TEXT NOT NULL DEFAULT ''"},
			{"lease_until", "TEXT"},
		} {
			alterSQL := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column.name, column.definition)
			if err := a.ensureTableColumn(ctx, table, column.name, alterSQL); err != nil {
				return fmt.Errorf("add %s.%s: %w", table, column.name, err)
			}
		}
		// 只索引尚未投递且有租约的任务。管理端查活动租约时直接跳过历史行。
		indexSQL := fmt.Sprintf("CREATE INDEX IF NOT EXISTS idx_%s_leased ON %s(delivered_at,lease_until) WHERE delivered_at IS NULL AND lease_until IS NOT NULL", table, table)
		if _, err := a.db.ExecContext(ctx, indexSQL); err != nil {
			return err
		}
	}
	if err := a.ensureTableColumn(ctx, "send_queue", "marker_valid_after", `ALTER TABLE send_queue ADD COLUMN marker_valid_after TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("add send_queue.marker_valid_after: %w", err)
	}
	if err := a.migrateSubmissionReplayGuard(ctx); err != nil {
		return fmt.Errorf("migrate submission replay state: %w", err)
	}
	// Stale recovery must check both expired leases and legacy rows without a lease.
	// Separate indexes let the UNION below seek each case instead of scanning every
	// sending row on every worker poll.
	for _, statement := range []string{
		`CREATE INDEX IF NOT EXISTS idx_send_queue_lease_expiry ON send_queue(status,lease_until)`,
		`CREATE INDEX IF NOT EXISTS idx_send_queue_lease_missing ON send_queue(status,updated_at)`,
		"CREATE INDEX IF NOT EXISTS idx_send_queue_source_updated ON send_queue(" + deliveryQueueSourceSQL + ",updated_at DESC,id DESC)",
		// 管理端待处理列表必须涵盖旧状态，使用与筛选相同的条件排除历史行。
		`CREATE INDEX IF NOT EXISTS idx_send_queue_pending_updated ON send_queue(updated_at DESC,id DESC) WHERE ` + sendQueueStatusWhere("pending"),
		`CREATE INDEX IF NOT EXISTS idx_send_queue_retry_due ON send_queue(status,next_attempt_at,created_at) WHERE ` + sendQueueRetryWhere,
		`CREATE INDEX IF NOT EXISTS idx_webhook_event_updated ON status_webhook_outbox(event_type,updated_at DESC,id DESC)`,
		// 耗尽重试的通知保留 30 天，不能让它们排在待投递记录之前反复被扫描。
		`CREATE INDEX IF NOT EXISTS idx_webhook_ready ON status_webhook_outbox(delivered_at,next_attempt_at,created_at) WHERE ` + webhookReadyWhere,
		`CREATE INDEX IF NOT EXISTS idx_telegram_ready ON telegram_notification_outbox(delivered_at,next_attempt_at,created_at) WHERE ` + telegramReadyWhere,
		`CREATE INDEX IF NOT EXISTS idx_webhook_pending ON status_webhook_outbox(delivered_at,updated_at DESC,id DESC,attempt_count,lease_until) WHERE ` + outboxPendingCandidates,
		`CREATE INDEX IF NOT EXISTS idx_telegram_pending ON telegram_notification_outbox(delivered_at,updated_at DESC,id DESC,attempt_count,lease_until) WHERE ` + outboxPendingCandidates,
		// 等待重试的列表跳过尚未尝试的积压通知，按更新顺序直接读租约。
		`CREATE INDEX IF NOT EXISTS idx_webhook_scheduled ON status_webhook_outbox(delivered_at,updated_at DESC,id DESC,attempt_count,lease_until) WHERE ` + outboxScheduledCandidates,
		`CREATE INDEX IF NOT EXISTS idx_telegram_scheduled ON telegram_notification_outbox(delivered_at,updated_at DESC,id DESC,attempt_count,lease_until) WHERE ` + outboxScheduledCandidates,
		// 管理端只需遍历已耗尽尝试的通知，并按当前租约过滤仍在投递的最后一次尝试。
		`CREATE INDEX IF NOT EXISTS idx_webhook_exhausted ON status_webhook_outbox(delivered_at,updated_at DESC,id DESC,lease_until) WHERE delivered_at IS NULL AND ` + outboxAttemptsExhaustedSQL,
		`CREATE INDEX IF NOT EXISTS idx_telegram_exhausted ON telegram_notification_outbox(delivered_at,updated_at DESC,id DESC,lease_until) WHERE delivered_at IS NULL AND ` + outboxAttemptsExhaustedSQL,
		`CREATE INDEX IF NOT EXISTS idx_send_audit_submission_copy ON send_audit_events(sent_message_id,mailbox_id,source,created_at DESC,id DESC)`,
		// 记录每个中继任务最后一次成功交接的原始 RCPT，随队列删除。
		`CREATE TABLE IF NOT EXISTS relay_submission_envelopes (
   queue_id TEXT PRIMARY KEY REFERENCES send_queue(id) ON DELETE CASCADE,
   recipients_json TEXT NOT NULL
  )`,
		// 纯本地 SMTP 没有外发队列和 accepted 审计。原始信封只存一份，
		// 最后一个任务清理后同步清除，避免长期保留密送地址。
		`CREATE TABLE IF NOT EXISTS local_submission_envelopes (
   mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
   message_id TEXT NOT NULL, source_id TEXT NOT NULL UNIQUE, recipients_json TEXT NOT NULL,
   PRIMARY KEY(mailbox_id,message_id)
  )`,
		`CREATE TRIGGER IF NOT EXISTS trg_local_submission_cleanup AFTER DELETE ON local_delivery_jobs
   WHEN NOT EXISTS (SELECT 1 FROM local_delivery_jobs WHERE source_id=OLD.source_id)
   BEGIN DELETE FROM local_submission_envelopes WHERE source_id=OLD.source_id; END`,
		// 本地 worker 每 5 秒轮询和清理一次。只为各自需要的状态维护范围索引。
		`CREATE INDEX IF NOT EXISTS idx_local_delivery_lease ON local_delivery_jobs(status,lease_until) WHERE status='sending'`,
		`CREATE INDEX IF NOT EXISTS idx_local_delivery_cleanup ON local_delivery_jobs(status,updated_at) WHERE status IN ('delivered','failed')`,
		// 诊断列表按创建时间和 ID 翻页，支持全局和指定目标两种查询。
		`CREATE INDEX IF NOT EXISTS idx_local_delivery_history ON local_delivery_jobs(created_at,id)`,
		`CREATE INDEX IF NOT EXISTS idx_local_delivery_target_history ON local_delivery_jobs(target_mailbox_id,created_at,id)`,
		`CREATE INDEX IF NOT EXISTS idx_local_delivery_error_history ON local_delivery_jobs(last_error,created_at,id) WHERE ` + localDeliveryHasError,
		// 兜底收件人没有邮箱，查重时无需扫描普通邮件或其他 Message-ID 的历史副本。
		`CREATE INDEX IF NOT EXISTS idx_local_delivery_catchall ON messages(message_id,recipient_addr) WHERE mailbox_id IS NULL`,
		// 重投和队列删除触发器都在写事务内按 queue_id 清理旧回执。
		`CREATE INDEX IF NOT EXISTS idx_delivery_events_queue ON delivery_events(queue_id)`,
		// 只维护 SMTP 永久拒收记录，管理端从索引统计，避免读取回执正文。
		`CREATE INDEX IF NOT EXISTS idx_delivery_events_smtp_rejected ON delivery_events(queue_id) WHERE ` + smtpRejectionWhere,
		`CREATE INDEX IF NOT EXISTS idx_telegram_miniapp_replays_created_at ON telegram_miniapp_replays(created_at)`,
	} {
		if _, err := a.db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func sqliteTableColumns(ctx context.Context, db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &defaultValue, &pk); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

// 一次性保存旧队列仍可辨认的投递结果。补列和回填必须一起提交，避免中途
// 退出后下一次启动误判为已完成迁移。
func (a *App) migrateSubmissionReplayGuard(ctx context.Context) error {
	columns, err := sqliteTableColumns(ctx, a.db, "send_queue")
	if err != nil || columns["submission_replay_blocked"] {
		return err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `ALTER TABLE send_queue ADD COLUMN submission_replay_blocked INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE send_queue SET submission_replay_blocked=1
        WHERE source=? AND delivered_at IS NULL AND (last_error LIKE 'recipients deferred: %'
        OR last_error LIKE '%delivery outcome unknown%'
        OR last_error LIKE '%send attempt interrupted after the last allowed attempt%'
        OR `+submissionUnsafeAuditSQL+`)`, sendSourceSubmission); err != nil {
		return err
	}
	return tx.Commit()
}
