package app

import (
	"net/http"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"
)

type backupScheduleSummary struct {
	AsOf          time.Time  `json:"asOf"`
	EnabledCount  int        `json:"enabledCount"`
	DisabledCount int        `json:"disabledCount"`
	DueCount      int        `json:"dueCount"`
	ErrorCount    int        `json:"errorCount"`
	OldestDueAt   *time.Time `json:"oldestDueAt,omitempty"`
	NextRunAt     *time.Time `json:"nextRunAt,omitempty"`
}

func summarizeBackupSchedules(items []backupScheduleView, now time.Time) backupScheduleSummary {
	s := backupScheduleSummary{AsOf: now.UTC()}
	for _, item := range items {
		// Configuration changes can disable a schedule and leave an error.
		if item.LastErrorCode != "" {
			s.ErrorCount++
		}
		if !item.Enabled {
			s.DisabledCount++
			continue
		}
		s.EnabledCount++
		run := item.NextRunAt
		if run == nil {
			continue
		}
		// Match the scheduler's inclusive due check. Keep the next future
		// occurrence visible even while older work is waiting for a queue slot.
		if !run.After(now) {
			s.DueCount++
			if s.OldestDueAt == nil || run.Before(*s.OldestDueAt) {
				s.OldestDueAt = run
			}
		} else if s.NextRunAt == nil || run.Before(*s.NextRunAt) {
			s.NextRunAt = run
		}
	}
	return s
}

func (a *App) handleBackupSchedules(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q, err := url.ParseQuery(r.URL.RawQuery)
	includeSummary := q.Get("includeSummary") == "true"
	if err != nil || len(q["includeSummary"]) > 1 || (q.Has("includeSummary") && !includeSummary && q.Get("includeSummary") != "false") {
		a.backupError(w, errBackupInvalid)
		return
	}
	state, raw, err := a.loadBackupSchedules(r.Context())
	if err != nil {
		a.backupError(w, err)
		return
	}
	items := []backupScheduleView{}
	for _, p := range state.Items {
		items = append(items, backupScheduleView{DestinationID: p.DestinationID, Enabled: p.Enabled, Time: p.Time, Timezone: p.Timezone,
			Period: backupSchedulePeriod(p), Minute: p.Minute, Weekdays: p.Weekdays, DayOfMonth: p.DayOfMonth, Interval: p.Interval, Unit: p.Unit,
			NextRunAt: p.NextRunAt, LastJobID: p.LastJobID, LastErrorCode: p.LastErrorCode})
	}
	out := map[string]any{"revision": backupRevision(raw), "items": items}
	if includeSummary {
		out["summary"] = summarizeBackupSchedules(items, a.now())
	}
	respondJSON(w, http.StatusOK, out)
}

func (a *App) handleSaveBackupSchedule(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req backupScheduleRequest
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	if err := a.saveBackupSchedule(r.Context(), chi.URLParam(r, "id"), req); err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// A disabled draft can still preview its calendar. No job is scheduled and
// preview never persists the server-selected anchor for a new interval.
func (a *App) handlePreviewBackupSchedule(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req backupScheduleRequest
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	change, err := a.prepareBackupSchedule(r.Context(), chi.URLParam(r, "id"), req)
	if err != nil {
		a.backupError(w, err)
		return
	}
	plan := change.plan
	_, loc, err := parseBackupSchedule(plan.Time, plan.Timezone)
	if err != nil {
		a.backupError(w, err)
		return
	}
	type occurrence struct {
		RunAt     time.Time `json:"runAt"`
		LocalTime string    `json:"localTime"`
	}
	items := make([]occurrence, 0, 5)
	after := a.now()
	for len(items) < 5 {
		var next time.Time
		// A saved plan may have a pending occurrence. Preview only future dates.
		if len(items) == 0 && plan.NextRunAt != nil && plan.NextRunAt.After(after) {
			next = *plan.NextRunAt
		} else {
			next, err = nextBackupSchedulePeriod(after, plan)
			if err != nil {
				a.backupError(w, err)
				return
			}
		}
		items = append(items, occurrence{RunAt: next.UTC(), LocalTime: next.In(loc).Format(time.RFC3339Nano)})
		after = next
	}
	respondJSON(w, http.StatusOK, map[string]any{"enabled": plan.Enabled, "timezone": plan.Timezone, "period": backupSchedulePeriod(plan), "items": items})
}
