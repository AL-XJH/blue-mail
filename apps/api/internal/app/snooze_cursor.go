package app

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type snoozeListCursor struct {
	openAPIListCursor
	ReferenceAt string `json:"referenceAt,omitempty"`
}

func encodeSnoozeListCursor(until, id string, reference time.Time) string {
	payload, _ := json.Marshal(snoozeListCursor{
		openAPIListCursor: openAPIListCursor{Sort: until, ID: id},
		ReferenceAt:       queueTimestamp(reference),
	})
	return base64.RawURLEncoding.EncodeToString(payload)
}

func parseSnoozeListCursor(raw string) (snoozeListCursor, error) {
	var cursor snoozeListCursor
	if raw == "" {
		return cursor, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.Sort == "" || cursor.ID == "" ||
		len(cursor.ID) > 64 || strings.ContainsRune(cursor.ID, 0) || cursor.Sort != queueTimestamp(parseTime(cursor.Sort)) {
		return snoozeListCursor{}, errors.New("invalid cursor")
	}
	// Older cursors have no reference time. Anchor their next page to this
	// request; new cursors keep the same relative calendar across all pages.
	if cursor.ReferenceAt != "" {
		at, err := time.Parse(time.RFC3339Nano, cursor.ReferenceAt)
		if err != nil || at.Year() < 1 || cursor.ReferenceAt != queueTimestamp(at) {
			return snoozeListCursor{}, errors.New("invalid cursor")
		}
	}
	return cursor, nil
}
