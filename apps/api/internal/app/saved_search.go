package app

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	maxSavedSearches   = 50
	maxSearchBodyBytes = 8 << 10
)

type searchCriteria struct {
	Query  string `json:"query"`
	Filter string `json:"filter"`
}

// Only an omitted field may inherit a previous value or a default. Use
// the same duplicate and null checks as other mail mutation requests.
type searchCriteriaInput struct {
	Query  mailActionField[string] `json:"query"`
	Filter mailActionField[string] `json:"filter"`
}

func (a *App) normalizeSearchCriteria(criteria *searchCriteria) error {
	criteria.Query = strings.TrimSpace(criteria.Query)
	criteria.Filter = strings.ToLower(strings.TrimSpace(criteria.Filter))
	switch criteria.Filter {
	case "":
		criteria.Filter = "all"
	case "all", "read", "unread", "starred", "attachments":
	default:
		return errors.New("invalid search filter")
	}
	if err := validateDisplayText(criteria.Query, 256, false); err != nil {
		return err
	}
	// Validate with the same parser used for q on the message list. Keep
	// quoted spaces, exclusions and relative dates intact for later replay.
	_, _, _, err := a.webmailSearchFilter(criteria.Query, nil, a.now())
	return err
}

type savedSearch struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	searchCriteria
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (a *App) handleListSavedSearches(w http.ResponseWriter, r *http.Request) {
	items, err := loadSearchList[savedSearch](a, r, a.db, savedSearches)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load saved searches")
		return
	}
	a.respondSearchList(w, r, items)
}

func (a *App) handleSaveSearch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name mailActionField[string] `json:"name"`
		searchCriteriaInput
	}
	if err := decodeJSONWithLimit(r, &req, maxSearchBodyBytes); err != nil {
		respondError(w, http.StatusBadRequest, "invalid saved search request")
		return
	}
	if !req.Name.supplied && !req.Query.supplied && !req.Filter.supplied {
		respondError(w, http.StatusBadRequest, "no search fields provided")
		return
	}
	tx, session := a.beginSearchWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	items, err := loadSearchList[savedSearch](a, r, tx, savedSearches)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load saved searches")
		return
	}

	// Merge with the current row under the user lock. A rename from another
	// tab must not restore stale criteria or recreate a deleted search.
	var item savedSearch
	id := chi.URLParam(r, "id")
	index := -1
	if id != "" {
		index = slices.IndexFunc(items, func(s savedSearch) bool { return s.ID == id })
		if index < 0 {
			respondError(w, http.StatusNotFound, "saved search not found")
			return
		}
		item = items[index]
	}
	if req.Name.supplied {
		item.Name = strings.TrimSpace(req.Name.value)
	}
	if req.Query.supplied {
		item.Query = req.Query.value
	}
	if req.Filter.supplied {
		item.Filter = req.Filter.value
	}
	if item.Name == "" {
		respondError(w, http.StatusBadRequest, "search name is required")
		return
	}
	if err := validateDisplayText(item.Name, 80, false); err != nil {
		badRequest(w, err)
		return
	}
	if err := a.normalizeSearchCriteria(&item.searchCriteria); err != nil {
		badRequest(w, err)
		return
	}
	for i, existing := range items {
		if i == index || !strings.EqualFold(existing.Name, item.Name) {
			continue
		}
		if index < 0 && existing.Name == item.Name && existing.searchCriteria == item.searchCriteria {
			// Safe retry if the original creation response was lost.
			index, item = i, existing
			break
		}
		respondError(w, http.StatusConflict, "search name already exists")
		return
	}
	status := http.StatusOK
	now := a.now().UTC()
	if index < 0 {
		if len(items) >= maxSavedSearches {
			respondError(w, http.StatusConflict, "saved search limit reached")
			return
		}
		status = http.StatusCreated
		item.ID = newID("search")
		item.CreatedAt = now
	} else {
		if items[index] == item {
			// Retries also return private data. Recheck expiry and release
			// the user and session locks before sending the receipt.
			if a.commitSessionWrite(w, tx, session, "failed to confirm saved search") {
				respondJSON(w, http.StatusOK, item)
			}
			return
		}
		items = slices.Delete(items, index, index+1)
	}
	item.UpdatedAt = now
	items = slices.Insert(items, 0, item)
	if commitSearchList(a, w, r, tx, session, savedSearches, items) {
		respondJSON(w, status, item)
	}
}

func (a *App) handleDeleteSavedSearch(w http.ResponseWriter, r *http.Request) {
	tx, session := a.beginSearchWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	items, err := loadSearchList[savedSearch](a, r, tx, savedSearches)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load saved searches")
		return
	}
	id := chi.URLParam(r, "id")
	index := slices.IndexFunc(items, func(item savedSearch) bool { return item.ID == id })
	if index < 0 {
		respondError(w, http.StatusNotFound, "saved search not found")
		return
	}
	if commitSearchList(a, w, r, tx, session, savedSearches, slices.Delete(items, index, index+1)) {
		respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
