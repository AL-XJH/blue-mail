package app

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// queueTimestampFixedWidthMarker 记录文本时间列已完成一次定宽归一化。
const queueTimestampFixedWidthMarker = "queueTimestampFixedWidth"

// queueTimestampMigrationVersion 在写入端修正后递增，让已经写过旧标记的库再跑
// 一次，清掉旧版本之后写入的变宽时间。不可解析的行会保留原值，不回退标记。
const queueTimestampMigrationVersion = "v3"

// queueTimestampMigrationBatchSize 限制单次读取和内存占用，避免大表启动迁移
// 一次把所有待改行装进内存。
const queueTimestampMigrationBatchSize = 500

// queueTimestampColumns 列出需要归一到 messageTimestamp 定宽格式的文本时间列
// （SQLite 是 TEXT，Postgres 是 VARCHAR，排序和范围比较都按字符串字典序）。
// 列表是手工维护的；新增或修改写入点时必须使用定宽格式，其中 delivery_events
// 等列存在多个直接写入点，不能依赖单一辅助函数。
//
// 定宽改造前写下的行是变宽 RFC3339Nano（"…:45Z" / "…:45.5Z"），同一秒内字典序
// 与时间顺序相反：send_queue 的 next_attempt_at<=now 会让老行晚一拍才被取到，
// delivery_events 列表在同秒内也会反序。这里在启动时分页统一。
var queueTimestampColumns = []struct {
	table     string
	keyColumn string
	columns   []string
}{
	{"send_queue", "id", []string{"next_attempt_at", "created_at", "updated_at", "delivered_at", "lease_until"}},
	{"status_webhook_outbox", "id", []string{"next_attempt_at", "created_at", "updated_at", "delivered_at", "lease_until"}},
	{"telegram_notification_outbox", "id", []string{"next_attempt_at", "created_at", "updated_at", "delivered_at", "lease_until"}},
	{"delivery_events", "id", []string{"occurred_at", "created_at"}},
	{"mailbox_shares", "id", []string{"expires_at", "last_accessed_at", "revoked_at", "left_at", "created_at", "updated_at"}},
	{"scheduled_sends", "id", []string{"send_at", "created_at", "updated_at", "sent_at"}},
	{"oauth_login_states", "token_hash", []string{"expires_at", "created_at"}},
	{"oauth_registration_challenges", "token_hash", []string{"expires_at", "created_at"}},
}

// migrateQueueTimestampFixedWidth 把历史行重写成 messageTimestamp 的定宽格式。
// 与 migrateMessageReceivedAtFixedWidth 一样只在 SQLite 路径（migrate）里调用。
func (a *App) migrateQueueTimestampFixedWidth(ctx context.Context) error {
	var marker string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, queueTimestampFixedWidthMarker).Scan(&marker)
	if err == nil && marker == queueTimestampMigrationVersion {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	failed := 0
	for _, spec := range queueTimestampColumns {
		for _, column := range spec.columns {
			remaining, err := a.normalizeQueueTimestampColumn(ctx, spec.table, spec.keyColumn, column)
			if err != nil {
				return err
			}
			failed += remaining
		}
	}
	if failed > 0 && a.log != nil {
		// 不可解析的值不会再因为下次启动而变得可解析；保留原值并结束本轮，
		// 避免每次启动都全表扫描并重复告警。
		a.log.Warn("queue timestamp fixed-width normalization left unparseable rows unchanged", "failed", failed)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err = a.db.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`,
		queueTimestampFixedWidthMarker, queueTimestampMigrationVersion, now)
	return err
}

// normalizeQueueTimestampColumn 分页重写单列，返回无法解析、保留原值的行数。
// 表名/列名全部来自 queueTimestampColumns 常量，不拼接外部输入。
func (a *App) normalizeQueueTimestampColumn(ctx context.Context, table, keyColumn, column string) (int, error) {
	wanted := strconv.Itoa(len(messageTimestampLayout))
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	update, err := tx.PrepareContext(ctx, `UPDATE `+table+` SET `+column+`=? WHERE `+keyColumn+`=?`)
	if err != nil {
		return 0, err
	}
	defer update.Close()

	type pendingTimestamp struct {
		key   string
		value string
	}
	failed := 0
	updated := 0
	lastKey := ""
	hasLastKey := false
	for {
		query := `SELECT ` + keyColumn + `,` + column + ` FROM ` + table + ` WHERE ` + column + ` IS NOT NULL AND ` + column + `<>'' AND length(` + column + `)<>` + wanted
		args := []any{}
		if hasLastKey {
			query += ` AND ` + keyColumn + `>?`
			args = append(args, lastKey)
		}
		query += ` ORDER BY ` + keyColumn + ` LIMIT ?`
		args = append(args, queueTimestampMigrationBatchSize)
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return failed, err
		}
		pending := make([]pendingTimestamp, 0, queueTimestampMigrationBatchSize)
		for rows.Next() {
			var item pendingTimestamp
			if err := rows.Scan(&item.key, &item.value); err != nil {
				rows.Close()
				return failed, err
			}
			pending = append(pending, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return failed, err
		}
		rows.Close()
		if len(pending) == 0 {
			break
		}
		lastKey = pending[len(pending)-1].key
		hasLastKey = true
		for _, item := range pending {
			parsed, parseErr := time.Parse(time.RFC3339Nano, item.value)
			if parseErr != nil {
				if a.log != nil {
					a.log.Warn("skipping unparseable queue timestamp", "table", table, "column", column, "key", item.key, "value", item.value)
				}
				failed++
				continue
			}
			// 直接按定宽布局格式化，不能复用 messageTimestamp：后者会把
			// 合法的零值（0001-01-01T00:00:00Z）写成空字符串，造成数据丢失。
			normalized := parsed.UTC().Format(messageTimestampLayout)
			if _, err := update.ExecContext(ctx, normalized, item.key); err != nil {
				return failed, err
			}
			updated++
		}
		if a.log != nil {
			a.log.Debug("normalized queue timestamp batch", "table", table, "column", column, "updated", updated, "failed", failed)
		}
		if len(pending) < queueTimestampMigrationBatchSize {
			break
		}
	}
	if err := tx.Commit(); err != nil {
		return failed, err
	}
	return failed, nil
}
