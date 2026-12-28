package app

import (
	"encoding/base64"
	"testing"
	"time"
)

func TestMessageCursorRequiresSortableUTC(t *testing.T) {
	for _, raw := range []string{
		`{"receivedAt":"9999-12-31T23:59:59-01:00","id":"a"}`,
		`{"receivedAt":"0000-01-01T00:00:00+01:00","id":"b"}`,
		`{"receivedAt":"2026-01-01T12:00:00+24:00","id":"c"}`,
		`{"receivedAt":"2026-01-01T12:00:00+02:60","id":"d"}`,
		`{"receivedAt":"2026-01-01T12:00:00Z","id":"bad\u0000id"}`,
	} {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(raw))
		if _, _, _, err := parseMessageListCursor(cursor); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if got := encodeMessageListCursor(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), "a"); got != "" {
		t.Error("generated an unparseable cursor")
	}
	for _, raw := range []string{"9999-12-31T23:59:59.999999999Z", "2026-01-01T12:00:00.1+03:30"} {
		want, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			t.Fatal(err)
		}
		cursor := base64.RawURLEncoding.EncodeToString([]byte(`{"receivedAt":"` + raw + `","id":"a"}`))
		if got, id, _, err := parseMessageListCursor(cursor); err != nil || got != messageTimestamp(want) || id != "a" {
			t.Errorf("valid timestamp %q got=%q id=%q err=%v", raw, got, id, err)
		}
	}
}
