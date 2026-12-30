package app

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

const externalMessageColumnDefinitions = `reply_to TEXT NOT NULL DEFAULT '',
			in_reply_to TEXT NOT NULL DEFAULT '',
			msg_references TEXT NOT NULL DEFAULT '',
			draft_token TEXT NOT NULL DEFAULT ''`

const draftTokenIndexName = "idx_messages_draft_token"
const mysqlDraftTokenKeyColumn = `draft_token_key BINARY(32) GENERATED ALWAYS AS (
				CASE WHEN OCTET_LENGTH(draft_token)>0 THEN UNHEX(SHA2(draft_token,256)) ELSE NULL END
			) VIRTUAL`
const mysqlDraftTokenIndex = draftTokenIndexName + " (mailbox_id,draft_token_key)"

// Hash unbounded draft tokens to keep the index entries small. PostgreSQL's
// escape decoder preserves the text bytes after escaping literal backslashes.
// The original token is also compared when looking up an existing draft.
const postgresDraftTokenKey = `sha256(decode(replace(draft_token,chr(92),repeat(chr(92),2)),'escape'))`
const postgresDraftTokenIndex = draftTokenIndexName + " ON messages(mailbox_id," + postgresDraftTokenKey + ") WHERE draft_token<>'' AND mailbox_id IS NOT NULL"

func draftTokenLookup(driver, mailboxID, token string) (string, []any) {
	const base = "SELECT id FROM messages WHERE mailbox_id=? AND draft_token<>''"
	const match = " AND draft_token=? LIMIT 1"
	switch driver {
	case databaseDriverMySQL:
		return base + " AND draft_token_key=UNHEX(SHA2(?,256))" + match, []any{mailboxID, token, token}
	case databaseDriverPostgres:
		return base + " AND " + postgresDraftTokenKey + "=" + strings.Replace(postgresDraftTokenKey, "draft_token", "?", 1) + match, []any{mailboxID, token, token}
	default:
		return base + match, []any{mailboxID, token}
	}
}

const scheduledBatchColumn = "batch_id VARCHAR(128) NOT NULL DEFAULT ''"
const scheduledBatchIndex = "idx_scheduled_sends_batch"

// Existing v14 databases may lack these columns. Keep the repair under the
// existing schema lock and retain the v14 markers for application rollback.
func ensureExternalMailColumns(ctx context.Context, conn *sql.Conn, driver string) error {
	// Probe all additive changes in one query to preserve the restart budget.
	schema := "current_schema()"
	indexes := `SELECT indexname FROM pg_indexes WHERE schemaname=current_schema() AND
  ((tablename='messages' AND indexname=?) OR (tablename='scheduled_sends' AND indexname=?))`
	if driver == databaseDriverMySQL {
		schema = "DATABASE()"
		indexes = `SELECT DISTINCT index_name FROM information_schema.statistics WHERE table_schema=DATABASE() AND
   ((table_name='messages' AND index_name=?) OR (table_name='scheduled_sends' AND index_name=?))`
	}
	columns := `SELECT CONCAT(table_name,'.',column_name) FROM information_schema.columns WHERE table_schema=` + schema + ` AND
  (table_name='messages' OR (table_name='mail_labels' AND column_name='sort_order')
   OR (table_name='attachments' AND column_name='content_id') OR (table_name='scheduled_sends' AND column_name='batch_id'))`
	rows, err := conn.QueryContext(ctx, columns+" UNION ALL "+indexes, draftTokenIndexName, scheduledBatchIndex)
	if err != nil {
		return err
	}
	present := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		present[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	var changes []string
	for definition := range strings.SplitSeq(externalMessageColumnDefinitions, ",") {
		definition = strings.TrimSpace(definition)
		name, _, _ := strings.Cut(definition, " ")
		if present["messages."+name] {
			continue
		}
		if driver == databaseDriverMySQL {
			definition = name + " LONGTEXT NOT NULL DEFAULT ('')"
		}
		changes = append(changes, "ADD COLUMN "+definition)
	}
	if driver == databaseDriverMySQL {
		if !present["messages.draft_token_key"] {
			changes = append(changes, "ADD COLUMN "+mysqlDraftTokenKeyColumn)
		}
		if !present[draftTokenIndexName] {
			changes = append(changes, "ADD UNIQUE INDEX "+mysqlDraftTokenIndex)
		}
	}
	var statements []string
	if len(changes) != 0 {
		statements = append(statements, "ALTER TABLE messages "+strings.Join(changes, ","))
	}
	if driver == databaseDriverPostgres && !present[draftTokenIndexName] {
		statements = append(statements, "CREATE UNIQUE INDEX "+postgresDraftTokenIndex)
	}
	if len(statements) != 0 {
		// PostgreSQL executes the parameter-free batch in one implicit transaction.
		// MySQL receives a single ALTER statement with all required changes.
		if _, err := conn.ExecContext(ctx, strings.Join(statements, ";")); err != nil {
			return fmt.Errorf("message columns: %w", err)
		}
	}
	if !present["attachments.content_id"] {
		definition := "content_id TEXT NOT NULL DEFAULT ''"
		if driver == databaseDriverMySQL {
			definition = "content_id LONGTEXT NOT NULL DEFAULT ('')"
		}
		if _, err := conn.ExecContext(ctx, "ALTER TABLE attachments ADD COLUMN "+definition); err != nil {
			return fmt.Errorf("attachment content ID: %w", err)
		}
	}
	if !present["scheduled_sends.batch_id"] {
		if _, err := conn.ExecContext(ctx, "ALTER TABLE scheduled_sends ADD COLUMN "+scheduledBatchColumn); err != nil {
			return fmt.Errorf("scheduled batch ID: %w", err)
		}
	}
	if !present[scheduledBatchIndex] {
		if _, err := conn.ExecContext(ctx, "CREATE INDEX "+scheduledBatchIndex+" ON scheduled_sends(batch_id)"); err != nil {
			return fmt.Errorf("scheduled batch index: %w", err)
		}
	}
	if err := ensureExternalLabelOrder(ctx, conn, driver, present["mail_labels.sort_order"]); err != nil {
		return fmt.Errorf("label order: %w", err)
	}
	return nil
}
