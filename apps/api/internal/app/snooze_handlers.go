package app

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// Called inside the session-authenticated mail group. Snooze never grants
// write access to a shared mailbox or mirror of an external account.
func (a *App) registerSnoozeRoutes(r chi.Router) {
	s := a.startSnoozes()
	read := a.requireAllPermissions(PermissionMailAccess, PermissionMailRead)
	write := a.requireAllPermissions(PermissionMailAccess, PermissionMailRead, PermissionMailOrganize)
	r.With(read, s.withSchema).Get("/mail/snoozed", a.handleListSnoozed)
	r.With(write, s.withSchema).Post("/mail/messages/{id}/snooze", a.handleSnooze)
	r.With(write, s.withSchema).Post("/mail/messages/{id}/unsnooze", a.handleUnsnooze)
}

func (s *snoozeService) withSchema(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// External drivers enforce a versioned table allowlist at startup.
		// An unversioned CREATE there would prevent the next restart.
		if s.config().DBDriver != databaseDriverSQLite {
			respondError(w, http.StatusNotImplemented, "snooze requires SQLite")
			return
		}
		if err := s.ensureSchema(r.Context()); err != nil {
			s.respondInternalError(w, err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) respondSnoozeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		respondError(w, http.StatusNotFound, "message not found")
	case errors.Is(err, errSnoozeTime):
		badRequest(w, errSnoozeTime)
	case errors.Is(err, errSnoozeFolder):
		respondError(w, http.StatusConflict, errSnoozeFolder.Error())
	case errors.Is(err, errMessageSourceChanged), errors.Is(err, errSnoozeBusy):
		respondError(w, http.StatusConflict, errSnoozeBusy.Error())
	default:
		a.respondInternalError(w, err)
	}
}

// time.Parse alone also accepts offsets such as +24:00 and silently
// truncates sub-nanosecond fractions.
var snoozeTimeFormat = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func (a *App) handleSnooze(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Until mailActionField[string] `json:"until"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := decodeMailAction(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	until, err := time.Parse(time.RFC3339Nano, req.Until.value)
	if err != nil || !snoozeTimeFormat.MatchString(req.Until.value) {
		badRequest(w, errSnoozeTime)
		return
	}
	info, err := a.snoozeMessage(r.Context(), currentUser(r).ID, chi.URLParam(r, "id"), until)
	if err != nil {
		a.respondSnoozeError(w, err)
		return
	}
	a.publishSyncEventForMailboxes(r.Context(), []string{info.MailboxID})
	respondJSON(w, http.StatusOK, struct {
		OK bool `json:"ok"`
		snoozeInfo
	}{true, info})
}

func (a *App) handleUnsnooze(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength != 0 {
		var req *struct{}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if decodeMailAction(r, &req) != nil || req == nil {
			badRequest(w, errors.New("expected an empty request"))
			return
		}
	}
	mailboxID, err := a.restoreSnooze(r.Context(), currentUser(r).ID, chi.URLParam(r, "id"), time.Time{})
	if err != nil {
		a.respondSnoozeError(w, err)
		return
	}
	if mailboxID != "" {
		a.publishSyncEventForMailboxes(r.Context(), []string{mailboxID})
	}
	respondJSON(w, http.StatusOK, map[string]bool{"ok": true, "restored": mailboxID != ""})
}

type snoozeListItem struct {
	snoozeInfo
	MailboxAddress string `json:"mailboxAddress"`
	Subject        string `json:"subject"`
	From           string `json:"from"`
	FromName       string `json:"fromName,omitempty"`
	Snippet        string `json:"snippet"`
	ReceivedAt     string `json:"receivedAt"`
	IsRead         bool   `json:"isRead"`
	IsStarred      bool   `json:"isStarred"`
	HasAttachments bool   `json:"hasAttachments"`
}

func (a *App) handleListSnoozed(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["mailboxId"]) > 1 || len(q["limit"]) > 1 || len(q["cursor"]) > 1 || len(q.Get("cursor")) > 512 {
		badRequest(w, errors.New("invalid snooze query"))
		return
	}
	limit := 50
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			badRequest(w, errors.New("limit must be between 1 and 100"))
			return
		}
	}
	where := activeSnoozes + ` AND s.user_id=?`
	args := []any{currentUser(r).ID}
	if q.Has("mailboxId") {
		mailboxID := strings.TrimSpace(q.Get("mailboxId"))
		if mailboxID == "" {
			badRequest(w, errors.New("mailboxId cannot be empty"))
			return
		}
		if _, err := a.mailboxForCurrentUserWithID(r, mailboxID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				respondError(w, http.StatusNotFound, "mailbox not found")
			} else {
				a.respondInternalError(w, err)
			}
			return
		}
		where += " AND s.mailbox_id=?"
		args = append(args, mailboxID)
	}
	if raw := q.Get("cursor"); raw != "" {
		at, id, err := parseOpenAPIListCursor(raw)
		if err != nil || id == "" || len(id) > 64 || strings.ContainsRune(id, 0) || at != queueTimestamp(parseTime(at)) {
			badRequest(w, errors.New("invalid cursor"))
			return
		}
		where += " AND (s.wake_at,s.message_id)>(?,?)"
		args = append(args, at, id)
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT s.message_id,s.mailbox_id,s.folder_id,f.name,
	 s.original_folder_id,s.original_folder,s.snoozed_at,s.wake_at,mb.address,
	 m.subject,m.from_addr,m.from_name,m.snippet,m.received_at,m.is_read,m.is_starred,m.has_attachments`+
		where+` ORDER BY s.wake_at,s.message_id LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		a.respondInternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]snoozeListItem, 0, limit)
	next := ""
	for rows.Next() {
		if len(items) == limit {
			last := items[limit-1]
			next = encodeOpenAPIListCursor(last.Until, last.MessageID)
			break
		}
		var item snoozeListItem
		if err := rows.Scan(&item.MessageID, &item.MailboxID, &item.FolderID, &item.Folder,
			&item.OriginalFolderID, &item.OriginalFolder, &item.SnoozedAt, &item.Until, &item.MailboxAddress,
			&item.Subject, &item.From, &item.FromName, &item.Snippet, &item.ReceivedAt, &item.IsRead, &item.IsStarred, &item.HasAttachments); err != nil {
			a.respondInternalError(w, err)
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		a.respondInternalError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
}
