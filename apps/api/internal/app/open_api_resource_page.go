package app

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

type openAPIResourceCursor struct {
	openAPIListCursor
	Filter string `json:"filter,omitempty"`
}

// The admin UI and Open API share search predicates, but only the former
// uses offsets. Bind filtered cursors to the resource and normalized filters.
type openAPIResourcePage struct {
	filters   adminListParams
	limit     int
	filterKey string
	after     openAPIListCursor
}

func parseOpenAPIResourcePage(r *http.Request, resource string, fields ...string) (openAPIResourcePage, error) {
	var page openAPIResourcePage
	p, err := parseAdminListFilters(r, append(fields, "cursor", "limit")...)
	if err != nil {
		return page, err
	}
	page.filters = p
	page.limit = parseOpenAPILimit(r, 50, 100)
	key := []string{resource, p.like}
	filtered := p.like != ""
	for _, field := range fields {
		value := p.values.Get(field)
		if len(value) > 254 {
			return page, errors.New("invalid filter value")
		}
		key = append(key, field, value)
		filtered = filtered || value != ""
	}
	if filtered {
		page.filterKey = hashToken(jsonEncode(key))
	}
	return page.withCursor(strings.TrimSpace(p.values.Get("cursor")))
}

func (page openAPIResourcePage) withCursor(raw string) (openAPIResourcePage, error) {
	if raw == "" {
		return page, nil
	}
	var cursor openAPIResourceCursor
	if len(raw) > 4096 {
		return page, errors.New("invalid cursor")
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(data, &cursor) != nil ||
		cursor.Sort == "" || cursor.ID == "" || strings.ContainsRune(cursor.Sort, 0) || strings.ContainsRune(cursor.ID, 0) ||
		cursor.Filter != page.filterKey {
		return page, errors.New("invalid cursor or filters changed")
	}
	page.after = cursor.openAPIListCursor
	return page, nil
}

// Both column names are constants supplied by the handler.
func (p openAPIResourcePage) sql(query string, args []any, sortColumn, idColumn string) (string, []any) {
	columns := sortColumn + "," + idColumn
	if p.after.ID != "" {
		query += " AND (" + columns + ") > (?,?)"
		args = append(args, p.after.Sort, p.after.ID)
	}
	return query + " ORDER BY " + columns + " LIMIT ?", append(args, p.limit+1)
}

func (p openAPIResourcePage) nextCursor(sortValue, id string) string {
	cursor := openAPIResourceCursor{openAPIListCursor: openAPIListCursor{Sort: sortValue, ID: id}, Filter: p.filterKey}
	data, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(data)
}
