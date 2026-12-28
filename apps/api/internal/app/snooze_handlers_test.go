package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"
)

func snoozeHTTPFixture(t *testing.T) (*App, *testClient, *Mailbox, string) {
	t.Helper()
	a := newTestApp(t)
	stopTestWorkers(a)
	server := httptest.NewServer(a.Router())
	t.Cleanup(server.Close)
	admin := loginAs(t, server, "admin@blue-mail.local", "ChangeMe123!")
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	return a, admin, mb, inbox
}

func TestSnoozeAPI(t *testing.T) {
	a, admin, mb, inbox := snoozeHTTPFixture(t)
	now := a.now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	until := now.Add(time.Hour)
	ids := []string{}
	for _, at := range []time.Time{until.Add(time.Nanosecond), until, until} {
		id := insertPaginationTestMessage(t, a, mb, inbox, now, true)
		var response struct {
			OK                                                         bool
			MessageID, OriginalFolder, OriginalFolderID, Folder, Until string
		}
		body := map[string]string{"until": at.In(time.FixedZone("UTC+8", 8*3600)).Format(time.RFC3339Nano)}
		if code := admin.do("POST", "/api/mail/messages/"+id+"/snooze", body, &response); code != 200 || !response.OK || response.MessageID != id || response.OriginalFolder != "Inbox" || response.OriginalFolderID != inbox || response.Folder != "Snoozed" || response.Until != queueTimestamp(at) {
			t.Fatalf("code=%d response=%+v", code, response)
		}
		ids = append(ids, id)
	}
	sort.Strings(ids[1:])
	ordered := []string{ids[1], ids[2], ids[0]}
	type page struct {
		Items      []snoozeListItem
		NextCursor string
	}
	cursor := ""
	for i, want := range ordered {
		var p page
		path := "/api/mail/snoozed?mailboxId=" + mb.ID + "&limit=1&cursor=" + cursor
		if code := admin.do("GET", path, nil, &p); code != 200 || len(p.Items) != 1 || p.Items[0].MessageID != want || !p.Items[0].IsStarred || p.Items[0].Subject != "pagination test" || p.Items[0].MailboxAddress != mb.Address || (p.NextCursor == "") != (i == len(ordered)-1) {
			t.Fatalf("page %d code=%d result=%+v", i, code, p)
		}
		cursor = p.NextCursor
	}
	path := "/api/mail/messages/" + ordered[0]
	if code := admin.do("POST", path+"/snooze", map[string]time.Time{"until": now.Add(2 * time.Hour)}, nil); code != 200 {
		t.Fatal(code)
	}
	var all page
	if code := admin.do("GET", "/api/mail/snoozed", nil, &all); code != 200 || len(all.Items) != 3 || all.Items[2].MessageID != ordered[0] || all.Items[2].OriginalFolderID != inbox {
		t.Fatalf("rescheduled code=%d page=%+v", code, all)
	}
	for i, body := range []any{nil, struct{}{}} {
		var result struct{ OK, Restored bool }
		if code := admin.do("POST", path+"/unsnooze", body, &result); code != 200 || !result.OK || result.Restored != (i == 0) {
			t.Fatalf("unsnooze %d code=%d result=%+v", i, code, result)
		}
	}
	checkSnoozeCount(t, a, 2)
	if messageFolderID(t, a, ordered[0]) != inbox {
		t.Fatal("unsnooze did not restore inbox")
	}
	if code := admin.do("POST", "/api/mail/messages/"+ordered[1]+"/move", map[string]string{"folder": "Archive"}, nil); code != 200 {
		t.Fatal(code)
	}
	var left page
	if code := admin.do("GET", "/api/mail/snoozed", nil, &left); code != 200 || len(left.Items) != 1 || left.Items[0].MessageID != ordered[2] {
		t.Fatalf("list after manual move: %d %+v", code, left)
	}
	now = now.Add(3 * time.Hour)
	if err := a.processDueSnoozes(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkSnoozeCount(t, a, 0)
	var notifications struct{ Items []UserNotification }
	if code := admin.do("GET", "/api/me/notifications", nil, &notifications); code != 200 || len(notifications.Items) != 1 || notifications.Items[0].Data["messageId"] != ordered[2] {
		t.Fatalf("notifications code=%d result=%+v", code, notifications)
	}
	var empty page
	if code := admin.do("GET", "/api/mail/snoozed", nil, &empty); code != 200 || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatalf("code=%d result=%+v", code, empty)
	}
}

