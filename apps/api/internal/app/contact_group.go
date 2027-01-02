package app

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
)

func contactGroupIndex(groups []contactGroup, id string) int {
	return slices.IndexFunc(groups, func(g contactGroup) bool { return g.ID == id })
}

func validContactGroupName(name string) bool {
	return name != "" && validateDisplayText(name, 80, false) == nil
}

func (a *App) handleContactGroups(w http.ResponseWriter, r *http.Request) {
	var opts *sql.TxOptions
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	tx, err := a.db.BeginTx(r.Context(), opts)
	if err != nil {
		respondError(w, 500, "failed to load contact groups")
		return
	}
	defer tx.Rollback()
	// Membership and live contact IDs must describe one committed state.
	groups, _, err := a.loadContactGroups(r.Context(), tx, currentUser(r).ID, chi.URLParam(r, "id"), nil)
	if err != nil {
		respondError(w, 500, "failed to load contact groups")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, 500, "failed to load contact groups")
		return
	}
	if id := chi.URLParam(r, "id"); id != "" {
		i := contactGroupIndex(groups, id)
		if i < 0 {
			respondError(w, 404, "contact group not found")
			return
		}
		respondJSON(w, 200, groups[i])
		return
	}
	respondJSON(w, 200, map[string]any{"items": groups})
}

// Omitted contactIds preserves membership. An empty array clears it.
// Incremental edits let concurrent tabs add contacts without lost updates.
type contactGroupEdit struct {
	Name       *string  `json:"name"`
	ContactIDs []string `json:"contactIds"`
	Add        []string `json:"addContactIds"`
	Remove     []string `json:"removeContactIds"`
}

func (edit contactGroupEdit) members(previous []string, owned map[string]bool) ([]string, error) {
	if edit.ContactIDs != nil {
		if edit.Add != nil || edit.Remove != nil {
			return nil, errors.New("cannot combine replacement and incremental edits")
		}
		previous = edit.ContactIDs
	}
	removed := make(map[string]bool)
	for _, id := range edit.Remove {
		if !owned[id] {
			return nil, errors.New("invalid contact id")
		}
		removed[id] = true
	}
	for _, id := range edit.Add {
		if removed[id] {
			return nil, errors.New("conflicting contact edits")
		}
	}
	ids := []string{}
	seen := make(map[string]bool)
	for _, id := range append(previous, edit.Add...) {
		if !owned[id] {
			return nil, errors.New("invalid contact id")
		}
		if !seen[id] && !removed[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	return ids, nil
}

func (a *App) handleSaveContactGroup(w http.ResponseWriter, r *http.Request) {
	var edit contactGroupEdit
	if err := decodeJSONWithLimit(r, &edit, 2<<20); err != nil {
		badRequest(w, err)
		return
	}
	id := chi.URLParam(r, "id")
	if edit.Name == nil && (id == "" || (edit.ContactIDs == nil && edit.Add == nil && edit.Remove == nil)) {
		badRequest(w, errors.New("missing contact group fields"))
		return
	}
	if edit.Name != nil && !validContactGroupName(strings.TrimSpace(*edit.Name)) {
		badRequest(w, errors.New("invalid contact group name"))
		return
	}
	tx, session := a.beginContactWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	groups, owned, err := a.loadContactGroups(r.Context(), tx, currentUser(r).ID, "", slices.Concat(edit.ContactIDs, edit.Add, edit.Remove))
	if err != nil {
		respondError(w, 500, "failed to load contact groups")
		return
	}
	i := contactGroupIndex(groups, id)
	status := http.StatusOK
	if id == "" {
		i = len(groups)
		groups = append(groups, contactGroup{ID: newID("cg")})
		status = http.StatusCreated
	} else if i < 0 {
		respondError(w, 404, "contact group not found")
		return
	}
	if edit.Name != nil {
		name := strings.TrimSpace(*edit.Name)
		for j, other := range groups {
			if j != i && strings.EqualFold(name, other.Name) {
				respondError(w, 409, "contact group already exists")
				return
			}
		}
		groups[i].Name = name
	}
	groups[i].ContactIDs, err = edit.members(groups[i].ContactIDs, owned)
	if err != nil {
		badRequest(w, err)
		return
	}
	if a.storeContactGroups(w, r, tx, groups) && a.commitSessionWrite(w, tx, session, "failed to save contact group") {
		respondJSON(w, status, groups[i])
	}
}

func (a *App) handleDeleteContactGroup(w http.ResponseWriter, r *http.Request) {
	tx, session := a.beginContactWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	groups, _, err := a.loadContactGroups(r.Context(), tx, currentUser(r).ID, "", nil)
	if err != nil {
		respondError(w, 500, "failed to load contact groups")
		return
	}
	i := contactGroupIndex(groups, chi.URLParam(r, "id"))
	if i < 0 {
		respondError(w, 404, "contact group not found")
		return
	}
	if a.storeContactGroups(w, r, tx, slices.Delete(groups, i, i+1)) && a.commitSessionWrite(w, tx, session, "failed to delete contact group") {
		respondJSON(w, 200, map[string]bool{"ok": true})
	}
}
