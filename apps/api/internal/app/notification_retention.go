package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	notificationRetentionInterval  = time.Minute
	notificationRetentionBatchSize = 200
	notificationRetentionTimeout   = 10 * time.Second
)

type notificationRetentionTarget struct {
	table, index, filter string
	args                 []any
}

func notificationRetentionTargets(driver string, now time.Time) []notificationRetentionTarget {
	cutoff := now.UTC().Add(-30 * 24 * time.Hour)
	targets := []notificationRetentionTarget{
		{
			table:  "status_webhook_outbox",
			index:  "idx_webhook_retention",
			filter: "updated_at<? AND " + webhookRetentionWhere,
			args:   []any{queueTimestamp(cutoff)},
		},
		{
			table:  "telegram_notification_outbox",
			index:  "idx_telegram_retention",
			filter: "updated_at<? AND " + telegramRetentionWhere,
			args:   []any{queueTimestamp(cutoff)},
		},
	}
	if driver == databaseDriverSQLite {
		// Preserve the existing checks for legacy SQLite timestamps. Other
		// databases compare the fixed-width UTC timestamps written by the queue.
		targets[1].filter = "updated_at<? AND julianday(updated_at)<julianday(?) AND " + telegramRetentionWhere
		targets[1].args = []any{queueTimestamp(cutoff.Truncate(time.Second).Add(time.Second)), queueTimestamp(cutoff)}
	}
	return targets
}

func (target notificationRetentionTarget) selectSQL(driver string) string {
	table := target.table
	if driver == databaseDriverSQLite {
		// Keep old pending rows out of the scan even when another index also
		// satisfies the ordering of the candidate batch.
		table += " INDEXED BY " + target.index
	}
	return fmt.Sprintf("SELECT id FROM %s WHERE %s ORDER BY updated_at LIMIT %d",
		table, target.filter, notificationRetentionBatchSize)
}

func (a *App) notificationRetentionWorker(ctx context.Context) {
	ticker := time.NewTicker(notificationRetentionInterval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(ctx, notificationRetentionTimeout)
		err := a.cleanupNotificationOutboxes(cleanupCtx)
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			a.log.Warn("notification outbox cleanup failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) cleanupNotificationOutboxes(ctx context.Context) error {
	var cleanupErr error
	started := time.Now()
	targets := notificationRetentionTargets(a.config().DBDriver, a.now())
	for len(targets) > 0 {
		remaining := targets[:0]
		for _, target := range targets {
			if err := ctx.Err(); err != nil {
				return errors.Join(cleanupErr, err)
			}
			if time.Since(started) >= notificationRetentionTimeout {
				return cleanupErr
			}
			deleted, full, err := a.cleanupNotificationOutboxBatch(ctx, target)
			if err != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("%s: %w", target.table, err))
				continue
			}
			// Rotate between tables after releasing each batch's connection.
			// Changed candidates may reduce the delete count in a full batch.
			if full && deleted > 0 {
				remaining = append(remaining, target)
			}
		}
		targets = remaining
	}
	return cleanupErr
}

func (a *App) cleanupNotificationOutbox(ctx context.Context, target notificationRetentionTarget) (int64, error) {
	deleted, _, err := a.cleanupNotificationOutboxBatch(ctx, target)
	return deleted, err
}

func (a *App) cleanupNotificationOutboxBatch(ctx context.Context, target notificationRetentionTarget) (int64, bool, error) {
	rows, err := a.db.QueryContext(ctx, target.selectSQL(a.config().DBDriver), target.args...)
	if err != nil {
		return 0, false, err
	}
	ids := make([]any, 0, notificationRetentionBatchSize)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, false, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, false, err
	}
	if err := rows.Close(); err != nil {
		return 0, false, err
	}
	if len(ids) == 0 {
		return 0, false, nil
	}
	// Release the candidate rows before writing on SQLite's single connection.
	// Recheck the retention predicate in case a selected notification changed.
	params := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	query := "DELETE FROM " + target.table + " WHERE " + target.filter + " AND id IN (" + params + ")"
	args := append(append([]any(nil), target.args...), ids...)
	result, err := a.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, false, err
	}
	deleted, err := result.RowsAffected()
	return deleted, len(ids) == notificationRetentionBatchSize, err
}
