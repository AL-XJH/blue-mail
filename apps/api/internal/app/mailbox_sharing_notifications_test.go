package app

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func seedExpiringShares(tb testing.TB, a *App, count int) string {
	tb.Helper()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	var mb, owner string
	if err := a.db.QueryRow("SELECT id,user_id FROM mailboxes LIMIT 1").Scan(&mb, &owner); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?) INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) SELECT 'view'||i,'view'||i||'@example.test','viewer','user','unused','','' FROM n", count); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,expires_at,created_at,updated_at) SELECT 'share-'||id,?,?,id,'all',?,'','' FROM users WHERE id LIKE 'view%'", mb, owner, queueTimestamp(now.Add(7*24*time.Hour))); err != nil {
		tb.Fatal(err)
	}
	return owner
}

func TestExpiringShareNotificationsPoll(t *testing.T) {
	a, counts := countedAdminApp(t)
	owner := seedExpiringShares(t, a, 124)
	now := a.now()
	if _, err := a.db.Exec("UPDATE mailbox_shares SET revoked_at=CASE WHEN shared_with_user_id='view121' THEN ? END, left_at=CASE WHEN shared_with_user_id='view122' THEN ? END, expires_at=CASE shared_with_user_id WHEN 'view123' THEN ? WHEN 'view124' THEN ? ELSE expires_at END", queueTimestamp(now), queueTimestamp(now), queueTimestamp(now), queueTimestamp(now.Add(7*24*time.Hour+time.Second))); err != nil {
		t.Fatal(err)
	}
	poll := func(user string, want, writes int) {
		t.Helper()
		*counts = adminSQLCounts{}
		a.generateExpiringShareNotifications(t.Context(), user)
		if counts.reads != 1 || counts.writes != writes {
			t.Fatalf("user=%s want=%d reads=%d writes=%d wantWrites=%d", user, want, counts.reads, counts.writes, writes)
		}
		var got int
		if err := a.db.QueryRow("SELECT count(*) FROM user_notifications WHERE user_id=? AND type='mailbox_share_expiring'", user).Scan(&got); err != nil || got != want {
			t.Fatalf("user=%s got=%d want=%d err=%v", user, got, want, err)
		}
	}
	poll(owner, 120, 2)
	poll(owner, 120, 0)
	poll("view1", 1, 1)
	if _, err := a.db.Exec("UPDATE user_notifications SET read_at=? WHERE user_id='view1'", queueTimestamp(now)); err != nil {
		t.Fatal(err)
	}
	poll("view1", 1, 0)
	poll("view122", 0, 0)
	var data string
	if err := a.db.QueryRow("SELECT data_json FROM user_notifications WHERE user_id='view1' AND read_at IS NOT NULL").Scan(&data); err != nil {
		t.Fatal(err)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(data), &payload); err != nil || payload["shareId"] != "share-view1" || payload["expiresAt"] != queueTimestamp(now.Add(7*24*time.Hour)) || payload["mailboxId"] == "" {
		t.Fatal(data)
	}
	if _, err := a.db.Exec("UPDATE mailbox_shares SET expires_at=? WHERE shared_with_user_id='view1'", queueTimestamp(now.Add(24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	poll(owner, 121, 1)
	poll("view1", 2, 1)
}

func BenchmarkExpiringSharePoll(b *testing.B) {
	a, counts := countedAdminApp(b)
	owner := seedExpiringShares(b, a, 120)
	a.generateExpiringShareNotifications(b.Context(), owner)
	*counts = adminSQLCounts{}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a.generateExpiringShareNotifications(b.Context(), owner)
	}
	b.StopTimer()
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
}

func TestNotificationUnreadPaginationAndIsolation(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	owner := mustAdminUserID(t, a)
	seedAdminTarget(t, a, 1)
	const path = "/api/me/notifications"
	type page struct {
		Items       []UserNotification
		UnreadCount int
		NextCursor  string
	}
	get := func(q string, want int) page {
		t.Helper()
		out := page{UnreadCount: -1}
		if status := client.do("GET", path+q, nil, &out); status != 200 || out.Items == nil || out.UnreadCount != want {
			t.Fatalf("%q: status=%d unread=%d want=%d", q, status, out.UnreadCount, want)
		}
		return out
	}
	base := a.now().UTC().Truncate(time.Second)
	insert := func(userID, id string, d time.Duration, read bool) {
		t.Helper()
		var stamp any
		if read {
			stamp = messageTimestamp(base)
		}
		if _, err := a.db.Exec("INSERT INTO user_notifications(id,user_id,type,title,body,data_json,read_at,created_at) VALUES(?,?,'test','title','body','{}',?,?)", id, userID, stamp, base.Add(d).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	insert("target", "foreign", time.Hour, false)
	if got := get("", 0); len(got.Items) != 0 || got.NextCursor != "" {
		t.Fatal("foreign notification visible")
	}
	for i := range 100 {
		insert(owner, fmt.Sprintf("read-%03d", i), time.Second, true)
	}
	insert(owner, "older", 0, false)
	insert(owner, "middle", 100*time.Millisecond, false)
	insert(owner, "tie-a", 120*time.Millisecond, false)
	insert(owner, "tie-b", 120*time.Millisecond, false)
	first := get("", 4)
	if len(first.Items) != 100 || first.NextCursor == "" || first.Items[0].ReadAt == nil {
		t.Fatal("legacy page size or cursor")
	}
	rest := get("?cursor="+url.QueryEscape(first.NextCursor), 4)
	if len(rest.Items) != 4 || rest.NextCursor != "" {
		t.Fatal("lost old notifications")
	}
	unread := get("?unread=true&limit=1", 4)
	if len(unread.Items) != 1 || unread.Items[0].ID != "tie-b" || unread.NextCursor == "" {
		t.Fatal(unread)
	}
	if code := client.do("POST", path+"/tie-b/read", nil, nil); code != 200 {
		t.Fatal(code)
	}
	if code := client.do("POST", path+"/foreign/read", nil, nil); code != 404 {
		t.Fatal(code)
	}
	insert(owner, "newer", 2*time.Second, false)
	next := get("?unread=true&limit=3&cursor="+url.QueryEscape(unread.NextCursor), 4)
	if len(next.Items) != 3 || next.NextCursor != "" {
		t.Fatal(next)
	}
	for i, want := range []string{"tie-a", "middle", "older"} {
		if next.Items[i].ID != want || next.Items[i].ReadAt != nil {
			t.Fatal(next.Items[i])
		}
	}
	empty := get("?unread=true&cursor="+url.QueryEscape(encodeOpenAPIListCursor(base.Format(time.RFC3339Nano), "older")), 4)
	if len(empty.Items) != 0 || empty.NextCursor != "" {
		t.Fatal(empty)
	}
	for _, q := range []string{"limit=-1", "limit=0", "limit=101", "limit=1&limit=2", "unread=maybe", "cursor=bad", "cursor=" + encodeOpenAPIListCursor("invalid", "id")} {
		if status := client.do("GET", path+"?"+q, nil, nil); status != 400 {
			t.Fatalf("%q status=%d", q, status)
		}
	}
}

func BenchmarkNotificationHistory(b *testing.B) {
	a, counts := countedAdminApp(b)
	user := benchUser(b, a)
	if _, err := a.db.Exec("WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<20000) INSERT INTO user_notifications(id,user_id,type,title,body,read_at,created_at) SELECT 'n'||i,?,'test','title','body',CASE WHEN i%100<>0 THEN '2026-01-02T00:00:00Z' END,strftime('%Y-%m-%dT%H:%M:%SZ','2026-01-01','+'||i||' seconds') FROM seq", user.ID); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct{ name, query string }{
		{"first", ""}, {"unread", "&unread=true"}, {"deep", "&cursor=" + url.QueryEscape(encodeOpenAPIListCursor("2026-01-01T00:10:00Z", "n600"))},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/me/notifications?limit=20"+tc.query)
			*counts = adminSQLCounts{}
			for b.Loop() {
				w := httptest.NewRecorder()
				a.handleListNotifications(w, req)
				if w.Code != 200 {
					b.Fatal(w.Body.String())
				}
			}
			b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
		})
	}
}

func TestNotificationHistoryIndexes(t *testing.T) {
	a, _ := countedAdminApp(t)
	for _, tc := range []struct{ condition, index string }{
		{"", "idx_user_notifications_page"},
		{" AND read_at IS NULL", "idx_user_notifications_unread"},
	} {
		query := "EXPLAIN QUERY PLAN SELECT id,body FROM user_notifications WHERE user_id=?" + tc.condition + " AND " + notificationSortTime + "<=? AND (" + notificationSortTime + ",id)<(?,?) ORDER BY " + notificationSortTime + " DESC,id DESC LIMIT 21"
		key := "2026-01-01T00:10:00"
		rows, err := a.db.Query(query, "owner", key, key, "n600")
		if err != nil {
			t.Fatal(err)
		}
		var plan string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			plan += detail
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan, tc.index) || strings.Contains(plan, "TEMP B-TREE") || !strings.Contains(plan, "<expr><?") {
			t.Fatalf("expected ordered range using %s, got %s", tc.index, plan)
		}
	}
}

// Most pollers have few shares even when the installation has many.
func BenchmarkExpiringShareRecipientPoll(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedExpiringShares(b, a, 20000)
	a.generateExpiringShareNotifications(b.Context(), "view2")
	*counts = adminSQLCounts{}
	for b.Loop() {
		a.generateExpiringShareNotifications(b.Context(), "view2")
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
}

func TestExpiringSharePollIndexes(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	owner := seedExpiringShares(t, a, 3)
	ctx := t.Context()
	for _, driver := range []string{databaseDriverSQLite, databaseDriverPostgres} {
		if _, err := a.db.Exec("DROP INDEX idx_mailbox_shares_owner"); err != nil {
			t.Fatal(err)
		}
		if driver == databaseDriverSQLite {
			if err := a.migrate(ctx); err != nil {
				t.Fatal(err)
			}
		} else {
			conn, err := a.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = ensureAdminPageIndexes(ctx, conn, driver)
			conn.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		rows, err := a.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+expiringShareQuery(driver), owner, owner, queueTimestamp(a.now()), queueTimestamp(a.now().Add(7*24*time.Hour)), owner)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(plan, " ")
		t.Log(joined)
		for _, index := range []string{"idx_mailbox_shares_owner", "idx_mailbox_shares_recipient"} {
			if !strings.Contains(joined, "SEARCH ms USING INDEX "+index) {
				t.Fatal(joined)
			}
		}
	}
}

func TestExpiringShareNotificationsRecheckBatch(t *testing.T) {
	a, _ := countedAdminApp(t)
	owner := seedExpiringShares(t, a, 5)
	assertExpiringShareNotificationBatchRechecked(t, a, owner)
}

func TestExpiringShareNotificationsExternalDatabases(t *testing.T) {
	forEachExternalShareDatabase(t, func(t *testing.T, a *App) {
		now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		a.setNow(func() time.Time { return now })
		for _, stmt := range []string{
			"CREATE TEMPORARY TABLE mailboxes (id VARCHAR(64) PRIMARY KEY, user_id VARCHAR(64), address VARCHAR(320))",
			"CREATE TEMPORARY TABLE mailbox_shares (id VARCHAR(64) PRIMARY KEY, mailbox_id VARCHAR(64), owner_user_id VARCHAR(64), shared_with_user_id VARCHAR(64), expires_at VARCHAR(35), revoked_at VARCHAR(35), left_at VARCHAR(35))",
			testNotificationTable,
			"INSERT INTO mailboxes VALUES ('mailbox','owner','owner@example.test')",
		} {
			if _, err := a.db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		for i := 1; i <= 5; i++ {
			id := fmt.Sprintf("view%d", i)
			if _, err := a.db.Exec("INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,expires_at) VALUES(?,'mailbox','owner',?,?)", "share-"+id, id, queueTimestamp(now.Add(7*24*time.Hour))); err != nil {
				t.Fatal(err)
			}
		}
		assertExpiringShareNotificationBatchRechecked(t, a, "owner")
	})
}

const testNotificationTable = "CREATE TEMPORARY TABLE user_notifications (id VARCHAR(64) PRIMARY KEY, user_id VARCHAR(64), type VARCHAR(64), title VARCHAR(255), body TEXT, data_json TEXT, dedupe_key VARCHAR(255) UNIQUE, created_at VARCHAR(35), read_at VARCHAR(35))"

func forEachExternalShareDatabase(t *testing.T, test func(*testing.T, *App)) {
	t.Helper()
	for _, db := range []struct{ driver, env string }{
		{databaseDriverPostgres, "BLUE_MAIL_TEST_SHARE_POSTGRES_DSN"},
		{databaseDriverMySQL, "BLUE_MAIL_TEST_SHARE_MYSQL_DSN"},
	} {
		t.Run(db.driver, func(t *testing.T) {
			dsn := os.Getenv(db.env)
			if dsn == "" {
				t.Skip("isolated test database not configured")
			}
			cfg := Config{DBDriver: db.driver, DBDSN: dsn}
			pool, err := openDatabase(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pool.Close() })
			pool.SetMaxOpenConns(1)
			a := newTestAppWithConfigValue(cfg)
			a.db, a.log = pool, slog.Default()
			test(t, a)
		})
	}
}

func TestShareNotificationReadIsIdempotent(t *testing.T) {
	check := func(t *testing.T, a *App) {
		t.Helper()
		if _, err := a.db.Exec(testNotificationTable); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec("INSERT INTO user_notifications (id,user_id,type,title,body,data_json,created_at) VALUES ('notice','owner','test','test','test','{}','')"); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		a.setNow(func() time.Time { return now })
		mux := chi.NewRouter()
		mux.Post("/notifications/{id}/read", a.handleReadNotification)
		mark := func(user, id string, want int) {
			t.Helper()
			r := benchHandlerReq(t, &User{ID: user}, "/notifications/"+id+"/read")
			r.Method = http.MethodPost
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("read returned %d, want %d", w.Code, want)
			}
		}
		mark("other", "notice", http.StatusNotFound)
		mark("owner", "missing", http.StatusNotFound)
		mark("owner", "notice", http.StatusOK)
		mark("owner", "notice", http.StatusOK)
		firstRead := now
		now = now.Add(time.Minute)
		mark("owner", "notice", http.StatusOK)
		var stored string
		if err := a.db.QueryRow("SELECT read_at FROM user_notifications WHERE id='notice'").Scan(&stored); err != nil || !parseTime(stored).Equal(firstRead) {
			t.Fatalf("first read time changed: %q, %v", stored, err)
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		a, _ := countedAdminApp(t)
		check(t, a)
	})
	forEachExternalShareDatabase(t, check)
}

func assertExpiringShareNotificationBatchRechecked(t *testing.T, a *App, owner string) {
	t.Helper()
	start := a.now()
	renewed := queueTimestamp(start.Add(2 * 24 * time.Hour))
	if _, err := a.db.Exec("UPDATE mailbox_shares SET expires_at=? WHERE shared_with_user_id='view4'", queueTimestamp(start.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	// The poll has released its read connection and is about to insert the batch.
	calls := 0
	a.setNow(func() time.Time {
		calls++
		if calls == 1 {
			return start
		}
		if calls == 2 {
			if _, err := a.db.Exec("UPDATE mailbox_shares SET revoked_at=CASE WHEN shared_with_user_id='view1' THEN ? END, left_at=CASE WHEN shared_with_user_id='view2' THEN ? END, expires_at=CASE WHEN shared_with_user_id='view3' THEN ? ELSE expires_at END", queueTimestamp(start), queueTimestamp(start), renewed); err != nil {
				t.Fatal(err)
			}
		}
		return start.Add(time.Second)
	})
	check := func(want int) {
		t.Helper()
		a.generateExpiringShareNotifications(t.Context(), owner)
		var total, valid int
		err := a.db.QueryRow("SELECT COUNT(*),COUNT(CASE WHEN dedupe_key IN (?,?) THEN 1 END) FROM user_notifications WHERE type='mailbox_share_expiring'", "share-expiring:share-view5:"+queueTimestamp(start.Add(7*24*time.Hour))+":"+owner, "share-expiring:share-view3:"+renewed+":"+owner).Scan(&total, &valid)
		if err != nil || total != want || valid != want {
			t.Fatalf("notifications=%d current=%d want=%d err=%v", total, valid, want, err)
		}
	}
	check(1)
	check(2)
	check(2)
}

func TestNotificationBatchReadIsAtomicAndIdempotent(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	seedAdminTarget(t, a, 1)
	const path = "/api/me/notifications/read"
	const old = "2026-01-01T00:00:00Z"
	insert := func(id, user string, read any) {
		t.Helper()
		if _, err := a.db.Exec("INSERT INTO user_notifications(id,user_id,type,title,body,read_at,created_at) VALUES(?,?,'test','title','body',?,?)", id, user, read, old); err != nil {
			t.Fatal(err)
		}
	}
	insert("foreign", "target", nil)
	insert("old", box.UserID, old)
	insert("new", box.UserID, nil)
	insert("latest", box.UserID, nil)
	var ids []string
	for i := range 100 {
		id := fmt.Sprintf("note%03d", i)
		insert(id, box.UserID, nil)
		ids = append(ids, id)
	}
	for _, invalid := range [][]string{nil, {}, {""}, {" new"}, {"new", "new"}, {"a\x00b"}, append(ids, "new")} {
		if code := client.do("POST", path, map[string]any{"ids": invalid}, nil); code != 400 {
			t.Errorf("invalid selection status %d", code)
		}
	}
	for _, other := range []string{"foreign", "missing"} {
		if code := client.do("POST", path, map[string]any{"ids": []string{"new", other}}, nil); code != 404 {
			t.Fatal(code)
		}
	}
	var affected int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM user_notifications WHERE read_at IS NOT NULL").Scan(&affected); err != nil || affected != 1 {
		t.Fatal("partial read", affected, err)
	}
	check := func(route string, body any, updated, remaining int) {
		t.Helper()
		var out struct {
			OK                   bool
			Updated, UnreadCount int
		}
		if code := client.do("POST", route, body, &out); code != 200 || !out.OK || out.Updated != updated || out.UnreadCount != remaining {
			t.Fatal(code, out)
		}
	}
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	check(path, map[string]any{"ids": ids}, 100, 2)
	check(path, map[string]any{"ids": []string{"old", "new"}}, 1, 1)
	a.setNow(func() time.Time { return now.Add(time.Minute) })
	check(path, map[string]any{"ids": ids}, 0, 1)
	check("/api/me/notifications/new/read", nil, 0, 1)
	for id, stamp := range map[string]string{"new": now.Format(time.RFC3339Nano), ids[0]: now.Format(time.RFC3339Nano), "old": old, "latest": "", "foreign": ""} {
		var got string
		if err := a.db.QueryRow("SELECT COALESCE(read_at,'') FROM user_notifications WHERE id=?", id).Scan(&got); err != nil || got != stamp {
			t.Fatal(id, got, err)
		}
	}
	if code := (&testClient{t: t, server: client.server}).do("POST", path, map[string]any{"ids": ids}, nil); code != 401 {
		t.Fatal(code)
	}
}
