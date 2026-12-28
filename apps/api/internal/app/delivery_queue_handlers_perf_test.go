package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func BenchmarkAdminDeliveryQueueLargeMIME(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 50)
	if _, err := a.db.Exec(`UPDATE send_queue SET mime_base64=?,status='failed'`, strings.Repeat("YWJj", 256*1024)); err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/admin/delivery-queue?limit=50", nil)
	calls.Store(0)
	var recorder *httptest.ResponseRecorder
	for b.Loop() {
		recorder = httptest.NewRecorder()
		a.handleAdminDeliveryQueue(recorder, req)
		if recorder.Code != 200 {
			b.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	b.ReportMetric(float64(recorder.Body.Len()), "response-B/op")
	var result struct{ Items []AdminDeliveryQueueItem }
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || len(result.Items) != 50 {
		b.Fatalf("items=%d err=%v", len(result.Items), err)
	}
	for _, item := range result.Items {
		if !item.PayloadAvailable || !item.Retryable {
			b.Fatalf("missing payload or retry flag: %+v", item)
		}
	}
}

func TestAdminDeliveryQueueLargePayloadAndTruncatedOutcome(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	seedDueSendQueue(t, a, 3)
	if _, err := a.db.Exec(`UPDATE send_queue SET status='failed', mime_base64=CASE WHEN id='due-000002' THEN '' ELSE ? END,
 last_error=CASE WHEN id='due-000003' THEN ? ELSE 'temporary failure' END`, strings.Repeat("YWJj", 256*1024), "user@example.test "+strings.Repeat("x", 250)+" delivery outcome unknown"); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/admin/delivery-queue?queueType=send", nil)
	recorder := httptest.NewRecorder()
	a.handleAdminDeliveryQueue(recorder, req)
	var result struct{ Items []AdminDeliveryQueueItem }
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || len(result.Items) != 3 || recorder.Code != 200 {
		t.Fatalf("status=%d items=%d err=%v", recorder.Code, len(result.Items), err)
	}
	if strings.Contains(recorder.Body.String(), "YWJjYWJj") || strings.Contains(recorder.Body.String(), "user@example.test") {
		t.Fatal("queue exposed message content or address")
	}
	for _, item := range result.Items {
		if item.PayloadAvailable != (item.ID != "due-000002") || item.Retryable != (item.ID == "due-000001") {
			t.Fatalf("unexpected queue flags: %+v", item)
		}
	}
}

func adminSendRetryRequest(id string) *http.Request {
	req := httptest.NewRequest("POST", "/api/admin/delivery-queue/send/"+id+"/retry", nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("queueType", "send")
	route.URLParams.Add("id", id)
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, route)
	return req.WithContext(context.WithValue(ctx, userContextKey, &User{ID: "admin"}))
}

func BenchmarkAdminRetryLargeMIME(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 1)
	if _, err := a.db.Exec("UPDATE send_queue SET mime_base64=?", strings.Repeat("YWJj", 1<<20)); err != nil {
		b.Fatal(err)
	}
	req := adminSendRetryRequest("due-000001")
	calls.Store(0)
	for b.Loop() {
		rec := httptest.NewRecorder()
		a.handleAdminDeliveryQueueRetry(rec, req)
		if rec.Code != 200 {
			b.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
		}
		b.StopTimer()
		if _, err := a.db.Exec("UPDATE send_queue SET status='failed' WHERE id='due-000001'"); err != nil {
			b.Fatal(err)
		}
		calls.Add(-1)
		b.StartTimer()
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestAdminDeliveryQueueRetryAtomicChecks(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	seedDueSendQueue(t, a, 1)
	req := adminSendRetryRequest("due-000001")
	for _, tc := range []struct{ payload, lastError, lease, delivered, reason string }{
		{" \t\r\n\u00a0\u3000", "", "", "", "payload is missing"},
		{"YWJj", "smtp: delivery outcome unknown", "", "", "outcome unknown"},
		{"YWJj", "send attempt interrupted after the last allowed attempt", "", "", "outcome unknown"},
		{"YWJj", "", "9999", "", "no longer eligible"},
		{"YWJj", "", "", "2025", "no longer eligible"},
		{"YWJj", "temporary", "", "", ""},
	} {
		if _, err := a.db.Exec("UPDATE send_queue SET status='failed',mime_base64=?,last_error=?,lease_until=NULLIF(?,''),delivered_at=NULLIF(?,'') WHERE id='due-000001'", tc.payload, tc.lastError, tc.lease, tc.delivered); err != nil {
			t.Fatal(err)
		}
		calls.Store(0)
		rec := httptest.NewRecorder()
		a.handleAdminDeliveryQueueRetry(rec, req)
		wantCode, wantCalls, wantStatus := 409, int64(2), "failed"
		if tc.reason == "" {
			// UPDATE RETURNING reads only the envelope, followed by one audit INSERT.
			wantCode, wantCalls, wantStatus = 200, 2, "queued"
		}
		if rec.Code != wantCode || calls.Load() != wantCalls || !strings.Contains(rec.Body.String(), tc.reason) {
			t.Fatalf("case=%+v code=%d SQL=%d body=%s", tc, rec.Code, calls.Load(), rec.Body.String())
		}
		var status, payload string
		if err := a.db.QueryRow("SELECT status,mime_base64 FROM send_queue WHERE id='due-000001'").Scan(&status, &payload); err != nil || status != wantStatus || payload != tc.payload {
			t.Fatalf("status=%q payload=%q err=%v", status, payload, err)
		}
	}
}

func BenchmarkAdminDeliveryQueueDeepPage(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 5001)
	for _, typ := range []string{"all", "send"} {
		b.Run(typ, func(b *testing.B) {
			req := httptest.NewRequest("GET", "/api/admin/delivery-queue?limit=50&page=100&queueType="+typ, nil)
			calls.Store(0)
			var rec *httptest.ResponseRecorder
			for b.Loop() {
				rec = httptest.NewRecorder()
				a.handleAdminDeliveryQueue(rec, req)
				if rec.Code != 200 {
					b.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
			var result struct {
				Items      []AdminDeliveryQueueItem
				TotalCount int
				Truncated  bool
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || len(result.Items) != 50 || result.TotalCount != 5000 || !result.Truncated || result.Items[49].ID != "due-000002" {
				b.Fatalf("response=%s err=%v", rec.Body.String(), err)
			}
		})
	}
}

func TestAdminDeliveryQueueSingleSourcePartialLastPage(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	seedDueSendQueue(t, a, 5001)
	for _, tc := range []struct {
		query string
		count int
		last  string
	}{
		{"limit=99&page=51", 50, "due-000002"}, {"limit=100&page=51", 0, ""},
	} {
		req := httptest.NewRequest("GET", "/api/admin/delivery-queue?queueType=send&"+tc.query, nil)
		calls.Store(0)
		rec := httptest.NewRecorder()
		a.handleAdminDeliveryQueue(rec, req)
		var page struct {
			Items              []AdminDeliveryQueueItem
			TotalCount         int
			Truncated, HasMore bool
		}
		wantSQL := int64(1 + boolInt(tc.count > 0))
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || calls.Load() != wantSQL || page.Items == nil || len(page.Items) != tc.count || page.TotalCount != 5000 || !page.Truncated || page.HasMore || tc.count > 0 && page.Items[tc.count-1].ID != tc.last {
			t.Fatalf("%s status=%d SQL=%d count=%d total=%d err=%v", tc.query, rec.Code, calls.Load(), len(page.Items), page.TotalCount, err)
		}
	}
}

func BenchmarkAdminDeliveryQueueSparsePending(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 20000)
	if _, err := a.db.Exec(`UPDATE send_queue SET status='delivered',delivered_at=updated_at WHERE id<>'due-000002'`); err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/admin/delivery-queue?queueType=send&status=pending", nil)
	calls.Store(0)
	var rec *httptest.ResponseRecorder
	for b.Loop() {
		rec = httptest.NewRecorder()
		a.handleAdminDeliveryQueue(rec, req)
		if rec.Code != 200 {
			b.Fatal(rec.Body.String())
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	var page struct {
		Items      []AdminDeliveryQueueItem
		TotalCount int
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != "due-000002" {
		b.Fatalf("page=%s err=%v", rec.Body.String(), err)
	}
}

func adminDeliveryQueuePlan(t *testing.T, a *App, query string, args ...any) string {
	t.Helper()
	rows, err := a.db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + " | "
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestAdminDeliveryQueueSourceIndex(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	where := " WHERE 1=1 AND " + deliveryQueueSourceSQL + "=? AND updated_at>=? AND updated_at<?"
	for _, query := range []string{
		"SELECT COUNT(*) FROM (SELECT 1 FROM send_queue" + where + " LIMIT ?) AS counted",
		a.deliveryQueueSelect("send") + where + " ORDER BY updated_at DESC,id DESC LIMIT ?",
	} {
		plan := adminDeliveryQueuePlan(t, a, query, sendSourceRuleForward, "2025", "2026", 50)
		if !strings.Contains(plan, "idx_send_queue_source_updated") || !strings.Contains(plan, "updated_at>?") || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("source plan=%s", plan)
		}
	}
}

func TestAdminDeliveryQueuePendingUsesOrderedIndex(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	seedDueSendQueue(t, a, 5)
	if _, err := a.db.Exec(`UPDATE send_queue SET status=CASE id WHEN 'due-000001' THEN 'sending' WHEN 'due-000003' THEN 'legacy' ELSE status END,
 delivered_at=CASE id WHEN 'due-000004' THEN updated_at END`); err != nil {
		t.Fatal(err)
	}
	query := a.deliveryQueueSelect("send") + " WHERE " + sendQueueStatusWhere("pending") + " ORDER BY updated_at DESC,id DESC LIMIT ? OFFSET ?"
	plan := adminDeliveryQueuePlan(t, a, query, 50, 0)
	if !strings.Contains(plan, "idx_send_queue_pending_updated") || strings.Contains(plan, "TEMP B-TREE") {
		t.Fatalf("pending plan=%s", plan)
	}
	rec := httptest.NewRecorder()
	a.handleAdminDeliveryQueue(rec, httptest.NewRequest("GET", "/api/admin/delivery-queue?queueType=send&status=pending", nil))
	var page struct {
		Items      []AdminDeliveryQueueItem
		TotalCount int
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || len(page.Items) != 3 || page.TotalCount != 3 {
		t.Fatalf("page=%s err=%v", rec.Body.String(), err)
	}
	for i, id := range []string{"due-000003", "due-000002", "due-000001"} {
		if page.Items[i].ID != id || page.Items[i].Status != "pending" {
			t.Fatalf("item=%+v", page.Items[i])
		}
	}
}

func BenchmarkAdminDeliveryQueueExactID(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 5001)
	req := httptest.NewRequest("GET", "/api/admin/delivery-queue?queueId=due-000002&status=pending", nil)
	calls.Store(0)
	for b.Loop() {
		rec := httptest.NewRecorder()
		a.handleAdminDeliveryQueue(rec, req)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "due-000002") {
			b.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestAdminDeliveryQueueExactIDSingleQuery(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	seedDueSendQueue(t, a, 2)
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at)
 SELECT id,'shared','send.queued',mailbox_id,'{}',next_attempt_at,created_at,updated_at FROM send_queue WHERE id='due-000002'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query  string
		count  int
		source string
		more   bool
	}{
		{"status=pending", 2, "send", true}, {"status=pending&page=2", 2, "webhook", false}, {"page=3", 2, "", false},
		{"queueType=send&page=2", 1, "", false}, {"queueType=webhook&status=pending", 1, "webhook", false}, {"status=failed", 0, "", false},
	} {
		req := httptest.NewRequest("GET", "/api/admin/delivery-queue?queueId=due-000002&limit=1&"+tc.query, nil)
		rec := httptest.NewRecorder()
		calls.Store(0)
		a.handleAdminDeliveryQueue(rec, req)
		var page struct {
			Items              []AdminDeliveryQueueItem
			TotalCount         int
			HasMore, Truncated bool
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || calls.Load() != 1 || page.TotalCount != tc.count || page.HasMore != tc.more || page.Truncated || page.Items == nil || len(page.Items) != boolInt(tc.source != "") || tc.source != "" && page.Items[0].QueueType != tc.source {
			t.Errorf("%s sql=%d body=%s err=%v", tc.query, calls.Load(), rec.Body.String(), err)
		}
	}
}

func BenchmarkAdminDeliveryQueueSparseLeases(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 20000)
	for _, stmt := range []string{
		`UPDATE send_queue SET status='sending',lease_until='2099-01-01T00:00:00.000000000Z' WHERE id='due-000002'`,
		`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at,lease_until)
 SELECT id,id,'send.queued',mailbox_id,'{}',next_attempt_at,created_at,updated_at,lease_until FROM send_queue`,
		`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,lease_until)
 SELECT id,id,user_id,mailbox_id,'msg','rule','{}',next_attempt_at,created_at,updated_at,lease_until FROM send_queue`,
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			b.Fatal(err)
		}
	}
	req := httptest.NewRequest("GET", "/api/admin/delivery-queue?inFlight=true", nil)
	calls.Store(0)
	var rec *httptest.ResponseRecorder
	for b.Loop() {
		rec = httptest.NewRecorder()
		a.handleAdminDeliveryQueue(rec, req)
		if rec.Code != 200 {
			b.Fatal(rec.Body.String())
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	var page struct {
		Items      []AdminDeliveryQueueItem
		TotalCount int
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.TotalCount != 3 || len(page.Items) != 3 {
		b.Fatalf("page=%s err=%v", rec.Body.String(), err)
	}
}

func TestAdminDeliveryQueueSeeksActiveLeases(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := queueTimestamp(a.now())
	for _, name := range []string{"send", "webhook", "telegram"} {
		table := deliveryQueueTable(name)
		where := " WHERE 1=1 AND " + deliveryQueueActiveLeaseWhere(name)
		listArgs := []any{now, 50}
		if name != "send" {
			listArgs = append([]any{now}, listArgs...)
		}
		for query, args := range map[string][]any{
			"SELECT COUNT(*) FROM (SELECT 1 FROM " + table + where + " LIMIT ?) AS counted":   {now, deliveryQueueMaxScan + 1},
			a.deliveryQueueSelect(name) + where + " ORDER BY updated_at DESC,id DESC LIMIT ?": listArgs,
		} {
			rows, err := a.db.Query("EXPLAIN QUERY PLAN "+query, args...)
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
				plan += detail + " | "
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(plan, "idx_"+table+"_leased") || !strings.Contains(plan, "lease_until>?") {
				t.Errorf("%s: %s", name, plan)
			}
		}
	}
}

func TestAdminDeliveryQueueConflictLeaseHint(t *testing.T) {
	a := newTelegramTestApp(t)
	seedDueSendQueue(t, a, 1)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	until := now.Add(2*time.Second + time.Nanosecond)
	if _, err := a.db.Exec("UPDATE send_queue SET status='failed',lease_until=?,lease_token='private-token',mime_base64='private-mime',last_error='private-error' WHERE id='due-000001'", queueTimestamp(until)); err != nil {
		t.Fatal(err)
	}
	req := adminSendRetryRequest("due-000001")
	rec := httptest.NewRecorder()
	a.handleAdminDeliveryQueueRetry(rec, req)
	var response struct{ Reason string }
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != 409 || response.Reason != "in_flight" || rec.Header().Get("Retry-After") != "3" || strings.Contains(rec.Body.String(), "private-") {
		t.Fatalf("code=%d headers=%v body=%s err=%v", rec.Code, rec.Header(), rec.Body, err)
	}
	now = until
	rec = httptest.NewRecorder()
	a.handleAdminDeliveryQueueRetry(rec, req)
	if rec.Code != 200 || rec.Header().Get("Retry-After") != "" {
		t.Fatalf("lease expiry code=%d body=%s", rec.Code, rec.Body)
	}
}

// Thousands of still-pending notifications and one exhausted job per channel.
func BenchmarkAdminDeliveryQueueSparseFailures(b *testing.B) {
	benchmarkAdminOutboxSparse(b, "status=failed", 10, 0)
}

func BenchmarkAdminDeliveryQueueOutboxSparsePending(b *testing.B) {
	benchmarkAdminOutboxSparse(b, "status=pending", 0, 10)
}

func BenchmarkAdminDeliveryQueueSparseScheduled(b *testing.B) {
	benchmarkAdminOutboxSparse(b, "retryState=scheduled", 1, 0)
}

func benchmarkAdminOutboxSparse(b *testing.B, filter string, match, other int) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 20000)
	for _, stmt := range []string{
		`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at)
 SELECT id,id,'send.queued',mailbox_id,'{}',CASE WHEN id='due-000001' THEN ? ELSE ? END,next_attempt_at,created_at,updated_at FROM send_queue`,
		`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at)
 SELECT id,id,user_id,mailbox_id,'msg','rule','{}',CASE WHEN id='due-000001' THEN ? ELSE ? END,next_attempt_at,created_at,updated_at FROM send_queue`,
	} {
		if _, err := a.db.Exec(stmt, match, other); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := a.db.Exec("DELETE FROM send_queue"); err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/admin/delivery-queue?"+filter, nil)
	calls.Store(0)
	var rec *httptest.ResponseRecorder
	for b.Loop() {
		rec = httptest.NewRecorder()
		a.handleAdminDeliveryQueue(rec, req)
		if rec.Code != 200 {
			b.Fatal(rec.Body.String())
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	var page struct {
		Items      []AdminDeliveryQueueItem
		TotalCount int
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.TotalCount != 2 || len(page.Items) != 2 {
		b.Fatalf("page=%s err=%v", rec.Body.String(), err)
	}
}

func TestAdminDeliveryQueueOutboxStatusIndexes(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	stamp := queueTimestamp(a.now())
	for _, name := range []string{"webhook", "telegram"} {
		for status, suffix := range map[string]string{"failed": "_exhausted", "pending": "_pending"} {
			where := " WHERE " + outboxStatusWhere(status)
			for query, args := range map[string][]any{
				"SELECT COUNT(*) FROM (SELECT 1 FROM " + deliveryQueueTable(name) + where + " LIMIT ?) AS counted": {stamp, deliveryQueueMaxScan + 1},
				a.deliveryQueueSelect(name) + where + " ORDER BY updated_at DESC,id DESC LIMIT ?":                  {stamp, stamp, 50},
			} {
				rows, err := a.db.Query("EXPLAIN QUERY PLAN "+query, args...)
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
					plan += detail + " | "
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(plan, "idx_"+name+suffix) || strings.Contains(plan, "TEMP B-TREE") {
					t.Errorf("%s: %s", name, plan)
				}
			}
		}
	}
}

func BenchmarkAdminDeliveryQueueSparseSource(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 20000)
	if _, err := a.db.Exec("UPDATE send_queue SET source=CASE id WHEN 'due-000001' THEN ? ELSE ? END WHERE id IN ('due-000001','due-000002')", ruleForwardSource("rule"), sendSourceWebmail); err != nil {
		b.Fatal(err)
	}
	for source, id := range map[string]string{sendSourceWebmail: "due-000002", sendSourceRuleForward: "due-000001"} {
		b.Run(source, func(b *testing.B) {
			req := httptest.NewRequest("GET", "/api/admin/delivery-queue?source="+source, nil)
			calls.Store(0)
			var rec *httptest.ResponseRecorder
			for b.Loop() {
				rec = httptest.NewRecorder()
				a.handleAdminDeliveryQueue(rec, req)
				if rec.Code != 200 {
					b.Fatal(rec.Body.String())
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
			var page struct {
				Items      []AdminDeliveryQueueItem
				TotalCount int
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != id {
				b.Fatalf("page=%s err=%v", rec.Body.String(), err)
			}
		})
	}
}

func TestAdminDeliveryQueueScheduledIndexes(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	stamp := queueTimestamp(a.now())
	for _, name := range []string{"webhook", "telegram"} {
		where := " WHERE " + outboxScheduledWhere
		for _, plan := range []string{
			adminDeliveryQueuePlan(t, a, "SELECT COUNT(*) FROM (SELECT 1 FROM "+deliveryQueueTable(name)+where+" LIMIT ?) AS counted", stamp, deliveryQueueMaxScan+1),
			adminDeliveryQueuePlan(t, a, a.deliveryQueueSelect(name)+where+" ORDER BY updated_at DESC,id DESC LIMIT ?", stamp, stamp, 50),
		} {
			if !strings.Contains(plan, "idx_"+name+"_scheduled") || strings.Contains(plan, "TEMP B-TREE") {
				t.Errorf("%s scheduled plan: %s", name, plan)
			}
		}
	}
}

func TestAdminDeliveryQueueSMTPRejections(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	_, admin := loginTelegramTestAdmin(t, a)
	for range 2 {
		if err := a.migrateQueueLeases(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	const bad = "private@example.test"
	smtp.setRcptCode(bad, 550)
	smtp.setRcptCode("other@example.test", 553)
	if _, err := a.db.Exec("UPDATE send_queue SET recipients_json=? WHERE id=?", jsonEncode([]string{"ok@example.test", bad, "other@example.test"}), id); err != nil {
		t.Fatal(err)
	}
	a.processSendQueueItem(t.Context(), id)
	if status, _, _, _ := queueRow(t, a, id); status != "delivered" {
		t.Fatalf("partial delivery status=%s", status)
	}
	insertQueuedSendQueueRow(t, a, "clean")
	insertQueuedSendQueueRow(t, a, "rejected")
	if err := a.recordRejectedSendRecipients(t.Context(), sendQueueItem{ID: "rejected"}, map[string]string{bad: "sensitive reply"}); err != nil {
		t.Fatal(err)
	}
	stamp := queueTimestamp(a.now().Add(time.Minute))
	if _, err := a.db.Exec("UPDATE send_queue SET status='failed',updated_at=? WHERE id='rejected'", stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,recipient,status,reason,occurred_at,created_at) VALUES
 ('foreign','foreign','other','clean',?,'rejected','sensitive reply',?,?),('success','success','smtp','clean',?,'delivered','',?,?)`, bad, stamp, stamp, bad, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	// 不同队列可以使用相同 ID，通知不应命中 SMTP 回执。
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,'event','send.queued','','{}',?,?,?)`, id, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	const path = "/api/admin/delivery-queue?hasSmtpRejections="
	for _, tc := range []struct {
		query     string
		total     int
		kind, key string
		count     int
	}{
		{"true&status=delivered", 1, "send", id, 2},
		{"true&limit=1&page=1", 2, "send", "rejected", 1},
		{"true&limit=1&page=2", 2, "send", id, 2},
		{"true&queueId=" + id, 1, "send", id, 2},
		{"false&queueId=" + id, 1, "webhook", id, 0},
		{"false&queueType=send", 1, "send", "clean", 0},
		{"true&queueType=webhook", 0, "", "", 0},
	} {
		var raw json.RawMessage
		if code := admin.do("GET", path+tc.query, nil, &raw); code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.query, code, raw)
		}
		if strings.Contains(string(raw), "@example.test") || strings.Contains(string(raw), "sensitive reply") {
			t.Fatal("admin queue leaked SMTP recipient or reply")
		}
		var page struct {
			Items      []AdminDeliveryQueueItem
			TotalCount int
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != min(tc.total, 1) || page.TotalCount != tc.total {
			t.Fatalf("%s: %s", tc.query, raw)
		}
		if tc.total > 0 {
			if got := page.Items[0]; got.QueueType != tc.kind || got.ID != tc.key || got.SMTPRejectionCount != tc.count {
				t.Errorf("%s: %+v", tc.query, got)
			}
		}
	}
	if code := admin.do("GET", path+"bad", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("invalid filter status=%d", code)
	}
	plan := adminDeliveryQueuePlan(t, a, a.deliveryQueueSelect("send")+" WHERE id=?", id)
	if !strings.Contains(plan, "idx_delivery_events_smtp_rejected") || strings.Contains(plan, "SCAN delivery_events") {
		t.Errorf("rejection count plan=%s", plan)
	}
}

func TestAdminDeliveryQueueWebhookEventFilter(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	stamp := queueTimestamp(now)
	insertQueueRowForTest(t, a, "z", "queued", "YQ==", "", now)
	for _, tc := range []struct {
		id, event string
		attempts  int
	}{
		{"z", "delivery.rejected", 1}, {"b", "delivery.rejected", 10}, {"e", "delivery.delivered", 0}, {"a", "send.retry", 0}, {"r", "send.canceled", 0}, {"legacy", "private-address@example.test", 0},
	} {
		if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at)
 VALUES(?,?,?,'','{"data":"private-content"}',?,?,?,?)`, tc.id, "private-key-"+tc.id, tc.event, tc.attempts, stamp, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := a.migrateQueueLeases(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		query, ids string
		total      int
	}{
		{"webhookEvent=delivery.rejected&limit=1&page=2", "b", 2},
		{"queueType=webhook&webhookEvent=delivery.rejected&retryState=terminal", "b", 1},
		{"webhookEvent=delivery.rejected&queueId=z&minReadySeconds=0", "z", 1},
		{"webhookEvent=send.retry", "a", 1},
		{"webhookEvent=send.canceled", "r", 1},
		{"webhookEvent=delivery.delivered&status=failed", "", 0},
		{"queueId=legacy", "legacy", 1},
		{"limit=2&page=2", "r,legacy", 7},
	} {
		var raw json.RawMessage
		code := admin.do("GET", "/api/admin/delivery-queue?"+tc.query, nil, &raw)
		var page struct {
			TotalCount int
			Items      []struct{ ID, QueueType, WebhookEvent string }
		}
		if err := json.Unmarshal(raw, &page); err != nil || code != 200 || strings.Contains(string(raw), "private-") {
			t.Fatalf("%s code=%d err=%v body=%s", tc.query, code, err, raw)
		}
		var ids []string
		for _, item := range page.Items {
			ids = append(ids, item.ID)
			want := map[string]string{"z": "delivery.rejected", "b": "delivery.rejected", "a": "send.retry", "r": "send.canceled"}[item.ID]
			if item.QueueType != "webhook" || item.WebhookEvent != want {
				t.Errorf("%s item=%+v want event %q", tc.query, item, want)
			}
		}
		if strings.Join(ids, ",") != tc.ids || page.TotalCount != tc.total {
			t.Errorf("%s ids=%v total=%d", tc.query, ids, page.TotalCount)
		}
	}
	for _, q := range []string{"webhookEvent=send.unknown", "webhookEvent=bogus", "webhookEvent=delivery.fake", "webhookEvent=send.retry&queueType=send", "webhookEvent=send.retry&source=webmail"} {
		if code := admin.do("GET", "/api/admin/delivery-queue?"+q, nil, nil); code != 400 {
			t.Errorf("%s code=%d", q, code)
		}
	}
	plan := adminDeliveryQueuePlan(t, a, a.deliveryQueueSelect("webhook")+" WHERE event_type=? ORDER BY updated_at DESC,id DESC LIMIT ?", stamp, "delivery.rejected", 10)
	if !strings.Contains(plan, "idx_webhook_event_updated") || strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("event query plan: %s", plan)
	}
}

func TestAdminDeliveryQueueCountAndPageShareSnapshot(t *testing.T) {
	for _, filter := range []string{"queueType=send&limit=2", "queueType=all&limit=1&page=2"} {
		t.Run(filter, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			seedDueSendQueue(t, a, 4)
			// 第一个查询已读到两条 pending 项。另一个连接在分页查询前取消这两项。
			changed := false
			connector := &mailQueryConnector{inner: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
				if n != 2 {
					return
				}
				res, err := a.db.Exec("UPDATE send_queue SET status='canceled' WHERE status='queued'")
				if err != nil {
					t.Fatal(err)
				}
				if n, err := res.RowsAffected(); err != nil || n != 2 {
					t.Fatalf("canceled=%d err=%v", n, err)
				}
				changed = true
			}}
			reader := cloneTestApp(a)
			reader.db = sql.OpenDB(connector)
			defer reader.db.Close()
			reader.db.SetMaxOpenConns(1)
			read := func(total int, ids ...string) {
				t.Helper()
				w := httptest.NewRecorder()
				reader.handleAdminDeliveryQueue(w, httptest.NewRequest("GET", "/api/admin/delivery-queue?status=pending&"+filter, nil))
				var page struct {
					Items      []AdminDeliveryQueueItem
					TotalCount int
					HasMore    bool
				}
				if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != 200 || page.TotalCount != total || len(page.Items) != len(ids) || page.HasMore {
					t.Fatalf("code=%d total=%d items=%d more=%v err=%v", w.Code, page.TotalCount, len(page.Items), page.HasMore, err)
				}
				for i, id := range ids {
					if page.Items[i].ID != id || page.Items[i].Status != "pending" {
						t.Fatalf("item %d id=%q status=%q", i, page.Items[i].ID, page.Items[i].Status)
					}
				}
			}
			if strings.Contains(filter, "page=2") {
				read(2, "due-000002")
			} else {
				read(2, "due-000004", "due-000002")
			}
			if !changed {
				t.Fatal("concurrent cancellation did not run")
			}
			read(0)
		})
	}
}
