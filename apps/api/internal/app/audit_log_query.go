package app

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type adminAuditEntry struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	ActorID   string    `json:"actorId"`
	ActorRole string    `json:"actorRole"`
	Action    string    `json:"action"`
	TargetID  string    `json:"targetId,omitempty"`
	Source    string    `json:"source"`
	ClientRef string    `json:"clientRef"`
	Fields    []string  `json:"fields,omitempty"`
}

type adminAuditPage struct {
	Items      []adminAuditEntry `json:"items"`
	NextCursor string            `json:"nextCursor"`
}

type adminAuditQuery struct {
	where []string
	args  []any
	limit int
}

func parseAdminAuditQuery(raw string) (adminAuditQuery, error) {
	p := adminAuditQuery{limit: 50}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return p, errors.New("invalid audit query")
	}
	filters := map[string]string{"action": "action", "actorId": "actor_id", "targetId": "target_id", "source": "source", "clientRef": "client_ref"}
	for key, values := range q {
		if len(values) != 1 || strings.ContainsRune(values[0], 0) || len(values[0]) > 512 {
			return p, errors.New("invalid or duplicate audit parameter")
		}
		switch key {
		case "limit", "cursor", "from", "to":
		default:
			column, ok := filters[key]
			value := strings.TrimSpace(values[0])
			if !ok || value == "" || len(value) > 64 {
				return p, errors.New("invalid audit filter")
			}
			p.where = append(p.where, column+"=?")
			p.args = append(p.args, value)
		}
	}
	if q.Has("limit") {
		p.limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || p.limit < 1 || p.limit > 100 {
			return p, errors.New("limit must be between 1 and 100")
		}
	}
	from, err := adminAuditTimeParam(q.Get("from"), false)
	if err != nil {
		return p, err
	}
	to, err := adminAuditTimeParam(q.Get("to"), true)
	if err != nil {
		return p, err
	}
	if from != "" && to != "" && parseTime(from).After(parseTime(to)) {
		return p, errors.New("invalid time range")
	}
	if from != "" {
		p.where = append(p.where, "created_at>=?")
		p.args = append(p.args, messageTimestamp(parseTime(from)))
	}
	if to != "" {
		p.where = append(p.where, "created_at<=?")
		p.args = append(p.args, messageTimestamp(parseTime(to)))
	}
	if rawCursor := q.Get("cursor"); rawCursor != "" {
		stamp, id, _, err := parseSendCursorWithLayout(rawCursor, messageTimestampLayout)
		n, convErr := strconv.ParseInt(id, 10, 64)
		if err != nil || convErr != nil || n <= 0 {
			return p, errors.New("invalid cursor")
		}
		p.where = append(p.where, "(created_at,id)<(?,?)")
		p.args = append(p.args, stamp, n)
	}
	return p, nil
}

func (a *App) handleAdminAuditLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, err := parseAdminAuditQuery(r.URL.RawQuery)
	if err != nil {
		badRequest(w, err)
		return
	}
	query := "SELECT id,created_at,actor_id,actor_role,action,target_id,source,client_ref,fields FROM admin_audit_logs"
	if len(p.where) > 0 {
		query += " WHERE " + strings.Join(p.where, " AND ")
	}
	query += " ORDER BY created_at DESC,id DESC LIMIT ?"
	page := adminAuditPage{Items: make([]adminAuditEntry, 0, p.limit+1)}
	err = a.withAdminAuditDB(r.Context(), func(db *sql.DB) error {
		rows, err := db.QueryContext(r.Context(), query, append(p.args, p.limit+1)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var entry adminAuditEntry
			var stamp, fields string
			if err := rows.Scan(&entry.ID, &stamp, &entry.ActorID, &entry.ActorRole, &entry.Action, &entry.TargetID, &entry.Source, &entry.ClientRef, &fields); err != nil {
				return err
			}
			entry.CreatedAt = parseTime(stamp)
			if fields != "" {
				entry.Fields = strings.Split(fields, ",")
			}
			page.Items = append(page.Items, entry)
		}
		return rows.Err()
	})
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load administrator audit log")
		return
	}
	if len(page.Items) > p.limit {
		page.Items = page.Items[:p.limit]
		last := page.Items[p.limit-1]
		page.NextCursor = encodeSendQueueCursor(last.CreatedAt, last.ID)
	}
	respondJSON(w, http.StatusOK, page)
}
