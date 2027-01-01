package app

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// Lock current rows in ID order, then compare the locations read by the rule.
// PostgreSQL and MySQL keep the row locks until the label write commits.
// SQLite rejects a write if another connection changed this read snapshot.
func (a *App) lockedRuleMessageIDs(ctx context.Context, tx *sql.Tx, messages []ruleMessageLocation) ([]string, error) {
	if len(messages) == 0 {
		return nil, nil
	}
	expected := make(map[string]maildirLocation, len(messages))
	args := make([]any, 0, len(messages))
	for _, msg := range messages {
		expected[msg.ID] = msg.maildirLocation
		args = append(args, msg.ID)
	}
	params := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
	query := `SELECT id,COALESCE(mailbox_id,''),COALESCE(folder_id,''),imap_uid
		FROM messages WHERE id IN (` + params + `) ORDER BY id`
	driver := a.config().DBDriver
	if driver == databaseDriverPostgres || driver == databaseDriverMySQL {
		query += " FOR UPDATE"
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0, len(messages))
	for rows.Next() {
		var id string
		var current maildirMessageState
		if err := rows.Scan(&id, &current.MailboxID, &current.FolderID, &current.IMAPUID); err != nil {
			return nil, err
		}
		if expected[id].matches(current) {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

func (a *App) applyExistingRuleLabels(ctx context.Context, userID, mailboxID, labelID string, messages []ruleMessageLocation) (int64, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	ids, err := a.lockedRuleMessageIDs(ctx, tx, messages)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	if err := a.insertExistingRuleLabelsWith(ctx, tx, userID, mailboxID, labelID, ids); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int64(len(ids)), nil
}

func (a *App) addExistingRuleLabel(ctx context.Context, msg ruleMessageLocation, labelID string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := a.lockedRuleMessageIDs(ctx, tx, []ruleMessageLocation{msg})
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return errMessageSourceChanged
	}
	query := insertIgnoreSQL(a.config().DBDriver, `INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,?)`, `(message_id,label_id)`)
	if _, err := tx.ExecContext(ctx, query, msg.ID, labelID, a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}
