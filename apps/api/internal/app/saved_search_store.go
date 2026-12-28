package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
)

// A bounded, ordered list per user keeps simultaneous edits, pruning and
// reordering atomic even when two requests have the same timestamp.
// Only module constants are used for table names, never request parameters.
type searchCollection string

const savedSearches searchCollection = "saved_searches"

// Initialize once per router, after authentication. A canceled request or
// transient DDL error must not disable the feature until the next restart.
func (a *App) initSearchCollection(table searchCollection) func(http.Handler) http.Handler {
	var mu sync.Mutex
	ready := a.config().DBDriver != databaseDriverSQLite
	ensure := func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if ready {
			return nil
		}
		_, err := a.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+string(table)+` (
			user_id TEXT PRIMARY KEY NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			value TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`)
		ready = err == nil
		return err
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			if err := ensure(r.Context()); err != nil {
				respondError(w, http.StatusInternalServerError, "failed to initialize searches")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// External schemas and native backups require an exact table set. Use the
// existing private preference namespace there, also purged on user deletion.
func (c searchCollection) storage(driver, userID string) (table, column, key string) {
	if driver == databaseDriverMySQL || driver == databaseDriverPostgres {
		return "system_settings", keyColumnSQL(driver), "userPreference:" + userID + ":" + string(c)
	}
	return string(c), "user_id", userID
}

func loadSearchList[T any](a *App, r *http.Request, db dbQueryer, c searchCollection) ([]T, error) {
	table, column, key := c.storage(a.config().DBDriver, currentUser(r).ID)
	var raw string
	err := db.QueryRowContext(r.Context(), "SELECT value FROM "+table+" WHERE "+column+"=?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return []T{}, nil
	}
	if err != nil {
		return nil, err
	}
	var items []T
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, err
	}
	if items == nil {
		return nil, errors.New("invalid search list")
	}
	return items, nil
}

func canAccessSearches(user *User) bool {
	return userHasPermission(user, PermissionMailAccess) && userHasPermission(user, PermissionMailRead)
}

func (a *App) respondSearchList(w http.ResponseWriter, r *http.Request, items any) {
	// Schema setup and the list read can wait behind other requests. Confirm
	// the same account still has access before returning its private queries.
	user, err := a.authenticateRequest(r)
	switch {
	case errors.Is(err, errAuthenticationFailed):
		respondExpiredSession(w)
	case err != nil:
		respondError(w, http.StatusInternalServerError, "failed to verify search access")
	case user.ID != currentUser(r).ID:
		respondExpiredSession(w)
	case !canAccessSearches(user):
		respondError(w, http.StatusForbidden, "permission required")
	default:
		respondJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}

func (a *App) lockSearchWriter(w http.ResponseWriter, r *http.Request) (*sql.Tx, lockedSession) {
	if a.config().DBDriver != databaseDriverSQLite {
		return a.beginAccountSessionWrite(w, r)
	}
	// A deferred SQLite transaction cannot upgrade a stale read snapshot
	// after another instance commits. Reserve the writer before any read
	// so busy_timeout applies, without changing rows or firing triggers.
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err == nil {
		_, err = tx.ExecContext(r.Context(), "UPDATE users SET updated_at=updated_at WHERE 0")
		if err != nil {
			tx.Rollback()
		}
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start search write")
		return nil, lockedSession{}
	}
	session, ok := a.requireLockedSessionTx(w, r, tx, currentUser(r).ID)
	if !ok {
		tx.Rollback()
		return nil, lockedSession{}
	}
	return tx, session
}

func (a *App) beginSearchWrite(w http.ResponseWriter, r *http.Request) (*sql.Tx, lockedSession) {
	tx, session := a.lockSearchWriter(w, r)
	if tx == nil {
		return nil, lockedSession{}
	}
	user, err := a.userByIDWith(r.Context(), tx, currentUser(r).ID)
	if errors.Is(err, errNotFound) || err == nil && user.Disabled {
		tx.Rollback()
		respondExpiredSession(w)
		return nil, lockedSession{}
	}
	if err != nil {
		tx.Rollback()
		respondError(w, http.StatusInternalServerError, "failed to check search permissions")
		return nil, lockedSession{}
	}
	if !canAccessSearches(user) {
		tx.Rollback()
		respondError(w, http.StatusForbidden, "permission required")
		return nil, lockedSession{}
	}
	return tx, session
}

func commitSearchList[T any](a *App, w http.ResponseWriter, r *http.Request, tx *sql.Tx, session lockedSession, c searchCollection, items []T) bool {
	driver := a.config().DBDriver
	table, column, key := c.storage(driver, currentUser(r).ID)
	var err error
	if len(items) == 0 {
		_, err = tx.ExecContext(r.Context(), "DELETE FROM "+table+" WHERE "+column+"=?", key)
	} else {
		var raw []byte
		raw, err = json.Marshal(items)
		if err == nil {
			query := upsertSQL(driver, "INSERT INTO "+table+"("+column+",value,updated_at) VALUES(?,?,?)", "("+column+")",
				"value=excluded.value,updated_at=excluded.updated_at", "value=VALUES(value),updated_at=VALUES(updated_at)")
			_, err = tx.ExecContext(r.Context(), query, key, string(raw), messageTimestamp(a.now()))
		}
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save searches")
		return false
	}
	return a.commitSessionWrite(w, tx, session, "failed to save searches")
}
