package app

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"testing"
	"time"
)

func TestSnoozeRelativeCalendarPagination(t *testing.T) {
	for _, tc := range []struct {
		name, now, later, first, outside, filter string
	}{
		{"tomorrow", "2026-01-05T23:55:00Z", "2026-01-06T00:05:00Z", "2026-01-06T12:00:00Z", "2026-01-07T12:00:00Z", "wakeOn=tomorrow"},
		{"next-week", "2026-01-04T23:55:00Z", "2026-01-05T00:05:00Z", "2026-01-05T12:00:00Z", "2026-01-12T12:00:00Z", "wakeOn=NEXT-WEEK"},
		{"next-month", "2026-01-31T23:55:00Z", "2026-02-01T00:05:00Z", "2026-02-01T12:00:00Z", "2026-03-01T12:00:00Z", "wakeOn=next-month"},
		{"next-year", "2026-12-31T23:55:00Z", "2027-01-01T00:05:00Z", "2027-01-01T12:00:00Z", "2028-01-01T12:00:00Z", "wakeOn=next-year"},
		{"received-today", "2026-01-05T23:55:00Z", "2026-01-06T00:05:00Z", "2026-01-06T12:00:00Z", "2026-01-06T13:00:00Z", "on=today"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, client, mb, inbox := snoozeHTTPFixture(t)
			initial, later := parseTime(tc.now), parseTime(tc.later)
			now := initial
			a.setNow(func() time.Time { return now })
			first := parseTime(tc.first)
			want := make([]string, 0, 3)
			for _, at := range []time.Time{first, first, first.Add(time.Nanosecond)} {
				id := insertPaginationTestMessage(t, a, mb, inbox, initial, true)
				if code := client.do(http.MethodPost, "/api/mail/messages/"+id+"/snooze", map[string]time.Time{"until": at}, nil); code != http.StatusOK {
					t.Fatalf("snooze status=%d", code)
				}
				want = append(want, id)
			}
			sort.Strings(want[:2])
			outside := insertPaginationTestMessage(t, a, mb, inbox, later, true)
			if code := client.do(http.MethodPost, "/api/mail/messages/"+outside+"/snooze", map[string]time.Time{"until": parseTime(tc.outside)}, nil); code != http.StatusOK {
				t.Fatalf("outside snooze status=%d", code)
			}
			query, err := url.ParseQuery(tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			query.Set("mailboxId", mb.ID)
			query.Set("limit", "1")
			query.Set("originalFolderId", inbox)
			query.Set("filter", "starred")
			query.Set("q", "subject:pagination")
			check := func(wantID string, hasNext bool) string {
				t.Helper()
				var page struct {
					Items      []snoozeListItem
					NextCursor string
				}
				code := client.do(http.MethodGet, "/api/mail/snoozed?"+query.Encode(), nil, &page)
				if code != http.StatusOK || len(page.Items) != 1 || page.Items[0].MessageID != wantID || (page.NextCursor != "") != hasNext {
					t.Fatalf("now=%s status=%d page=%+v wantID=%s hasNext=%t", now.Format(time.RFC3339Nano), code, page, wantID, hasNext)
				}
				if inUse := a.db.Stats().InUse; inUse != 0 {
					t.Errorf("connections in use=%d, want 0", inUse)
				}
				return page.NextCursor
			}
			for i, id := range want {
				if i > 0 {
					now = later.Add(time.Duration(i-1) * time.Minute)
				}
				query.Set("cursor", check(id, i < len(want)-1))
			}
			// A fresh query must still resolve relative dates at the current time.
			query.Del("cursor")
			check(outside, false)
		})
	}
}

func TestSnoozePaginationLegacyCursor(t *testing.T) {
	a, client, mb, inbox := snoozeHTTPFixture(t)
	now := time.Date(2026, 1, 5, 12, 0, 0, 123456789, time.UTC)
	a.setNow(func() time.Time { return now })
	until := now.Add(24 * time.Hour)
	want := make([]string, 0, 3)
	for range 3 {
		id := insertPaginationTestMessage(t, a, mb, inbox, now, true)
		if code := client.do(http.MethodPost, "/api/mail/messages/"+id+"/snooze", map[string]time.Time{"until": until}, nil); code != http.StatusOK {
			t.Fatal(code)
		}
		want = append(want, id)
	}
	sort.Strings(want)
	cursor := encodeOpenAPIListCursor(queueTimestamp(until), want[0])
	for i, id := range want[1:] {
		var page struct {
			Items      []snoozeListItem
			NextCursor string
		}
		query := url.Values{"limit": {"1"}, "cursor": {cursor}, "mailboxId": {mb.ID}, "wakeOn": {"tomorrow"}}
		if code := client.do(http.MethodGet, "/api/mail/snoozed?"+query.Encode(), nil, &page); code != http.StatusOK || len(page.Items) != 1 || page.Items[0].MessageID != id || (page.NextCursor != "") != (i == 0) {
			t.Fatalf("page=%d status=%d response=%+v want=%s", i, code, page, id)
		}
		cursor = page.NextCursor
		if cursor != "" {
			// Older servers can still read the unchanged sort and ID fields.
			at, cursorID, err := parseOpenAPIListCursor(cursor)
			if err != nil || at != queueTimestamp(until) || cursorID != id || len(cursor) > 512 {
				t.Fatalf("incompatible cursor: at=%q id=%q bytes=%d err=%v", at, cursorID, len(cursor), err)
			}
		}
		// A legacy cursor gains a reference time for the following pages.
		now = now.Add(24 * time.Hour)
	}
}

func TestSnoozePaginationRejectsInvalidReferenceTime(t *testing.T) {
	_, client, _, _ := snoozeHTTPFixture(t)
	for _, reference := range []any{
		"not-a-time",
		"2026-01-05",
		"2026-01-05T12:00:00.000000000+24:00",
		"2026-01-05T12:00:00.1234567890Z",
		"0000-01-01T12:00:00.000000000Z",
		"10000-01-01T12:00:00.000000000Z",
		42,
	} {
		t.Run(string(mustSnoozeCursorJSON(t, reference)), func(t *testing.T) {
			cursor := base64.RawURLEncoding.EncodeToString(mustSnoozeCursorJSON(t, reference))
			if code := client.do(http.MethodGet, "/api/mail/snoozed?cursor="+cursor, nil, nil); code != http.StatusBadRequest {
				t.Fatalf("status=%d, want 400", code)
			}
		})
	}
}

func mustSnoozeCursorJSON(t *testing.T, reference any) []byte {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"sort":        "2026-01-06T12:00:00.000000000Z",
		"id":          "missing-message",
		"referenceAt": reference,
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}
