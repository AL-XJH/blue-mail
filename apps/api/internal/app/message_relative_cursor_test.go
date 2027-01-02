package app

import (
	"encoding/base64"
	"net/url"
	"testing"
	"time"
)

func TestMessageCursorReferenceTimeAndLegacyCompatibility(t *testing.T) {
	received := time.Date(2027, 1, 1, 1, 2, 3, 4, time.UTC)
	reference := received.Add(24 * time.Hour).In(time.FixedZone("test", 8*3600))
	encoded := encodeMessageListCursorAt(received, "message", reference)
	cursor, offset, err := parseMessageListCursorPage(encoded)
	if err != nil || offset != 0 || cursor.ReceivedAt != messageTimestamp(received) || cursor.ID != "message" || cursor.ReferenceAt != messageTimestamp(reference) {
		t.Fatalf("reference time did not round trip: %+v offset=%d err=%v", cursor, offset, err)
	}
	legacy, offset, err := parseMessageListCursorPage(encodeMessageListCursor(received, "old"))
	if err != nil || offset != 0 || legacy.ReceivedAt != messageTimestamp(received) || legacy.ReferenceAt != "" {
		t.Fatalf("legacy cursor changed: %+v offset=%d err=%v", legacy, offset, err)
	}
	for _, raw := range []string{"", "0", "30"} {
		cursor, offset, err := parseMessageListCursorPage(raw)
		if err != nil || cursor != (messageListCursor{}) || (raw == "30" && offset != 30) || (raw != "30" && offset != 0) {
			t.Errorf("offset cursor %q: %+v offset=%d err=%v", raw, cursor, offset, err)
		}
	}
	for _, reference := range []string{"not-a-date", "0001-01-01T00:00:00Z", "9999-12-31T23:59:59-01:00", "2027-01-01T12:00:00+24:00", "2027-01-01T12:00:00.1234567890Z"} {
		raw := `{"receivedAt":"2027-01-01T00:00:00Z","id":"message","referenceAt":"` + reference + `"}`
		if _, _, err := parseMessageListCursorPage(base64.RawURLEncoding.EncodeToString([]byte(raw))); err == nil {
			t.Errorf("accepted invalid reference %q", reference)
		}
	}
	for _, reference := range []time.Time{time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if encoded := encodeMessageListCursorAt(received, "message", reference); encoded != "" {
			t.Error("encoded an unrepresentable reference time")
		}
	}
}

func TestRelativeMessageSearchKeepsFirstPageTime(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	start := time.Date(2027, 1, 2, 23, 59, 0, 0, time.UTC)
	now := start
	a.setNow(func() time.Time { return now })
	client := audit118Client(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mailbox.ID, "Inbox", "inbox")
	for _, endpoint := range []string{"messages", "threads"} {
		for _, tc := range []struct {
			name, query string
			receivedAt  time.Time
		}{
			{"today", "q=on:today", start.Add(-time.Hour)},
			{"yesterday structured", "on=yesterday", start.Add(-25 * time.Hour)},
			{"rolling hour", "q=newer_than:1h", start.Add(-time.Hour + 10*time.Second)},
		} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				now = start
				clearMailboxMessagesForTest(t, a, mailbox.ID)
				ids := make([]string, 41)
				for i := range ids {
					ids[len(ids)-1-i] = insertPaginationTestMessage(t, a, mailbox, inbox, tc.receivedAt.Add(time.Duration(i)*time.Second), false)
				}
				base := "/api/mail/" + endpoint + "?mailboxId=" + url.QueryEscape(mailbox.ID) + "&limit=20&" + tc.query
				first := getMailMessagePage(t, client, base)
				assertMailMessageIDs(t, first.Items, ids[:20])
				assertStableMessageCursor(t, first.NextCursor)
				now = start.Add(2 * time.Minute)
				second := getMailMessagePage(t, client, base+"&cursor="+url.QueryEscape(first.NextCursor))
				assertMailMessageIDs(t, second.Items, ids[20:40])
				assertStableMessageCursor(t, second.NextCursor)
				now = start.Add(3 * time.Minute)
				third := getMailMessagePage(t, client, base+"&cursor="+url.QueryEscape(second.NextCursor))
				assertMailMessageIDs(t, third.Items, ids[40:])
				if third.NextCursor != "" {
					t.Error("final page still has a cursor")
				}
				if endpoint == "messages" && (first.TotalCount != 41 || second.TotalCount != 41 || third.TotalCount != 41) {
					t.Errorf("relative search total changed: %d, %d, %d", first.TotalCount, second.TotalCount, third.TotalCount)
				}
				fresh := getMailMessagePage(t, client, base)
				if len(fresh.Items) != 0 || fresh.TotalCount != 0 || fresh.NextCursor != "" {
					t.Error("fresh query did not use the new current time")
				}
			})
		}
	}
}
