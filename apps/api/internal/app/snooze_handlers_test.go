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

func TestSnoozeSearchAndWakeCalendar(t *testing.T) {
	a, client, mb, inbox := snoozeHTTPFixture(t)
	// Sunday UTC, already Monday in the local zone. Tomorrow starts a new month and year.
	now := time.Date(2024, 1, 1, 6, 0, 0, 0, time.FixedZone("local", 8*3600))
	a.setNow(func() time.Time { return now })
	midnight := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	var ids []string
	for i, at := range []time.Time{midnight.Add(-time.Nanosecond), midnight, midnight.Add(time.Hour), midnight.Add(2 * time.Hour), midnight.AddDate(0, 0, 7)} {
		subject := "Renew invoice"
		if i == 2 {
			subject = "Ignore reminder"
		}
		id := insertSearchProbeMessage(t, a, mb.ID, inbox, "<"+newID("wake")+"@example.test>", subject, nil, nil)
		if code := client.do("POST", "/api/mail/messages/"+id+"/snooze", map[string]time.Time{"until": at}, nil); code != 200 {
			t.Fatal(code)
		}
		ids = append(ids, id)
	}
	base := "/api/mail/snoozed?"
	check := func(query string, want ...string) string {
		t.Helper()
		var page struct {
			Items      []snoozeListItem
			NextCursor string
		}
		if code := client.do("GET", base+query, nil, &page); code != 200 || len(page.Items) != len(want) {
			t.Fatalf("%s status=%d items=%d want=%d", query, code, len(page.Items), len(want))
		}
		for i, item := range page.Items {
			if item.MessageID != want[i] {
				t.Fatalf("%s item %d got %s want %s", query, i, item.MessageID, want[i])
			}
		}
		return page.NextCursor
	}
	check("wakeOn=today", ids[0])
	check("wakeOn=NEXT-WEEK&filter=unread", ids[1:4]...)
	check("wakeOn=next-month&on=2023-12-31", ids[1:]...)
	check("wakeOn=next-year&subject=ignore", ids[2])
	check("wakeOn=2024-01-01&q=subject:renew+-from:other", ids[1], ids[3])
	check("wakeOn=2024-01-01&filter=starred")
	query := "mailboxId=" + mb.ID + "&wakeOn=tomorrow&q=invoice&limit=1"
	cursor := check(query, ids[1])
	if cursor == "" {
		t.Fatal("no cursor")
	}
	if check(query+"&cursor="+cursor, ids[3]) != "" {
		t.Fatal("unexpected next page")
	}
	for _, bad := range []string{"wakeOn=2024-02-30", "wakeOn=", "wakeOn=today&wakeOn=tomorrow", "q=%00", "q=x&q=y", "on=tomorrow", "mime=invalid"} {
		if code := client.do("GET", base+bad, nil, nil); code != 400 {
			t.Errorf("%s status=%d", bad, code)
		}
	}
	if code := client.do("POST", "/api/mail/messages/"+ids[1]+"/unsnooze", nil, nil); code != 200 {
		t.Fatal(code)
	}
	check(query, ids[3])
}

