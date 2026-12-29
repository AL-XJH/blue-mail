package app

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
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

// Omission keeps the original unconditional write. Never let an empty
// or malformed precondition silently opt out of conflict detection.
func validSnoozeVersion(field mailActionField[string]) bool {
	if !field.supplied {
		return true
	}
	if field.value == "" || len(field.value) > 64 {
		return false
	}
	for _, c := range field.value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func (a *App) handleSnooze(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Until     mailActionField[string] `json:"until"`
		IfVersion mailActionField[string] `json:"ifVersion"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := decodeMailAction(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if !validSnoozeVersion(req.IfVersion) {
		badRequest(w, errors.New("invalid ifVersion"))
		return
	}
	until, err := time.Parse(time.RFC3339Nano, req.Until.value)
	if err != nil || !mailTimestampPattern.MatchString(req.Until.value) {
		badRequest(w, errSnoozeTime)
		return
	}
	info, err := a.snoozeMessageIfVersion(r.Context(), currentUser(r).ID, chi.URLParam(r, "id"), until, req.IfVersion.value)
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
	var expected string
	if r.ContentLength != 0 {
		var req *struct {
			IfVersion mailActionField[string] `json:"ifVersion"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if decodeMailAction(r, &req) != nil || req == nil || !validSnoozeVersion(req.IfVersion) {
			badRequest(w, errors.New("invalid unsnooze request"))
			return
		}
		expected = req.IfVersion.value
	}
	mailboxID, err := a.restoreSnoozeIfVersion(r.Context(), currentUser(r).ID, chi.URLParam(r, "id"), time.Time{}, expected)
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

// Future relative periods apply only to wakeOn. Advance from the end of
// this period to avoid skipping February when today is January 31.
func snoozeWakePeriod(now time.Time, value string) (time.Time, time.Time, error) {
	period := strings.ToLower(strings.TrimSpace(value))
	switch period {
	case "tomorrow":
		return messageCalendarPeriod(now.UTC().AddDate(0, 0, 1), "today")
	case "next-week", "next-month", "next-year":
		current := "this-" + strings.TrimPrefix(period, "next-")
		_, end, err := messageCalendarPeriod(now, current)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		return messageCalendarPeriod(end.Add(time.Nanosecond), current)
	}
	return messageCalendarPeriod(now, period)
}

// day 用 UTC 表示日历日期。按时区的实际偏移区间寻找最早到达该日期的
// 时刻，处理午夜跳时和重复；整天跳过时，与下一天得到相同边界。
func snoozeDayStart(day time.Time, loc *time.Location) time.Time {
	if loc == time.UTC {
		return day
	}
	for cursor := day.Add(-24 * time.Hour); ; {
		local := cursor.In(loc)
		_, offset := local.Zone()
		candidate := day.Add(-time.Duration(offset) * time.Second)
		if candidate.Before(cursor) {
			return cursor
		}
		_, end := local.ZoneBounds()
		if end.IsZero() || !end.After(cursor) || candidate.Before(end) {
			return candidate
		}
		cursor = end.UTC()
	}
}

func snoozeWakeCalendar(now time.Time, value string, loc *time.Location) (time.Time, time.Time, error) {
	year, month, date := now.In(loc).Date()
	today := time.Date(year, month, date, 0, 0, 0, 0, time.UTC)
	start, end, err := snoozeWakePeriod(today, value)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	// 分别解析两个午夜，不能假设一个本地日始终是 24 小时。
	return snoozeDayStart(start, loc), snoozeDayStart(end.Add(time.Nanosecond), loc).Add(-time.Nanosecond), nil
}

// As with received dates, wakeAfter is inclusive and wakeBefore exclusive.
// Explicit offsets let clients express a local day lasting 23 or 25 hours.
func snoozeWakeBound(q url.Values, key string, loc *time.Location) (string, error) {
	if !q.Has(key) {
		return "", nil
	}
	raw := q.Get(key)
	layout := time.DateOnly
	if mailTimestampPattern.MatchString(raw) {
		layout = time.RFC3339Nano
	}
	at, err := time.Parse(layout, raw)
	if err == nil && layout == time.DateOnly {
		at = snoozeDayStart(at, loc)
	}
	if err != nil || at.UTC().Year() < 1 || at.UTC().Year() > 9999 {
		return "", errors.New("invalid " + key + " date or timestamp")
	}
	return at.UTC().Format(messageTimestampLayout), nil
}

func (a *App) handleListSnoozed(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q.Get("cursor")) > 512 {
		badRequest(w, errors.New("invalid snooze query"))
		return
	}
	for _, values := range q {
		if len(values) > 1 {
			badRequest(w, errors.New("duplicate snooze query parameter"))
			return
		}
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
	if q.Has("originalFolderId") {
		folderID := strings.TrimSpace(q.Get("originalFolderId"))
		if !validMessageCursorID(folderID) || len(folderID) > 256 {
			badRequest(w, errors.New("invalid originalFolderId"))
			return
		}
		// The saved ID survives renames and deletion of the source folder.
		where += " AND s.original_folder_id=?"
		args = append(args, folderID)
	}
	// 仅影响提醒日历与无时分秒的提醒边界。显式偏移、收件日期和
	// 游标继续按原有的绝对时间处理。
	loc := time.UTC
	if q.Has("wakeTimeZone") {
		zone := q.Get("wakeTimeZone")
		if zone == "" || zone == "Local" || len(zone) > 128 {
			badRequest(w, errors.New("invalid wakeTimeZone"))
			return
		}
		loc, err = time.LoadLocation(zone)
		if err != nil {
			badRequest(w, errors.New("invalid wakeTimeZone"))
			return
		}
	}
	after, err := snoozeWakeBound(q, "wakeAfter", loc)
	if err != nil {
		badRequest(w, err)
		return
	}
	before, err := snoozeWakeBound(q, "wakeBefore", loc)
	if err != nil {
		badRequest(w, err)
		return
	}
	if before != "" && after >= before {
		badRequest(w, errors.New("wakeAfter must be earlier than wakeBefore"))
		return
	}
	if after != "" {
		where += " AND s.wake_at>=?"
		args = append(args, after)
	}
	if before != "" {
		where += " AND s.wake_at<?"
		args = append(args, before)
	}
	now := a.now()
	if q.Has("wakeOn") {
		start, end, err := snoozeWakeCalendar(now, q.Get("wakeOn"), loc)
		if err != nil || start.Year() < 1 || end.Year() > 9999 {
			badRequest(w, errors.New("invalid wakeOn date"))
			return
		}
		where += " AND s.wake_at BETWEEN ? AND ?"
		args = append(args, start.Format(messageTimestampLayout), end.Format(messageTimestampLayout))
	}
	// activeSnoozes already restricts the result to owned, local mail.
	filters, params, _, err := a.mailListFiltersAt(q, nil, now)
	if err != nil {
		badRequest(w, err)
		return
	}
	where += filters
	args = append(args, params...)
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
	 s.original_folder_id,s.original_folder,s.snoozed_at,s.wake_at,s.version,mb.address,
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
			&item.OriginalFolderID, &item.OriginalFolder, &item.SnoozedAt, &item.Until, &item.Version, &item.MailboxAddress,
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
