package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLocalDeliveryJobsFiltersAndCursor(t *testing.T) {
	a := newTelegramTestApp(t)
	_, admin := loginTelegramTestAdmin(t, a)
	reader := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "jobs-reader", []string{"domains:read"})}
	_, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	next := localDeliveryTimestamp(now.Add(time.Minute))
	insert := func(id, target, status string, created time.Time) {
		t.Helper()
		stamp := localDeliveryTimestamp(created)
		if _, err := a.db.Exec("INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,attempts,next_attempt_at,lease_token,created_at,updated_at) VALUES(?,?,?,'private-payload',?,1,?,'private-lease',?,?)", id, "private-source-"+id, target, status, next, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 101 {
		insert(fmt.Sprintf("new-%03d", i), "another", "delivered", now)
	}
	for _, id := range []string{"a", "b", "c"} {
		insert(id, mb.ID, "failed", now.Add(-time.Hour))
	}
	insert("retry", mb.ID, "queued", now.Add(-time.Minute))
	insert("active", mb.ID, "sending", now.Add(-time.Minute))
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET lease_until=? WHERE id='active'", localDeliveryTimestamp(now.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	insert("ready", mb.ID, "queued", now.Add(-2*time.Minute))
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET next_attempt_at='' WHERE id='ready'"); err != nil {
		t.Fatal(err)
	}
	insert("expired", mb.ID, "sending", now.Add(-2*time.Minute))
	insert("unrelated", "another", "failed", now.Add(-time.Minute))
	type job struct {
		NextAttemptInSeconds, LeaseRemainingSeconds               int64
		ID, TargetMailboxID, Status, NextAttemptAt, DeliveryState string
		Attempts, MaxAttempts                                     int
	}
	type response struct {
		Items      []job
		NextCursor string
		HasMore    bool
		Limit      int
	}
	load := func(client *testClient, path string) response {
		t.Helper()
		var raw json.RawMessage
		if code := client.do("GET", path, nil, &raw); code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, code, raw)
		}
		if strings.Contains(string(raw), "private-") {
			t.Fatal("diagnostics leaked internal data")
		}
		var page response
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	const path = "/api/admin/local-delivery-jobs"
	if page := load(admin, path); len(page.Items) != 100 || page.Items[0].ID != "new-100" || page.Limit != 100 || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("default page: count=%d limit=%d more=%v", len(page.Items), page.Limit, page.HasMore)
	}
	if _, err := a.db.Exec(`UPDATE local_delivery_jobs SET last_error=CASE WHEN id='b' THEN 'local_delivery_failed' ELSE 'mailbox_quota_exceeded' END WHERE id IN ('a','b','retry','unrelated')`); err != nil {
		t.Fatal(err)
	}
	if page := load(admin, path+"?jobId=b&errorCode=local_delivery_failed"); len(page.Items) != 1 || page.Items[0].ID != "b" || page.HasMore {
		t.Fatalf("exact job outside first page: %+v", page)
	}
	if page := load(admin, path+"?jobId=b&errorCode=none"); len(page.Items) != 0 {
		t.Fatalf("mismatched error filter: %+v", page)
	}
	if page := load(reader, "/api/open/v1/local-delivery-jobs?jobId=ready&errorCode=none"); len(page.Items) != 1 || page.Items[0].ID != "ready" {
		t.Fatalf("job without errors: %+v", page)
	}
	quota := "?errorCode=mailbox_quota_exceeded&targetMailboxId=" + url.QueryEscape(mb.ID) + "&limit=1"
	backoff := load(reader, "/api/open/v1/local-delivery-jobs"+quota)
	if len(backoff.Items) != 1 || backoff.Items[0].ID != "retry" || !backoff.HasMore || backoff.NextCursor == "" {
		t.Fatalf("quota retry page: %+v", backoff)
	}
	if page := load(admin, path+quota+"&cursor="+url.QueryEscape(backoff.NextCursor)); len(page.Items) != 1 || page.Items[0].ID != "a" || page.HasMore {
		t.Fatalf("quota final page: %+v", page)
	}
	filter := "?targetMailboxId=" + url.QueryEscape(mb.ID) + "&status=failed&limit=2"
	first := load(admin, path+filter)
	if len(first.Items) != 2 || first.Items[0].ID != "c" || first.Items[1].ID != "b" || first.Items[0].NextAttemptAt != "" || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("first page: %+v", first)
	}
	insert("later", mb.ID, "failed", now.Add(time.Hour))
	if _, err := a.db.Exec("DELETE FROM local_delivery_jobs WHERE id='b'"); err != nil {
		t.Fatal(err)
	}
	second := load(reader, "/api/open/v1/local-delivery-jobs"+filter+"&cursor="+url.QueryEscape(first.NextCursor))
	if len(second.Items) != 1 || second.Items[0].ID != "a" || second.HasMore || second.NextCursor != "" {
		t.Fatalf("second page: %+v", second)
	}
	pending := load(admin, path+"?status=pending&targetMailboxId="+mb.ID)
	if len(pending.Items) != 4 || pending.Items[0].ID != "retry" || pending.Items[0].DeliveryState != "backoff" || pending.Items[0].NextAttemptAt != next || pending.Items[0].MaxAttempts != 8 || pending.Items[1].DeliveryState != "in_flight" {
		t.Fatalf("pending: %+v", pending)
	}
	for state, wantID := range map[string]string{"ready": "ready", "backoff": "retry", "in_flight": "active", "lease_expired": "expired"} {
		page := load(admin, path+"?deliveryState="+state)
		if len(page.Items) != 1 || page.Items[0].ID != wantID || page.Items[0].DeliveryState != state {
			t.Errorf("state %s: %+v", state, page.Items)
		}
		wantNext, wantLease := int64(0), int64(0)
		if state == "backoff" {
			wantNext = 60
		} else if state == "in_flight" {
			wantLease = 60
		}
		if len(page.Items) == 1 && (page.Items[0].NextAttemptInSeconds != wantNext || page.Items[0].LeaseRemainingSeconds != wantLease) {
			t.Errorf("timing for %s: %+v", state, page.Items[0])
		}
	}
	// 同次发送中一个目标失败，另一个成功。通过失败任务查同批记录时也能单看成功目标。
	insert("copy", "archive", "delivered", now.Add(-time.Hour))
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET source_id='private-source-a' WHERE id='copy'"); err != nil {
		t.Fatal(err)
	}
	const related = "?relatedJobId=a&limit=1"
	batch := load(admin, path+related)
	if len(batch.Items) != 1 || batch.Items[0].ID != "copy" || !batch.HasMore || batch.NextCursor == "" {
		t.Fatalf("related jobs first page: %+v", batch)
	}
	rest := load(reader, "/api/open/v1/local-delivery-jobs"+related+"&cursor="+url.QueryEscape(batch.NextCursor))
	if len(rest.Items) != 1 || rest.Items[0].ID != "a" || rest.HasMore {
		t.Fatalf("related jobs last page: %+v", rest)
	}
	if page := load(reader, "/api/open/v1/local-delivery-jobs"+related+"&status=delivered&targetMailboxId=archive"); len(page.Items) != 1 || page.Items[0].ID != "copy" || page.HasMore {
		t.Fatalf("related delivery at another target: %+v", page)
	}
	for _, query := range []string{"?relatedJobId=missing", "?relatedJobId=a&jobId=c"} {
		if page := load(admin, path+query); len(page.Items) != 0 || page.HasMore {
			t.Fatalf("%s returned unrelated jobs: %+v", query, page)
		}
	}
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET attempts=CASE WHEN id='ready' THEN 0 WHEN id='retry' THEN 6 ELSE 7 END WHERE id IN ('ready','retry','expired')"); err != nil {
		t.Fatal(err)
	}
	const attempts = "?status=pending&minAttempts=6&maxAttempts=7&limit=1"
	repeated := load(admin, path+attempts)
	if len(repeated.Items) != 1 || repeated.Items[0].ID != "retry" || !repeated.HasMore || repeated.NextCursor == "" {
		t.Fatalf("repeated attempts first page: %+v", repeated)
	}
	if page := load(reader, "/api/open/v1/local-delivery-jobs"+attempts+"&cursor="+url.QueryEscape(repeated.NextCursor)); len(page.Items) != 1 || page.Items[0].ID != "expired" || page.HasMore {
		t.Fatalf("repeated attempts last page: %+v", page)
	}
	if page := load(reader, "/api/open/v1/local-delivery-jobs?maxAttempts=0"); len(page.Items) != 1 || page.Items[0].ID != "ready" {
		t.Fatalf("unattempted jobs: %+v", page)
	}
	for _, q := range []string{"minAttempts=bad", "maxAttempts=-1", "minAttempts=3&maxAttempts=2", "relatedJobId=" + strings.Repeat("x", 65), "errorCode=unexpected", "jobId=" + strings.Repeat("x", 65), "limit=0", "limit=101", "limit=bad", "status=unexpected", "deliveryState=unexpected", "cursor=bad", "cursor=" + encodeOpenAPIListCursor("invalid", "id")} {
		if code := admin.do("GET", path+"?"+q, nil, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, code)
		}
	}
}