func TestSnoozeWakeRangeAndOriginalFolder(t *testing.T) {
	a, client, mb, inbox := snoozeHTTPFixture(t)
	now := time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	project := reconcileTestFolder(t, a, mb.ID, "Project", "")
	start := time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC)
	end := start.Add(23 * time.Hour)
	add := func(folder string, at time.Time) string {
		t.Helper()
		id := insertPaginationTestMessage(t, a, mb, folder, now, true)
		if code := client.do("POST", "/api/mail/messages/"+id+"/snooze", map[string]time.Time{"until": at}, nil); code != 200 {
			t.Fatal(code)
		}
		return id
	}
	early := add(project, start.Add(-time.Nanosecond))
	first := add(project, start)
	inboxID := add(inbox, start.Add(time.Hour))
	last := add(project, end.Add(-time.Nanosecond))
	late := add(project, end)
	if _, err := a.db.Exec("UPDATE folders SET name='Renamed' WHERE id=?", project); err != nil {
		t.Fatal(err)
	}
	check := func(query string, want ...string) string {
		t.Helper()
		var page struct {
			Items      []snoozeListItem
			NextCursor string
		}
		if code := client.do("GET", "/api/mail/snoozed?"+query, nil, &page); code != 200 || len(page.Items) != len(want) {
			t.Fatalf("%s status=%d got=%d want=%d", query, code, len(page.Items), len(want))
		}
		for i, item := range page.Items {
			if item.MessageID != want[i] {
				t.Fatalf("%s wrong reminder at %d", query, i)
			}
		}
		return page.NextCursor
	}
	bounds := "wakeAfter=2026-03-08T00:00:00-05:00&wakeBefore=2026-03-09T00:00:00-04:00"
	check(bounds, first, inboxID, last)
	check(bounds+"&wakeOn=2026-03-09", last)
	check("wakeBefore=2026-03-08T13:00:00%2B08:00", early)
	check("wakeAfter=2026-03-09", last, late)
	check("wakeAfter=2026-03-09T03:59:59.999999999Z&wakeBefore=2026-03-09T04:00:00Z", last)
	query := bounds + "&originalFolderId=" + project + "&limit=1&filter=starred&q=subject:pagination"
	cursor := check(query, first)
	if cursor == "" || check(query+"&cursor="+cursor, last) != "" {
		t.Fatal("incorrect range pagination")
	}
	for _, q := range []string{"wakeAfter=", "wakeBefore=tomorrow", "wakeAfter=2026-02-29", "wakeAfter=2026-03-08&wakeBefore=2026-03-08", "wakeAfter=2026-03-08T00:00:00-05:00&wakeBefore=2026-03-08T04:59:59Z", "wakeAfter=2026-03-08T00:00:00.1234567890Z", "wakeBefore=9999-12-31T23:59:59-01:00", "wakeAfter=2026-03-08&wakeAfter=2026-03-09", "originalFolderId=%00", "originalFolderId="} {
		if code := client.do("GET", "/api/mail/snoozed?"+q, nil, nil); code != 400 {
			t.Errorf("%s: status=%d", q, code)
		}
	}
}

func TestSnoozeVersionConflicts(t *testing.T) {
	a, client, mb, inbox := snoozeHTTPFixture(t)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	id := insertPaginationTestMessage(t, a, mb, inbox, now, false)
	path := "/api/mail/messages/" + id
	save := func(until time.Time, version string, want int) snoozeInfo {
		t.Helper()
		payload := map[string]string{"until": queueTimestamp(until)}
		if version != "" {
			payload["ifVersion"] = version
		}
		var result snoozeInfo
		if code := client.do("POST", path+"/snooze", payload, &result); code != want {
			t.Fatalf("snooze status=%d want=%d", code, want)
		}
		if want == 200 && (result.Version == "" || result.Version == version || result.Until != queueTimestamp(until)) {
			t.Fatal("missing or stale schedule receipt")
		}
		return result
	}
	cancel := func(version string, want int) {
		t.Helper()
		if code := client.do("POST", path+"/unsnooze", map[string]string{"ifVersion": version}, nil); code != want {
			t.Fatalf("unsnooze status=%d want=%d", code, want)
		}
	}
	due := now.Add(time.Hour)
	save(due, "absent", 409)
	first := save(due, "", 200)
	var page struct{ Items []snoozeListItem }
	if code := client.do("GET", "/api/mail/snoozed", nil, &page); code != 200 || len(page.Items) != 1 || page.Items[0].Version != first.Version {
		t.Fatalf("missing list version, status=%d", code)
	}
	second := save(due.Add(time.Hour), page.Items[0].Version, 200)
	save(due, first.Version, 409)
	cancel(first.Version, 409)
	for _, invalid := range []any{"", " ", nil, 12, strings.Repeat("x", 65), "has space"} {
		for _, action := range []string{"/snooze", "/unsnooze"} {
			body := map[string]any{"ifVersion": invalid}
			if action == "/snooze" {
				body["until"] = due
			}
			if code := client.do("POST", path+action, body, nil); code != 400 {
				t.Errorf("invalid version on %s returned %d", action, code)
			}
		}
	}
	if code := client.do("POST", path+"/unsnooze", json.RawMessage(`{"ifVersion":"a","ifVersion":"b"}`), nil); code != 400 {
		t.Fatal(code)
	}
	if code := client.do("GET", "/api/mail/snoozed", nil, &page); code != 200 || len(page.Items) != 1 || page.Items[0].snoozeInfo != second {
		t.Fatal("stale edit changed reminder")
	}
	cancel(second.Version, 200)
	save(due, second.Version, 409)
	cancel(second.Version, 409)
	checkSnoozeCount(t, a, 0)
	if messageFolderID(t, a, id) != inbox {
		t.Fatal("stale edit moved mail")
	}
	recreated := save(due, "", 200)
	if recreated.Version == first.Version {
		t.Fatal("version reused after cancellation")
	}
	cancel(first.Version, 409)
	cancel(recreated.Version, 200)
}

