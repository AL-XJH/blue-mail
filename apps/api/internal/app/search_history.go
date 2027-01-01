package app

import (
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	searchHistory    searchCollection = "search_history"
	maxSearchHistory                  = 30
)

type searchHistoryItem struct {
	ID string `json:"id"`
	searchCriteria
	LastUsedAt time.Time `json:"lastUsedAt"`
	UseCount   int       `json:"useCount"`
}

func (a *App) handleListSearchHistory(w http.ResponseWriter, r *http.Request) {
	items, err := loadSearchList[searchHistoryItem](a, r, a.db, searchHistory)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load search history")
		return
	}
	limit := parseOpenAPILimit(r, maxSearchHistory, maxSearchHistory)
	a.respondSearchList(w, r, items[:min(limit, len(items))])
}

// Only explicit submissions enter history. Listing mail, fetching another
// page and typing partial queries must not silently record private searches.
func (a *App) handleRecordSearch(w http.ResponseWriter, r *http.Request) {
	var req searchCriteriaInput
	if err := decodeJSONWithLimit(r, &req, maxSearchBodyBytes); err != nil {
		respondError(w, http.StatusBadRequest, "invalid search history request")
		return
	}
	criteria := searchCriteria{Query: req.Query.value, Filter: req.Filter.value}
	if err := a.normalizeSearchCriteria(&criteria); err != nil {
		badRequest(w, err)
		return
	}
	tx, session := a.beginSearchWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	items, err := loadSearchList[searchHistoryItem](a, r, tx, searchHistory)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load search history")
		return
	}
	index := slices.IndexFunc(items, func(item searchHistoryItem) bool { return item.searchCriteria == criteria })
	item := searchHistoryItem{searchCriteria: criteria}
	status := http.StatusCreated
	if index >= 0 {
		item = items[index]
		items = slices.Delete(items, index, index+1)
		status = http.StatusOK
	} else {
		item.ID = newID("hist")
	}
	item.LastUsedAt = a.now().UTC()
	item.UseCount++
	items = slices.Insert(items[:min(len(items), maxSearchHistory-1)], 0, item)
	if commitSearchList(a, w, r, tx, session, searchHistory, items) {
		respondJSON(w, status, item)
	}
}

func (a *App) handleDeleteSearchHistoryItem(w http.ResponseWriter, r *http.Request) {
	tx, session := a.beginSearchWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	items, err := loadSearchList[searchHistoryItem](a, r, tx, searchHistory)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load search history")
		return
	}
	id := chi.URLParam(r, "id")
	index := slices.IndexFunc(items, func(item searchHistoryItem) bool { return item.ID == id })
	if index < 0 {
		respondError(w, http.StatusNotFound, "search history item not found")
		return
	}
	if commitSearchList(a, w, r, tx, session, searchHistory, slices.Delete(items, index, index+1)) {
		respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func (a *App) handleClearSearchHistory(w http.ResponseWriter, r *http.Request) {
	// Never treat a misplaced ?id= or a filtered list URL as clear-all.
	if r.URL.RawQuery != "" {
		respondError(w, http.StatusBadRequest, "clear history takes no parameters")
		return
	}
	if hasBody, err := hasRequestBody(r); err != nil || hasBody {
		respondError(w, http.StatusBadRequest, "clear history takes no parameters")
		return
	}
	tx, session := a.beginSearchWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if commitSearchList(a, w, r, tx, session, searchHistory, []searchHistoryItem{}) {
		respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
