package app

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

const maxMessageListCursorLength = 512

type messageListCursor struct {
	ReceivedAt string `json:"receivedAt"`
	ID         string `json:"id"`
}

func encodeMessageListCursor(receivedAt time.Time, id string) string {
	timestamp := messageTimestamp(receivedAt)
	if timestamp == "" || id == "" {
		return ""
	}
	payload, err := json.Marshal(messageListCursor{ReceivedAt: timestamp, ID: id})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(payload)
}

func parseMessageListCursor(raw string) (receivedAt, id string, offset int, err error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > maxMessageListCursorLength {
		return "", "", 0, errors.New("invalid cursor")
	}
	if raw == "" {
		return "", "", 0, nil
	}
	if n, convErr := strconv.Atoi(raw); convErr == nil {
		if n < 0 {
			return "", "", 0, errors.New("invalid cursor")
		}
		return "", "", n, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return "", "", 0, errors.New("invalid cursor")
	}
	var cursor messageListCursor
	if err := json.Unmarshal(data, &cursor); err != nil || cursor.ReceivedAt == "" || cursor.ID == "" {
		return "", "", 0, errors.New("invalid cursor")
	}
	parsed, err := time.Parse(time.RFC3339Nano, cursor.ReceivedAt)
	if err != nil || parsed.IsZero() {
		return "", "", 0, errors.New("invalid cursor")
	}
	// 游标可能来自旧版本（变宽小数）或带时区偏移，直接拿去和按 UTC 定宽存的列
	// 做字典序比较会错页；这里统一重排成定宽 UTC。
	return messageTimestamp(parsed), cursor.ID, 0, nil
}
