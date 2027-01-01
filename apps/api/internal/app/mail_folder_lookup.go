package app

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

// Imported and historical folders may have names that cannot be used when
// creating a custom folder. Resolve those names against existing folders.
func (a *App) mailFolderNameForLookup(w http.ResponseWriter, r *http.Request, mailboxID, raw string) (string, bool) {
	name, validationErr := normalizeFolderNameForLookup(raw)
	if validationErr == nil {
		return name, true
	}
	name = strings.TrimSpace(raw)
	where := "f.mailbox_id=? AND lower(f.name)=lower(?)"
	args := []any{mailboxID, name}
	if mailboxID == "" {
		where = `f.mailbox_id IN (SELECT mb.id FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id
 WHERE mb.user_id=? AND mb.status='active' AND d.status='active') AND ` + aggregateMailNamePredicate(a.config().DBDriver, "f.name")
		args[0] = currentUser(r).ID
	}
	var exists int
	err := a.db.QueryRowContext(r.Context(), "SELECT 1 FROM folders f WHERE "+where+" LIMIT 1", args...).Scan(&exists)
	if err == nil {
		return name, true
	}
	if errors.Is(err, sql.ErrNoRows) {
		badRequest(w, validationErr)
	} else {
		respondError(w, http.StatusInternalServerError, "failed to load folder")
	}
	return "", false
}
