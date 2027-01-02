package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Keep the address book's bounded group index separate from contacts. Older
// clients can continue upserting by email without changing any memberships.
const (
	maxContactGroups      = 200
	maxContactMemberships = 50000
)

type contactGroup struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	ContactIDs []string `json:"contactIds"`
}

// External schema validation and native restore require an exact table set.
// There we use the private preference namespace cleared by user deletion.
func contactGroupStorage(driver, userID string) (table, column, key string) {
	if driver == databaseDriverSQLite {
		return "contact_groups", "user_id", userID
	}
	return "system_settings", keyColumnSQL(driver), "userPreference:" + userID + ":contactGroups"
}

func (a *App) initContactGroups() func(http.Handler) http.Handler {
	var mu sync.Mutex
	ready := a.config().DBDriver != databaseDriverSQLite
	ensure := func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if ready {
			return nil
		}
		_, err := a.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS contact_groups (
   user_id TEXT PRIMARY KEY NOT NULL REFERENCES users(id) ON DELETE CASCADE,
   value TEXT NOT NULL, updated_at TEXT NOT NULL
  )`)
		ready = err == nil
		return err
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			if err := ensure(r.Context()); err != nil {
				respondError(w, 500, "failed to initialize contact groups")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Resolve IDs against the current user's live contacts, including after
// deletion by the legacy endpoint. Recreating an email gets a fresh ID.
func (a *App) loadContactGroups(ctx context.Context, db userQueryer, userID, groupID string, requiredIDs []string) ([]contactGroup, map[string]bool, error) {
	table, column, key := contactGroupStorage(a.config().DBDriver, userID)
	var raw string
	err := db.QueryRowContext(ctx, "SELECT value FROM "+table+" WHERE "+column+"=?", key).Scan(&raw)
	groups := []contactGroup{}
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &groups); err != nil || groups == nil {
			return nil, nil, errors.New("invalid contact groups")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	if groupID != "" {
		index := contactGroupIndex(groups, groupID)
		if index < 0 {
			return []contactGroup{}, nil, nil
		}
		groups = groups[index : index+1]
	}
	// Query only IDs referenced by these groups or by the pending edit.
	// The address book can grow independently of the membership limit.
	var requested []string
	seen := make(map[string]bool)
	add := func(values []string) {
		for _, id := range values {
			if !seen[id] {
				seen[id] = true
				requested = append(requested, id)
			}
		}
	}
	for _, group := range groups {
		add(group.ContactIDs)
	}
	add(requiredIDs)
	ids := make(map[string]bool, len(requested))
	for len(requested) > 0 {
		batch := requested[:min(len(requested), 500)]
		args := make([]any, 1, len(batch)+1)
		args[0] = userID
		for _, id := range batch {
			args = append(args, id)
		}
		query := "SELECT id FROM contacts WHERE user_id=? AND id IN (" + strings.Repeat("?,", len(batch)-1) + "?)"
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, nil, err
			}
			ids[id] = true
		}
		err = rows.Err()
		closeErr := rows.Close()
		if err != nil {
			return nil, nil, err
		}
		if closeErr != nil {
			return nil, nil, closeErr
		}
		requested = requested[len(batch):]
	}
	for i, g := range groups {
		groups[i].ContactIDs = slices.DeleteFunc(g.ContactIDs, func(id string) bool { return !ids[id] })
	}
	return groups, ids, nil
}

func (a *App) beginContactWrite(w http.ResponseWriter, r *http.Request) (*sql.Tx, lockedSession) {
	tx, s := a.beginAccountSessionWrite(w, r)
	if tx == nil {
		return nil, lockedSession{}
	}
	u, err := a.userByIDWith(r.Context(), tx, currentUser(r).ID)
	if err != nil || !userHasPermission(u, PermissionMailContacts) {
		tx.Rollback()
		if err != nil {
			respondError(w, 500, "failed to check contact permissions")
		} else {
			respondError(w, 403, "permission required")
		}
		return nil, lockedSession{}
	}
	return tx, s
}

func (a *App) storeContactGroups(w http.ResponseWriter, r *http.Request, tx *sql.Tx, groups []contactGroup) bool {
	total := 0
	for _, g := range groups {
		total += len(g.ContactIDs)
	}
	if len(groups) > maxContactGroups || total > maxContactMemberships {
		respondError(w, 409, "contact group or membership limit exceeded")
		return false
	}
	driver := a.config().DBDriver
	table, column, key := contactGroupStorage(driver, currentUser(r).ID)
	var err error
	if len(groups) == 0 {
		_, err = tx.ExecContext(r.Context(), "DELETE FROM "+table+" WHERE "+column+"=?", key)
	} else {
		query := upsertSQL(driver, "INSERT INTO "+table+"("+column+",value,updated_at) VALUES(?,?,?)", "("+column+")", "value=excluded.value,updated_at=excluded.updated_at", "value=VALUES(value),updated_at=VALUES(updated_at)")
		_, err = tx.ExecContext(r.Context(), query, key, jsonEncode(groups), messageTimestamp(a.now()))
	}
	if err != nil {
		respondError(w, 500, "failed to save contact groups")
		return false
	}
	return true
}
