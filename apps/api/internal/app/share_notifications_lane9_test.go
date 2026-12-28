package app

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"
	"time"
)

// Two devices submit the same selection while a third reads one notice and
// the owner changes the grant. Only the remaining selected ID can be updated.
func TestLane9ShareRenewalDuringNotificationReads(t *testing.T) {
	a, owner, box := newAdminPaginationTest(t)
	recipient := createTestMailbox(t, owner, box.DomainID, "reviewer", "Reviewer", "Password123!", nil)
	device := func() *testClient { return loginAs(t, owner.server, recipient.Address, "Password123!") }
	viewer := device()
	base := a.now().UTC().Truncate(time.Second)
	advance := func(offset time.Duration) { a.setNow(func() time.Time { return base.Add(offset) }) }
	advance(0)
	const shares = "/api/me/mailbox-shares"
	const notices = "/api/me/notifications"
	var share MailboxShare
	if code := owner.do("POST", shares, map[string]any{
		"mailboxId": box.ID, "sharedWithUserId": recipient.UserID, "scope": "all", "expiresInDays": 7,
	}, &share); code != 201 || share.ExpiresAt == nil {
		t.Fatalf("grant status=%d", code)
	}

	history := func(c *testClient, total, unread int) []UserNotification {
		t.Helper()
		var page struct {
			Items       []UserNotification
			UnreadCount int
		}
		if code := c.do("GET", notices, nil, &page); code != 200 || len(page.Items) != total || page.UnreadCount != unread {
			t.Fatalf("history status=%d total=%d unread=%d want %d/%d", code, len(page.Items), page.UnreadCount, total, unread)
		}
		for _, n := range page.Items {
			if n.ID == "" || n.Data["shareId"] != share.ID || n.Data["mailboxId"] != box.ID {
				t.Fatalf("unexpected notice %s for grant", n.Type)
			}
		}
		return page.Items
	}
	advance(time.Second)
	initial := history(viewer, 2, 2)
	reminder, grant := initial[0], initial[1]
	if reminder.Type != "mailbox_share_expiring" || reminder.Data["expiresAt"] != queueTimestamp(*share.ExpiresAt) || grant.Type != "mailbox_share_created" {
		t.Fatal("missing original reminder or grant")
	}
	ownerReminder := history(owner, 1, 1)[0]
	if ownerReminder.ID == reminder.ID || ownerReminder.Type != reminder.Type {
		t.Fatal("owner and recipient must have independent reminders")
	}

	// Leave the last byte of the JSON unread until both handlers have consumed
	// the prefix. No sleeps or assumptions about which transaction wins.
	selection := map[string][]string{"ids": {grant.ID, reminder.ID}}
	start := func(client *testClient) (*io.PipeWriter, <-chan *httptest.ResponseRecorder) {
		t.Helper()
		r, w := io.Pipe()
		req := httptest.NewRequest("POST", notices+"/read", r)
		req.AddCookie(client.cookie)
		req.Header.Set("Content-Type", "application/json")
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			defer close(done)
			defer r.Close()
			result := httptest.NewRecorder()
			owner.server.Config.Handler.ServeHTTP(result, req)
			done <- result
		}()
		t.Cleanup(func() { w.Close(); <-done })
		body := jsonEncode(selection)
		if _, err := io.WriteString(w, body[:len(body)-1]); err != nil {
			t.Fatal(err)
		}
		return w, done
	}
	first, left := start(device())
	second, right := start(device())
	advance(2 * time.Second)
	if code := viewer.do("POST", notices+"/"+reminder.ID+"/read", nil, nil); code != 200 {
		t.Fatal(code)
	}
	advance(3 * time.Second)
	path := shares + "/" + share.ID
	var renewed MailboxShare
	payload := map[string]any{"scope": "all", "version": share.Version, "expiresInDays": 7}
	if code := owner.do("POST", path, payload, &renewed); code != 200 || renewed.ExpiresAt == nil || !renewed.ExpiresAt.After(*share.ExpiresAt) {
		t.Fatalf("renew status=%d", code)
	}
	if code := owner.do("POST", path, payload, nil); code != 409 {
		t.Fatalf("stale renewal status=%d", code)
	}
	advance(4 * time.Second)
	next := history(viewer, 4, 3)[0]
	if next.ID == reminder.ID || next.Type != reminder.Type || next.Data["expiresAt"] != queueTimestamp(*renewed.ExpiresAt) {
		t.Fatal("renewal lost its own reminder")
	}
	history(owner, 2, 2)
	advance(5 * time.Second)
	if code := owner.do("DELETE", path, nil, nil); code != 200 {
		t.Fatalf("revoke status=%d", code)
	}
	advance(6 * time.Second)
	for _, w := range []*io.PipeWriter{first, second} {
		if _, err := io.WriteString(w, "}"); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	type receipt struct {
		OK                   bool
		Updated, UnreadCount int
	}
	updated := 0
	for _, done := range []<-chan *httptest.ResponseRecorder{left, right} {
		w := <-done
		var got receipt
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || !got.OK || got.UnreadCount != 3 || got.Updated < 0 || got.Updated > 1 {
			t.Fatalf("read status=%d receipt=%+v err=%v", w.Code, got, err)
		}
		updated += got.Updated
	}
	if updated != 1 {
		t.Fatalf("overlapping selections changed %d notices", updated)
	}
	advance(7 * time.Second)
	var retry receipt
	if code := viewer.do("POST", notices+"/read", selection, &retry); code != 200 || !retry.OK || retry.Updated != 0 || retry.UnreadCount != 3 {
		t.Fatalf("retry status=%d receipt=%+v", code, retry)
	}
	all := history(viewer, 5, 3)
	if all[0].Type != "mailbox_share_revoked" || all[1].ID != next.ID || all[2].Type != "mailbox_share_updated" {
		t.Fatal("lost grant changes after delayed reads")
	}
	for _, n := range all[:3] {
		if n.ReadAt != nil {
			t.Fatalf("new %s was acknowledged", n.Type)
		}
	}
	for i, want := range []struct {
		id string
		at time.Duration
	}{{reminder.ID, 2 * time.Second}, {grant.ID, 6 * time.Second}} {
		n := all[i+3]
		if n.ID != want.id || n.ReadAt == nil || !n.ReadAt.Equal(base.Add(want.at)) {
			t.Fatalf("%s first read=%v want=%v", n.Type, n.ReadAt, base.Add(want.at))
		}
	}
	history(owner, 2, 2)
}
