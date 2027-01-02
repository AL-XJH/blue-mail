package app

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxMessageListCursorLength = 512

// time.Parse alone also accepts offsets such as +24:00 and silently
// truncates sub-nanosecond fractions.
var mailTimestampPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

// UTC conversion can push an otherwise four-digit year outside both the
// sortable database format and the range accepted by time.MarshalJSON.
func mailTimeInRange(t time.Time) bool {
	year := t.UTC().Year()
	return year >= 0 && year <= 9999
}

func validMessageCursorID(id string) bool {
	return id != "" && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

type messageListCursor struct {
	ReceivedAt  string `json:"receivedAt"`
	ID          string `json:"id"`
	ReferenceAt string `json:"referenceAt,omitempty"`
}

func encodeMessageListCursor(receivedAt time.Time, id string) string {
	return encodeMessageListCursorAt(receivedAt, id, time.Time{})
}

func encodeMessageListCursorAt(receivedAt time.Time, id string, reference time.Time) string {
	timestamp := messageTimestamp(receivedAt)
	if timestamp == "" || !mailTimeInRange(receivedAt) || !validMessageCursorID(id) {
		return ""
	}
	cursor := messageListCursor{ReceivedAt: timestamp, ID: id}
	if !reference.IsZero() {
		if !mailTimeInRange(reference) || reference.UTC().Year() < 1 {
			return ""
		}
		cursor.ReferenceAt = messageTimestamp(reference)
	}
	payload, err := json.Marshal(cursor)
	if err != nil || base64.RawURLEncoding.EncodedLen(len(payload)) > maxMessageListCursorLength {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(payload)
}

func parseMessageListCursor(raw string) (receivedAt, id string, offset int, err error) {
	cursor, offset, err := parseMessageListCursorPage(raw)
	return cursor.ReceivedAt, cursor.ID, offset, err
}

func parseMessageListCursorPage(raw string) (messageListCursor, int, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > maxMessageListCursorLength {
		return messageListCursor{}, 0, errors.New("invalid cursor")
	}
	if raw == "" {
		return messageListCursor{}, 0, nil
	}
	if n, convErr := strconv.Atoi(raw); convErr == nil {
		if n < 0 {
			return messageListCursor{}, 0, errors.New("invalid cursor")
		}
		return messageListCursor{}, n, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return messageListCursor{}, 0, errors.New("invalid cursor")
	}
	var cursor messageListCursor
	if !utf8.Valid(data) || json.Unmarshal(data, &cursor) != nil || !mailTimestampPattern.MatchString(cursor.ReceivedAt) || !validMessageCursorID(cursor.ID) {
		return messageListCursor{}, 0, errors.New("invalid cursor")
	}
	parsed, err := time.Parse(time.RFC3339Nano, cursor.ReceivedAt)
	if err != nil || parsed.IsZero() || !mailTimeInRange(parsed) {
		return messageListCursor{}, 0, errors.New("invalid cursor")
	}
	if cursor.ReferenceAt != "" {
		reference, err := time.Parse(time.RFC3339Nano, cursor.ReferenceAt)
		if err != nil || !mailTimestampPattern.MatchString(cursor.ReferenceAt) || reference.IsZero() || reference.UTC().Year() < 1 || !mailTimeInRange(reference) {
			return messageListCursor{}, 0, errors.New("invalid cursor")
		}
		cursor.ReferenceAt = messageTimestamp(reference)
	}
	// 游标可能来自旧版本（变宽小数）或带时区偏移，直接拿去和按 UTC 定宽存的列
	// 做字典序比较会错页；这里统一重排成定宽 UTC。
	cursor.ReceivedAt = messageTimestamp(parsed)
	return cursor, 0, nil
}