func TestSnoozeAPIRejectsInvalidRequests(t *testing.T) {
	a, admin, mb, inbox := snoozeHTTPFixture(t)
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	path := "/api/mail/messages/" + id
	for _, raw := range []string{
		"", "{}", "null", `{"until":null}`, `{"until":123}`, `{"until":"2000-01-01T00:00:00Z"}`,
		`{"until":"2099-01-01"}`, `{"until":"2099-01-01T00:00:00"}`, `{"until":"2099-01-01T00:00:00+24:00"}`,
		`{"until":"2099-01-01T00:00:00Z","until":"2100-01-01T00:00:00Z"}`,
		`{"until":"2099-01-01T00:00:00Z","folder":"Trash"}`, `{"until":"2099-01-01T00:00:00Z"} {}`,
	} {
		req := httptest.NewRequest("POST", path+"/snooze", strings.NewReader(raw))
		req.AddCookie(admin.cookie)
		w := httptest.NewRecorder()
		a.Router().ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("body %q returned %d %s", raw, w.Code, w.Body.String())
		}
	}
	for _, query := range []string{"limit=0", "limit=101", "limit=1&limit=2", "cursor=nonsense", "cursor=" + encodeOpenAPIListCursor("broken", id), "mailboxId=", "mailboxId=x&mailboxId=y"} {
		if code := admin.do("GET", "/api/mail/snoozed?"+query, nil, nil); code != 400 {
			t.Errorf("query %q returned %d", query, code)
		}
	}
	checkSnoozeCount(t, a, 0)
	if messageFolderID(t, a, id) != inbox {
		t.Fatal("invalid requests moved the message")
	}
	if code := admin.do("POST", path+"/snooze", map[string]time.Time{"until": a.now().Add(time.Hour)}, nil); code != 200 {
		t.Fatal(code)
	}
	for _, raw := range []string{`null`, `{"extra":true}`} {
		if code := admin.do("POST", path+"/unsnooze", json.RawMessage(raw), nil); code != 400 {
			t.Fatal(code)
		}
	}
	checkSnoozeCount(t, a, 1)
}

func TestSnoozeAPIAuthorization(t *testing.T) {
	a, admin, mb, inbox := snoozeHTTPFixture(t)
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	path := "/api/mail/messages/" + id
	body := map[string]time.Time{"until": a.now().Add(time.Hour)}
	guest := &testClient{t: t, server: admin.server}
	if code := guest.do("GET", "/api/mail/snoozed", nil, nil); code != 401 {
		t.Fatal(code)
	}
	if code := guest.do("POST", path+"/snooze", body, nil); code != 401 {
		t.Fatal(code)
	}
	readerGroup := createPermissionGroupAsAdmin(t, admin, "Read only", []string{PermissionMailAccess, PermissionMailRead})
	createUserWithGroups(t, admin, "reader@blue-mail.local", []string{readerGroup})
	reader := loginAs(t, admin.server, "reader@blue-mail.local", "Password123!")
	if code := reader.do("POST", path+"/snooze", body, nil); code != 403 {
		t.Fatalf("reader snooze status=%d", code)
	}
	if code := reader.do("POST", path+"/unsnooze", nil, nil); code != 403 {
		t.Fatalf("reader unsnooze status=%d", code)
	}
	other := createTestMailbox(t, admin, mb.DomainID, "recipient", "Recipient", "Password123!", nil)
	shared := loginAs(t, admin.server, other.Address, "Password123!")
	if code := admin.do("POST", "/api/me/mailbox-shares", map[string]any{"mailboxId": mb.ID, "sharedWithUserId": other.UserID, "scope": "all", "expiresInDays": 0}, nil); code != 201 {
		t.Fatalf("share status=%d", code)
	}
	if code := shared.do("GET", path, nil, nil); code != 200 {
		t.Fatalf("shared read status=%d", code)
	}
	if code := shared.do("POST", path+"/snooze", body, nil); code != 404 {
		t.Fatalf("shared snooze status=%d", code)
	}
	if code := admin.do("POST", path+"/snooze", body, nil); code != 200 {
		t.Fatal(code)
	}
	if code := shared.do("POST", path+"/unsnooze", nil, nil); code != 404 {
		t.Fatalf("shared unsnooze status=%d", code)
	}
	var p struct{ Items []snoozeListItem }
	if code := shared.do("GET", "/api/mail/snoozed", nil, &p); code != 200 || len(p.Items) != 0 {
		t.Fatalf("shared list status=%d page=%+v", code, p)
	}
	if code := shared.do("GET", "/api/mail/snoozed?mailboxId="+mb.ID, nil, nil); code != 404 {
		t.Fatal(code)
	}
	checkSnoozeCount(t, a, 1)
	if _, err := a.db.Exec("UPDATE mailboxes SET user_id=? WHERE id=?", other.UserID, mb.ID); err != nil {
		t.Fatal(err)
	}
	for _, client := range []*testClient{admin, shared} {
		if code := client.do("GET", "/api/mail/snoozed", nil, &p); code != 200 || len(p.Items) != 0 {
			t.Fatalf("list after transfer: %d %+v", code, p)
		}
	}
	after := a.now().Add(2 * time.Hour)
	a.setNow(func() time.Time { return after })
	if err := a.processDueSnoozes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if messageFolderID(t, a, id) == inbox {
		t.Fatal("old owner's reminder moved mail after transfer")
	}
	checkSnoozeCount(t, a, 0)
}
