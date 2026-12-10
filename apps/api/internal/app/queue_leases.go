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
