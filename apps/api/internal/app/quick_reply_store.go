package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"
)

const maxQuickReplies = 50

type quickReply struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	quickReplyContent
	Variables []string  `json:"variables"`
	Revision  string    `json:"revision"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Initialize on first authorized use. A failed DDL attempt is retryable.
func (a *App) initQuickReplies() func(http.Handler) http.Handler {
	var mu sync.Mutex
	ready := a.config().DBDriver != databaseDriverSQLite
	ensure := func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if ready {
			return nil
		}
		_, err := a.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS quick_replies (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			id TEXT NOT NULL, value TEXT NOT NULL, updated_at TEXT NOT NULL,
			PRIMARY KEY(user_id, id)
		)`)
		ready = err == nil
		return err
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			if err := ensure(r.Context()); err != nil {
				a.respondInternalError(w, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// External schemas and native restores require an exact set of tables.
// The private preference namespace is also purged on account deletion.
func quickReplyPrefix(userID string) string {
	return "userPreference:" + userID + ":quickReply:"
}

func (a *App) quickReplies(ctx context.Context, db dbRowsQueryer, userID string) ([]quickReply, error) {
	driver := a.config().DBDriver
	query := `SELECT value FROM quick_replies WHERE user_id=? ORDER BY updated_at DESC,id`
	args := []any{userID}
	if driver != databaseDriverSQLite {
		key := keyColumnSQL(driver)
		if driver == databaseDriverPostgres {
			key += ` COLLATE "C"`
		}
		// Binary range, so '_' in a user ID cannot match a different user.
		prefix := quickReplyPrefix(userID)
		query = "SELECT value FROM system_settings WHERE " + key + ">=? AND " + key + "<? ORDER BY updated_at DESC," + key
		args = []any{prefix, prefix[:len(prefix)-1] + ";"}
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []quickReply{}
	for rows.Next() {
		item, err := scanQuickReply(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func scanQuickReply(row rowScanner) (quickReply, error) {
	var raw string
	var item quickReply
	if err := row.Scan(&raw); err != nil {
		return item, err
	}
	if err := json.Unmarshal([]byte(raw), &item); err != nil {
		return item, err
	}
	if item.ID == "" || item.Revision == "" {
		return item, errors.New("invalid quick reply record")
	}
	return item, nil
}

func (a *App) quickReplyByID(ctx context.Context, db dbQueryer, userID, id string) (quickReply, error) {
	driver := a.config().DBDriver
	if driver == databaseDriverSQLite {
		return scanQuickReply(db.QueryRowContext(ctx, `SELECT value FROM quick_replies WHERE user_id=? AND id=?`, userID, id))
	}
	return scanQuickReply(db.QueryRowContext(ctx, "SELECT value FROM system_settings WHERE "+keyColumnSQL(driver)+"=?", quickReplyPrefix(userID)+id))
}

func (a *App) storeQuickReply(ctx context.Context, tx *sql.Tx, userID string, item quickReply) error {
	raw, err := json.Marshal(item)
	if err != nil {
		return err
	}
	driver := a.config().DBDriver
	stamp := messageTimestamp(item.UpdatedAt)
	if driver == databaseDriverSQLite {
		_, err = tx.ExecContext(ctx, `INSERT INTO quick_replies(user_id,id,value,updated_at) VALUES(?,?,?,?)
			ON CONFLICT(user_id,id) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, userID, item.ID, string(raw), stamp)
	} else {
		key := keyColumnSQL(driver)
		query := upsertSQL(driver, "INSERT INTO system_settings("+key+",value,updated_at) VALUES(?,?,?)", "("+key+")",
			"value=excluded.value,updated_at=excluded.updated_at", "value=VALUES(value),updated_at=VALUES(updated_at)")
		_, err = tx.ExecContext(ctx, query, quickReplyPrefix(userID)+item.ID, string(raw), stamp)
	}
	return err
}

func (a *App) removeQuickReply(ctx context.Context, tx *sql.Tx, userID, id string) error {
	driver := a.config().DBDriver
	if driver == databaseDriverSQLite {
		_, err := tx.ExecContext(ctx, `DELETE FROM quick_replies WHERE user_id=? AND id=?`, userID, id)
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM system_settings WHERE "+keyColumnSQL(driver)+"=?", quickReplyPrefix(userID)+id)
	return err
}
