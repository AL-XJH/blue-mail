package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The two tables form an optional extension of the native archive schema.
// Restore builds them only for archives that contain the extension.
const (
	outboundSettingsTable = "outbound_webhooks"
	outboundOutboxTable   = "outbound_webhook_outbox"
)

var outboundWebhookIndexes = []string{
	"idx_outbound_webhook_due ON outbound_webhook_outbox(state,next_attempt_at,created_at)",
	"idx_outbound_webhook_history ON outbound_webhook_outbox(webhook_id,updated_at)",
	"idx_outbound_webhook_cleanup ON outbound_webhook_outbox(state,updated_at)",
}

// MySQL lacks CREATE INDEX IF NOT EXISTS. On restart, avoid metadata
// locks and duplicate-index errors on an already complete extension.
func ensureMySQLWebhookSchema(ctx context.Context, conn *sql.Conn, tables []string) error {
	if slices.Contains(tables, outboundSettingsTable) && slices.Contains(tables, outboundOutboxTable) {
		rows, err := conn.QueryContext(ctx, `SELECT index_name FROM information_schema.statistics
 WHERE table_schema=DATABASE() AND table_name='outbound_webhook_outbox' AND seq_in_index=1`)
		if err != nil {
			return err
		}
		defer rows.Close()
		seen := map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			seen[name] = true
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, def := range outboundWebhookIndexes {
			name, _, _ := strings.Cut(def, " ")
			if !seen[name] {
				if _, err := conn.ExecContext(ctx, "CREATE INDEX "+def); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return ensureOutboundWebhookSchema(ctx, conn, databaseDriverMySQL)
}

func outboundWebhookSchemaStatements(driver string) []string {
	const settings = `CREATE TABLE IF NOT EXISTS outbound_webhooks (
   id VARCHAR(64) PRIMARY KEY,
   user_id VARCHAR(64) NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
   credentials TEXT NOT NULL,
   event_mask INTEGER NOT NULL,
   enabled INTEGER NOT NULL,
   restore_id VARCHAR(64) NOT NULL DEFAULT '',
   updated_at VARCHAR(35) NOT NULL,
   last_test_at VARCHAR(35)
  )`
	const outbox = `CREATE TABLE IF NOT EXISTS outbound_webhook_outbox (
   id VARCHAR(64) PRIMARY KEY,
   webhook_id VARCHAR(64) NOT NULL REFERENCES outbound_webhooks(id) ON DELETE CASCADE,
   mailbox_id VARCHAR(64) REFERENCES mailboxes(id) ON DELETE CASCADE,
   event_key VARCHAR(128) NOT NULL,
   event_type VARCHAR(32) NOT NULL,
   payload_json TEXT NOT NULL,
   state VARCHAR(16) NOT NULL DEFAULT 'pending',
   attempt_count INTEGER NOT NULL DEFAULT 0,
   next_attempt_at VARCHAR(35) NOT NULL,
   lease_token VARCHAR(64) NOT NULL DEFAULT '',
   lease_until VARCHAR(35),
   last_error VARCHAR(64) NOT NULL DEFAULT '',
   created_at VARCHAR(35) NOT NULL,
   updated_at VARCHAR(35) NOT NULL,
   UNIQUE(webhook_id,event_key)
  )`
	statements := []string{settings, outbox}
	if driver == databaseDriverMySQL {
		for i, stmt := range statements {
			statements[i] = postgresTableToMySQL(stmt)
		}
	}
	for _, def := range outboundWebhookIndexes {
		stmt := "CREATE INDEX IF NOT EXISTS " + def
		if driver == databaseDriverMySQL {
			stmt = strings.Replace(stmt, " IF NOT EXISTS", "", 1)
		}
		statements = append(statements, stmt)
	}
	return statements
}

func ensureOutboundWebhookSchema(ctx context.Context, db dbExecutor, driver string) error {
	for _, stmt := range outboundWebhookSchemaStatements(driver) {
		if _, err := db.ExecContext(ctx, stmt); err != nil && !(strings.HasPrefix(stmt, "CREATE INDEX ") && externalSchemaStatementAlreadyApplied(driver, err)) {
			return err
		}
	}
	return nil
}

// A restored snapshot must not resume a previous installation's subscriptions.
// Explicit reactivation creates a fresh subscription and drops its old queue.
func (a *App) pauseRestoredOutboundWebhooks(ctx context.Context) error {
	plan, err := nativeFileBytes(filepath.Join(a.config().DataDir, "restore-install-plan.json"), 32<<10)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	a.outboundWebhookRestoreID = hashToken(string(plan))
	_, err = a.db.ExecContext(ctx, `UPDATE outbound_webhooks SET enabled=0 WHERE enabled=1 AND restore_id<>?`, a.outboundWebhookRestoreID)
	return err
}