func TestLocalDeliveryJobsHistoryIndexMigration(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	for range 2 {
		if err := a.migrateQueueLeases(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		filter, index string
		args          []any
	}{
		{"", "idx_local_delivery_history", nil},
		{"status=? AND ", "idx_local_delivery_status_history", []any{"delivered"}},
		{"status=? AND ", "idx_local_delivery_status_history", []any{"failed"}},
		{"target_mailbox_id='mailbox' AND ", "idx_local_delivery_target_history", nil},
		{localDeliveryErrorFilter + " AND ", "idx_local_delivery_error_history", []any{localDeliveryErrorQuota}},
	} {
		rows, err := a.db.Query("EXPLAIN QUERY PLAN SELECT id,status FROM local_delivery_jobs WHERE "+tc.filter+"(created_at,id)<(?,?) ORDER BY created_at DESC,id DESC LIMIT 101", append(tc.args, localDeliveryTimestamp(a.now()), "ldj_last")...)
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
		if !strings.Contains(plan, tc.index) || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("pagination plan=%s want %s without sorting", plan, tc.index)
		}
	}
}

func BenchmarkLocalDeliveryJobsSparseError(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	stamp := localDeliveryTimestamp(a.now())
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<30000)
 INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,last_error,next_attempt_at,created_at,updated_at)
 SELECT 'job-'||i,'src-'||i,'target','',CASE WHEN i=1 THEN 'queued' ELSE 'delivered' END,
 CASE WHEN i=1 THEN ? ELSE '' END,?,?,? FROM seq`, localDeliveryErrorQuota, stamp, stamp, stamp); err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/open/v1/local-delivery-jobs?errorCode="+localDeliveryErrorQuota, nil)
	var rec *httptest.ResponseRecorder
	calls.Store(0)
	for b.Loop() {
		rec = httptest.NewRecorder()
		a.handleLocalDeliveryJobs(rec, req)
		if rec.Code != 200 {
			b.Fatal(rec.Body.String())
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	var page struct{ Items []localDeliveryJobInfo }
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0].ID != "job-1" {
		b.Fatalf("page=%s err=%v", rec.Body.String(), err)
	}
}

func TestLocalDeliveryJobsFiltersReadyAge(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	reader := &testClient{t: t, server: ts, bearer: createTestAPITokenWithScopes(t, admin, "age-reader", []string{"domains:read"})}
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	for _, tc := range []struct {
		id, status string
		due        time.Duration
	}{
		{"older", "queued", -90 * time.Second}, {"boundary", "queued", -time.Minute}, {"recent", "queued", -time.Minute + time.Nanosecond}, {"busy", "sending", -time.Hour}, {"done", "delivered", -time.Hour},
	} {
		if _, err := a.db.Exec(`INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,attempts,next_attempt_at,created_at,updated_at)
 VALUES(?,?,'target','private',?,0,?,?,?)`, tc.id, tc.id, tc.status, queueTimestamp(now.Add(tc.due)), queueTimestamp(now), queueTimestamp(now)); err != nil {
			t.Fatal(err)
		}
	}
	var first, second struct {
		Items []struct {
			ID, DeliveryState string
			ReadyForSeconds   int64
		}
		NextCursor string
		HasMore    bool
	}
	if code := admin.do("GET", "/api/admin/local-delivery-jobs?minReadySeconds=60&limit=1", nil, &first); code != 200 || len(first.Items) != 1 || first.Items[0].ID != "older" || first.Items[0].ReadyForSeconds != 90 || !first.HasMore {
		t.Fatalf("code=%d first=%+v", code, first)
	}
	const path = "/api/open/v1/local-delivery-jobs?minReadySeconds="
	if code := reader.do("GET", path+"60&cursor="+url.QueryEscape(first.NextCursor), nil, &second); code != 200 || len(second.Items) != 1 || second.Items[0].ID != "boundary" || second.Items[0].ReadyForSeconds != 60 || second.Items[0].DeliveryState != "ready" || second.HasMore {
		t.Fatalf("code=%d second=%+v", code, second)
	}
	if code := reader.do("GET", path+"-10", nil, nil); code != 400 {
		t.Errorf("negative age returned %d", code)
	}
}

func BenchmarkLocalDeliveryJobsByStatus(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	stamp := localDeliveryTimestamp(a.now())
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<30000)
 INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,created_at,updated_at)
 SELECT printf('job-%05d',i),'src-'||i,'target','',CASE WHEN i%100=0 THEN 'failed' ELSE 'delivered' END,?,?,? FROM seq`, stamp, stamp, stamp); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct{ status, first string }{
		{"delivered", "job-14999"}, {"failed", "job-14900"},
	} {
		b.Run(tc.status, func(b *testing.B) {
			cursor := url.QueryEscape(encodeOpenAPIListCursor(stamp, "job-15000"))
			req := httptest.NewRequest("GET", "/api/admin/local-delivery-jobs?limit=50&status="+tc.status+"&cursor="+cursor, nil)
			calls.Store(0)
			var rec *httptest.ResponseRecorder
			for b.Loop() {
				rec = httptest.NewRecorder()
				a.handleLocalDeliveryJobs(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatal(rec.Code)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
			var page struct {
				Items   []localDeliveryJobInfo
				HasMore bool
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Items) != 50 || page.Items[0].ID != tc.first || !page.HasMore {
				b.Fatalf("page size=%d more=%v err=%v", len(page.Items), page.HasMore, err)
			}
		})
	}
}

func TestLocalDeliveryJobsTimeWindows(t *testing.T) {
	a := newTelegramTestApp(t)
	_, admin := loginTelegramTestAdmin(t, a)
	reader := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "jobs-reader", []string{"domains:read"})}
	start := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	for _, item := range []struct {
		id               string
		created, updated time.Duration
	}{
		{"old", -1, time.Hour}, {"untouched", 0, 0}, {"first", 0, time.Hour}, {"second", time.Hour, 2*time.Hour - 1}, {"later", time.Hour, 2 * time.Hour}, {"outside", 2 * time.Hour, 2 * time.Hour},
	} {
		if _, err := a.db.Exec(`INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,created_at,updated_at)
			VALUES(?,?, 'target','{}','failed','',?,?)`, item.id, item.id, queueTimestamp(start.Add(item.created)), queueTimestamp(start.Add(item.updated))); err != nil {
			t.Fatal(err)
		}
	}
	const query = "/local-delivery-jobs?status=failed&createdFrom=2025-06-01&createdBefore=2025-06-01T02:00:00Z&updatedFrom=2025-06-01T09:00:00%2B08:00&updatedBefore=2025-06-01T02:00:00Z&limit=1"
	type page struct {
		Items      []localDeliveryJobInfo
		HasMore    bool
		NextCursor string
	}
	var first, second page
	if code := admin.do("GET", "/api/admin"+query, nil, &first); code != 200 || len(first.Items) != 1 || first.Items[0].ID != "second" || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("code=%d first=%+v", code, first)
	}
	if code := reader.do("GET", "/api/open/v1"+query+"&cursor="+url.QueryEscape(first.NextCursor), nil, &second); code != 200 || len(second.Items) != 1 || second.Items[0].ID != "first" || second.HasMore {
		t.Fatalf("code=%d second=%+v", code, second)
	}
	for _, params := range []string{"updatedFrom=bad", "updatedBefore=2025-04-31", "createdFrom=2025-06-02&createdBefore=2025-06-01"} {
		if code := reader.do("GET", "/api/open/v1/local-delivery-jobs?"+params, nil, nil); code != 400 {
			t.Errorf("%s status=%d", params, code)
		}
	}
}
