package app

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOpenAPIReceivedMessageFilters(t *testing.T) {
	a, _, mb := benchSeed(t, 6)
	stopTestWorkers(a)
	if _, err := a.db.Exec("DELETE FROM messages WHERE mailbox_id=? AND id NOT LIKE 'bench-msg-%'", mb); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, fixture := range []struct {
		id, stamp               string
		read, starred, attached int
	}{
		{"bench-msg-0", messageTimestamp(base), 1, 1, 1},
		{"bench-msg-1", messageTimestamp(base.Add(time.Nanosecond)), 0, 1, 1},
		{"bench-msg-2", messageTimestamp(base.Add(time.Nanosecond)), 0, 1, 1},
		{"bench-msg-3", messageTimestamp(base.Add(time.Nanosecond)), 0, 0, 1},
		{"bench-msg-4", messageTimestamp(base.Add(2 * time.Nanosecond)), 0, 1, 1},
		{"bench-msg-5", "", 0, 1, 0},
	} {
		if _, err := a.db.Exec("UPDATE messages SET received_at=?,is_read=?,is_starred=?,has_attachments=? WHERE id=?", fixture.stamp, fixture.read, fixture.starred, fixture.attached, fixture.id); err != nil {
			t.Fatal(err)
		}
	}
	owner := benchUser(t, a)
	reads := countMailQueries(t, a)
	page := func(actor *User, params string, status int, n int64, want ...string) string {
		t.Helper()
		reads.Store(0)
		w := httptest.NewRecorder()
		req := withChiParam(benchHandlerReq(t, actor, "/api/open/v1/mailboxes/"+mb+"/messages?"+params), "id", mb)
		a.handleOpenAPIMailboxMessages(w, req)
		if w.Code != status || reads.Load() != n {
			t.Fatalf("%s: status=%d reads=%d, want %d and %d", params, w.Code, reads.Load(), status, n)
		}
		if status != 200 {
			return ""
		}
		var out struct {
			Items      []MailMessage
			NextCursor string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(out.Items))
		for _, msg := range out.Items {
			ids = append(ids, msg.ID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("%s: ids=%v want %v", params, ids, want)
		}
		return out.NextCursor
	}
	bounds := "&receivedFrom=" + url.QueryEscape("2026-01-01T08:00:00.000000001+08:00") + "&receivedBefore=2026-01-01T00:00:00.000000002Z"
	filtered := "folder=all&isRead=false&isStarred=true&hasAttachments=true" + bounds
	next := page(owner, filtered+"&limit=1", 200, 2, "bench-msg-2")
	if next == "" {
		t.Fatal("missing cursor")
	}
	if last := page(owner, filtered+"&limit=1&cursor="+next, 200, 2, "bench-msg-1"); last != "" {
		t.Fatal("unexpected next page")
	}
	page(owner, filtered+"&q=subject+2", 200, 2, "bench-msg-2")
	page(owner, "folder=all&hasAttachments=false", 200, 2, "bench-msg-5")
	page(owner, "folder=all&receivedBefore=2026-01-01T00:00:00.000000001Z", 200, 2, "bench-msg-0")
	page(&User{ID: "other"}, filtered, 404, 1)
	for _, params := range []string{"isRead=1", "isStarred=true&isStarred=false", "hasAttachments=%zz", "receivedFrom=invalid",
		"receivedBefore=2026-01-01T00:00:00Z&receivedBefore=2026-01-02T00:00:00Z", "receivedFrom=2026-01-02T00:00:00Z&receivedBefore=2026-01-01T00:00:00Z",
		"receivedFrom=" + url.QueryEscape("0000-01-01T00:00:00+01:00")} {
		page(owner, "folder=Missing&"+params, 400, 1)
	}
}

func TestOpenAPIReceivedMessageRangeIndex(t *testing.T) {
	a, _, mb := benchSeed(t, 500)
	stopTestWorkers(a)
	user := benchUser(t, a)
	filters, args, err := openAPIMessageFilters(url.Values{
		"receivedFrom": {"2026-01-01T00:00:00.000000001Z"}, "receivedBefore": {"2026-01-01T00:00:00.000000010Z"},
	})
	if err != nil {
		t.Fatal(err)
	}
	query := "SELECT m.id,f.name" + openAPIMessageFrom + filters + " ORDER BY m.received_at DESC,m.id DESC LIMIT ?"
	bind := append([]any{mb, mb, user.ID}, args...)
	plan := adminDeliveryQueuePlan(t, a, query, append(bind, 31)...)
	if !strings.Contains(plan, "idx_messages_mailbox_received_id") || !strings.Contains(plan, "received_at>? AND received_at<?") || strings.Contains(plan, "TEMP B-TREE") {
		t.Fatal(plan)
	}
}