func TestSnoozeWakeTimeZone(t *testing.T) {
	a, client, mb, inbox := snoozeHTTPFixture(t)
	now := time.Date(2026, 3, 8, 1, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	spring := time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC)
	autumn := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)
	var ids []string
	for _, at := range []time.Time{spring.Add(-time.Nanosecond), spring, spring.Add(23*time.Hour - time.Nanosecond), spring.Add(23 * time.Hour), autumn, autumn.Add(90 * time.Minute), autumn.Add(150 * time.Minute), autumn.Add(25*time.Hour - time.Nanosecond), autumn.Add(25 * time.Hour)} {
		id := insertPaginationTestMessage(t, a, mb, inbox, now, true)
		if code := client.do("POST", "/api/mail/messages/"+id+"/snooze", map[string]time.Time{"until": at}, nil); code != 200 {
			t.Fatal(code)
		}
		ids = append(ids, id)
	}
	const ny = "wakeTimeZone=America%2FNew_York&"
	check := func(q string, want []string) string {
		t.Helper()
		var page struct {
			Items      []snoozeListItem
			NextCursor string
		}
		if code := client.do("GET", "/api/mail/snoozed?"+q, nil, &page); code != 200 || len(page.Items) != len(want) {
			t.Errorf("query=%s status=%d count=%d want=%d", q, code, len(page.Items), len(want))
			return ""
		}
		for i, msg := range page.Items {
			if msg.MessageID != want[i] {
				t.Errorf("%s wrong item %d", q, i)
			}
		}
		return page.NextCursor
	}
	check("wakeOn=today", ids[:2])
	check(ny+"wakeOn=today", ids[:1])
	check(ny+"wakeOn=tomorrow&on=today", ids[1:3])
	check(ny+"wakeOn=2026-03-08", ids[1:3])
	check(ny+"wakeAfter=2026-03-08&wakeBefore=2026-03-09", ids[1:3])
	check(ny+"wakeOn=2026-11-01", ids[4:8])
	check(ny+"wakeAfter=2026-11-01T01:30:00-05:00&wakeBefore=2026-11-02", ids[6:8])
	query := ny + "wakeOn=2026-11-01&limit=2"
	cursor := check(query, ids[4:6])
	if cursor == "" || check(query+"&cursor="+cursor, ids[6:8]) != "" {
		t.Fatal("incorrect autumn pagination")
	}
	for _, bad := range []string{"", "Local", "Mars/Test", "America/New_York&wakeTimeZone=UTC", "Asia/Shanghai&wakeOn=0001-01-01", "America/New_York&wakeBefore=9999-12-31T23:00:00-05:00"} {
		if code := client.do("GET", "/api/mail/snoozed?wakeTimeZone="+bad, nil, nil); code != 400 {
			t.Errorf("invalid zone or range %q status=%d", bad, code)
		}
	}
}

func TestSnoozeWakeZoneCalendarBoundaries(t *testing.T) {
	a, client, mb, inbox := snoozeHTTPFixture(t)
	now := time.Date(2025, 12, 31, 17, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	for _, at := range []time.Time{now.Add(time.Hour), time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC)} {
		id := insertPaginationTestMessage(t, a, mb, inbox, now, false)
		if code := client.do("POST", "/api/mail/messages/"+id+"/snooze", map[string]time.Time{"until": at}, nil); code != 200 {
			t.Fatal(code)
		}
	}
	for period, want := range map[string]int{"this-year": 2, "this-month": 1, "next-month": 1, "next-year": 0, "today": 1, "2026-02": 1} {
		var page struct{ Items []snoozeListItem }
		if code := client.do("GET", "/api/mail/snoozed?wakeTimeZone=Asia/Shanghai&wakeOn="+period, nil, &page); code != 200 || len(page.Items) != want {
			t.Errorf("period=%s status=%d count=%d want=%d", period, code, len(page.Items), want)
		}
	}
}

func TestSnoozeWakeMidnightTransitions(t *testing.T) {
	for _, tc := range []struct{ zone, day, start, end string }{
		{"America/Sao_Paulo", "2018-11-04", "2018-11-04T03:00:00Z", "2018-11-05T02:00:00Z"},
		{"America/Havana", "2020-11-01", "2020-11-01T04:00:00Z", "2020-11-02T05:00:00Z"},
		{"Pacific/Apia", "2011-12-30", "2011-12-30T10:00:00Z", "2011-12-30T10:00:00Z"},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		start, end, err := snoozeWakeCalendar(time.Now(), tc.day, loc)
		if err != nil || start.Format(time.RFC3339Nano) != tc.start || end.Add(time.Nanosecond).Format(time.RFC3339Nano) != tc.end {
			t.Errorf("%s %s start=%s end=%s err=%v", tc.zone, tc.day, start, end, err)
		}
	}
}
