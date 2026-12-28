package app

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
)

// Enough for the maximum content even with JSON-escaped surrogate pairs.
const quickReplyRequestBytes = 128 << 10

func decodeQuickReply(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := decodeJSONWithLimit(r, dst, quickReplyRequestBytes); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, http.StatusRequestEntityTooLarge, "quick reply request too large")
		} else {
			badRequest(w, err)
		}
		return false
	}
	return true
}

func (a *App) handleListQuickReplies(w http.ResponseWriter, r *http.Request) {
	items, err := a.quickReplies(r.Context(), a.db, currentUser(r).ID)
	if err != nil {
		a.respondInternalError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) loadQuickReply(w http.ResponseWriter, r *http.Request, db dbQueryer) (quickReply, bool) {
	item, err := a.quickReplyByID(r.Context(), db, currentUser(r).ID, chi.URLParam(r, "id"))
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "quick reply not found")
	} else if err != nil {
		a.respondInternalError(w, err)
	}
	return item, err == nil
}

func (a *App) handleGetQuickReply(w http.ResponseWriter, r *http.Request) {
	if item, ok := a.loadQuickReply(w, r, a.db); ok {
		respondJSON(w, http.StatusOK, item)
	}
}

// Serialize quota checks and partial edits on the owning user, and recheck
// grants and the session after the request body has finished arriving.
func (a *App) beginQuickReplyWrite(w http.ResponseWriter, r *http.Request) (*sql.Tx, lockedSession) {
	tx, session := a.beginAccountSessionWrite(w, r)
	if tx == nil {
		return nil, lockedSession{}
	}
	user, err := a.userByIDWith(r.Context(), tx, currentUser(r).ID)
	if err != nil {
		tx.Rollback()
		a.respondInternalError(w, err)
		return nil, lockedSession{}
	}
	if !userHasPermission(user, PermissionMailAccess) || !userHasPermission(user, PermissionMailSend) {
		tx.Rollback()
		respondError(w, http.StatusForbidden, "permission required")
		return nil, lockedSession{}
	}
	return tx, session
}

type quickReplyPatch struct {
	Name     *string `json:"name"`
	Subject  *string `json:"subject"`
	Body     *string `json:"body"`
	Revision *string `json:"revision"`
}

func (p quickReplyPatch) apply(item *quickReply) error {
	if p.Name != nil {
		if err := validateDisplayText(*p.Name, quickReplyNameLimit, false); err != nil {
			return err
		}
		item.Name = strings.TrimSpace(*p.Name)
	}
	if item.Name == "" {
		return errors.New("name is required")
	}
	if p.Subject != nil {
		item.Subject = *p.Subject
	}
	if p.Body != nil {
		item.Body = *p.Body
	}
	var err error
	item.quickReplyContent, item.Variables, err = item.quickReplyContent.process(nil)
	return err
}

func checkQuickReplyRevision(w http.ResponseWriter, item quickReply, revision *string) bool {
	if revision != nil && *revision != item.Revision {
		respondError(w, http.StatusConflict, "quick reply changed, refresh and retry")
		return false
	}
	return true
}

func (a *App) handleSaveQuickReply(w http.ResponseWriter, r *http.Request) {
	var patch quickReplyPatch
	if !decodeQuickReply(w, r, &patch) {
		return
	}
	id := chi.URLParam(r, "id")
	if patch.Name == nil && patch.Subject == nil && patch.Body == nil {
		respondError(w, http.StatusBadRequest, "no quick reply fields provided")
		return
	}
	if id == "" && patch.Revision != nil {
		respondError(w, http.StatusBadRequest, "revision is only valid on update")
		return
	}
	tx, session := a.beginQuickReplyWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	ctx, userID := r.Context(), currentUser(r).ID
	items, err := a.quickReplies(ctx, tx, userID)
	if err != nil {
		a.respondInternalError(w, err)
		return
	}
	var item quickReply
	if id != "" {
		index := slices.IndexFunc(items, func(q quickReply) bool { return q.ID == id })
		if index < 0 {
			respondError(w, http.StatusNotFound, "quick reply not found")
			return
		}
		item = items[index]
		if !checkQuickReplyRevision(w, item, patch.Revision) {
			return
		}
	}
	if err := patch.apply(&item); err != nil {
		badRequest(w, err)
		return
	}
	for _, existing := range items {
		if !strings.EqualFold(item.Name, existing.Name) {
			continue
		}
		// An exact retry of a create or edit keeps its original revision.
		if (id == "" || existing.ID == id) && item.Name == existing.Name && item.quickReplyContent == existing.quickReplyContent {
			if a.commitSessionWrite(w, tx, session, "failed to confirm quick reply") {
				respondJSON(w, http.StatusOK, existing)
			}
			return
		}
		if existing.ID != id {
			respondError(w, http.StatusConflict, "quick reply name already exists")
			return
		}
	}
	status := http.StatusOK
	item.UpdatedAt = a.now().UTC()
	item.Revision = newID("rev")
	if id == "" {
		if len(items) >= maxQuickReplies {
			respondError(w, http.StatusConflict, "quick reply limit reached")
			return
		}
		item.ID = newID("reply")
		item.CreatedAt = item.UpdatedAt
		status = http.StatusCreated
	}
	if err := a.storeQuickReply(ctx, tx, userID, item); err != nil {
		a.respondInternalError(w, err)
		return
	}
	if a.commitSessionWrite(w, tx, session, "failed to save quick reply") {
		respondJSON(w, status, item)
	}
}

func (a *App) handleDeleteQuickReply(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["revision"]) > 1 {
		respondError(w, http.StatusBadRequest, "invalid revision")
		return
	}
	tx, session := a.beginQuickReplyWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	item, ok := a.loadQuickReply(w, r, tx)
	if !ok {
		return
	}
	if revisions := query["revision"]; len(revisions) > 0 && !checkQuickReplyRevision(w, item, &revisions[0]) {
		return
	}
	if err := a.removeQuickReply(r.Context(), tx, currentUser(r).ID, item.ID); err != nil {
		a.respondInternalError(w, err)
		return
	}
	if a.commitSessionWrite(w, tx, session, "failed to delete quick reply") {
		respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
