package app

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// queueTimestampFixedWidthMarker 记录文本时间列已完成一次定宽归一化。
const queueTimestampFixedWidthMarker = "queueTimestampFixedWidth"

// queueTimestampMigrationVersion 在写入端修正后递增，让已经写过旧标记的库再跑
// 一次，清掉旧版本之后写入的变宽时间。不可解析的行会保留原值，不回退标记。
const queueTimestampMigrationVersion = "v5"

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
	{"local_delivery_jobs", "id", []string{"next_attempt_at", "created_at", "updated_at", "lease_until"}},
	{"send_audit_events", "id", []string{"created_at"}},
	{"status_webhook_outbox", "id", []string{"next_attempt_at", "created_at", "updated_at", "delivered_at", "lease_until"}},
	{"telegram_notification_outbox", "id", []string{"next_attempt_at", "created_at", "updated_at", "delivered_at", "lease_until"}},
	{"telegram_miniapp_replays", "token_hash", []string{"created_at"}},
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
		remaining, err := a.normalizeQueueTimestamps(ctx, spec.table, spec.keyColumn, spec.columns)
		if err != nil {
			return err
		}
		failed += remaining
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

// 同一行只更新一次，避免反复重写大载荷和维护索引。表名、列名只来自 queueTimestampColumns。
func (a *App) normalizeQueueTimestamps(ctx context.Context, table, keyColumn string, columns []string) (int, error) {
	// 带时区偏移的 RFC3339 时间也可能恰好为 30 字节，不能只按长度跳过。
	const fixedUTC = "'????-??-??T??:??:??.?????????Z'"
	fields := []string{keyColumn}
	var filters []string
	for _, column := range columns {
		filter := column + "<>'' AND " + column + " NOT GLOB " + fixedUTC
		filters = append(filters, filter)
		fields = append(fields, "CASE WHEN "+filter+" THEN "+column+" END")
	}
	selectSQL := "SELECT " + strings.Join(fields, ",") + " FROM " + table + " WHERE (" + strings.Join(filters, " OR ") + ")"
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// 仅 SET 本行实际需要归一化的列，保留 NULL、空值、定宽和不可解析的字段。
	// 同一组列复用语句，事务结束时 database/sql 会统一关闭。
	updates := make(map[string]*sql.Stmt)
	type change struct {
		set  string
		args []any
	}
	var lastKey string
	values := make([]sql.NullString, len(columns))
	dest := []any{&lastKey}
	for i := range values {
		dest = append(dest, &values[i])
	}
	failed := 0
	for page := 0; ; page++ {
		query := selectSQL
		var args []any
		if page > 0 {
			query += " AND " + keyColumn + ">?"
			args = append(args, lastKey)
		}
		query += " ORDER BY " + keyColumn + " LIMIT ?"
		rows, err := tx.QueryContext(ctx, query, append(args, queueTimestampMigrationBatchSize)...)
		if err != nil {
			return failed, err
		}
		var pending []change
		count := 0
		for rows.Next() {
			if err := rows.Scan(dest...); err != nil {
				rows.Close()
				return failed, err
			}
			count++
			var set []string
			var params []any
			for i, v := range values {
				if !v.Valid {
					continue
				}
				parsed, err := time.Parse(time.RFC3339Nano, v.String)
				if err != nil {
					if a.log != nil {
						a.log.Warn("skipping unparseable queue timestamp", "table", table, "column", columns[i], "key", lastKey, "value", v.String)
					}
					failed++
					continue
				}
				set = append(set, columns[i]+"=?")
				// messageTimestamp 会把合法的零值写成空字符串。
				params = append(params, parsed.UTC().Format(messageTimestampLayout))
			}
			if len(set) > 0 {
				pending = append(pending, change{strings.Join(set, ","), append(params, lastKey)})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return failed, err
		}
		for _, item := range pending {
			stmt := updates[item.set]
			if stmt == nil {
				stmt, err = tx.PrepareContext(ctx, "UPDATE "+table+" SET "+item.set+" WHERE "+keyColumn+"=?")
				if err != nil {
					return failed, err
				}
				updates[item.set] = stmt
			}
			if _, err := stmt.ExecContext(ctx, item.args...); err != nil {
				return failed, err
			}
		}
		// 整页不可解析时也必须继续翻页。
		if count < queueTimestampMigrationBatchSize {
			break
		}
	}
	return failed, tx.Commit()
}
