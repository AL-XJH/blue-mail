package app

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestMailboxShareAuditCursorAndOwner(t *testing.T) {
	a, admin, mb := newAdminPaginationTest(t)
	owner := seedExpiringShares(t, a, 2)
	// Keep the existing login within its original lifetime.
	now := time.Now().UTC()
	a.setNow(func() time.Time { return now })
	base := now.Truncate(time.Second)
	add := func(id, event string, d time.Duration) {
		t.Helper()
		if _, err := a.db.Exec("INSERT INTO mailbox_share_audit_events(id,share_id,mailbox_id,actor_user_id,actor_email,event,details_json,created_at) VALUES(?,'share-view1',?,'view1','',?,?,?)", id, mb.ID, event, jsonEncode(map[string]string{"id": id}), base.Add(d).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	add("a", "created", 0)
	add("b", "accessed", 100*time.Millisecond)
	add("c", "accessed", 120*time.Millisecond)
	add("d", "accessed", 120*time.Millisecond)
	const path = "/api/me/mailbox-shares/share-view1/audit?"
	get := func(q, want string, status int) string {
		t.Helper()
		var out struct {
			Items      []MailboxShareAuditEvent
			NextCursor string
		}
		got := admin.do("GET", path+q, nil, &out)
		ids := ""
		for _, item := range out.Items {
			if item.ActorEmail != "view1@example.test" || item.Details["id"] != item.ID || item.ShareID != "share-view1" {
				t.Fatal(item.ID)
			}
			ids += item.ID
		}
		if got != status || ids != want || got == 200 && out.Items == nil {
			t.Fatalf("%s got %d %q want %d %q", q, got, ids, status, want)
		}
		return out.NextCursor
	}
	if get("", "dcba", 200) != "" {
		t.Fatal("unexpected cursor")
	}
	get("event=revoked", "", 200)
	next := get("limit=1&event=accessed", "d", 200)
	if next == "" {
		t.Fatal("missing cursor")
	}
	add("x", "accessed", time.Second)
	if get("limit=2&event=accessed&cursor="+next, "cb", 200) != "" {
		t.Fatal("unexpected page")
	}
	for _, q := range []string{"limit=0", "limit=101", "event=typo", "event=left&event=left", "cursor=bad", "cursor=" + next, "event=created&cursor=" + next} {
		get(q, "", 400)
	}
	if code := admin.do("GET", "/api/me/mailbox-shares/share-view2/audit?event=accessed&cursor="+next, nil, nil); code != 400 {
		t.Fatal(code)
	}
	cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, "view1")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", path, nil)
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	a.Router().ServeHTTP(w, req)
	if w.Code != 404 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code)
	}
	if _, err := a.db.Exec("UPDATE mailboxes SET user_id='view2' WHERE user_id=?", owner); err != nil {
		t.Fatal(err)
	}
	get("event=accessed&cursor="+next, "", 404)
}
