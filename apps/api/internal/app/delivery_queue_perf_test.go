package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAdminDeliveryQueueListSkipsEmptyPageQuery(t *testing.T) {
	a := newTelegramTestApp(t)
	calls := countDeliverySQL(t, a)
	seedDueSendQueue(t, a, 1)
	for _, tc := range []struct {
		query            string
		total, size, sql int
	}{
		{"", 1, 1, 2},
		{"?queueType=send", 1, 1, 2},
		{"?page=2&limit=1", 1, 0, 1},
		{"?queueType=telegram&status=failed&page=2&limit=25", 0, 0, 1},
		{"?status=delivered", 0, 0, 1},
	} {
		calls.Store(0)
		req := httptest.NewRequest("GET", "/api/admin/delivery-queue"+tc.query, nil)
		recorder := httptest.NewRecorder()
		a.handleAdminDeliveryQueue(recorder, req)
		var page struct {
			Items              []AdminDeliveryQueueItem
			TotalCount         int
			HasMore, Truncated bool
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil || recorder.Code != 200 || calls.Load() != int64(tc.sql) || page.TotalCount != tc.total || page.Items == nil || len(page.Items) != tc.size || page.HasMore || page.Truncated {
			t.Fatalf("query %q: status=%d sql=%d body=%s err=%v", tc.query, recorder.Code, calls.Load(), recorder.Body.String(), err)
		}
	}
	calls.Store(0)
	req := httptest.NewRequest("GET", "/api/admin/delivery-queue?page=999999999999999999999", nil)
	recorder := httptest.NewRecorder()
	a.handleAdminDeliveryQueue(recorder, req)
	if recorder.Code != 400 || calls.Load() != 0 {
		t.Fatalf("overflow page: status=%d sql=%d", recorder.Code, calls.Load())
	}
}

func BenchmarkAdminDeliveryQueueList(b *testing.B) {
	a := benchNewApp(b)
	stopTestWorkers(a)
	var userID, mailboxID string
	if err := a.db.QueryRow(`SELECT u.id,m.id FROM users u JOIN mailboxes m ON m.user_id=u.id ORDER BY m.created_at LIMIT 1`).Scan(&userID, &mailboxID); err != nil {
		b.Fatal(err)
	}
	tx, err := a.db.BeginTx(b.Context(), nil)
	if err != nil {
		b.Fatal(err)
	}
	for i := range 3000 {
		stamp := queueTimestamp(a.now().Add(-time.Duration(i) * time.Second))
		if _, err := tx.ExecContext(b.Context(), `INSERT INTO send_queue(id,user_id,mailbox_id,source,mail_from,header_from,recipients_json,mime_base64,status,attempt_count,max_attempts,next_attempt_at,last_error,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, fmt.Sprintf("bench-queue-%04d", i), userID, mailboxID, "webmail", "a@example.test", "a@example.test", `[]`, "", "queued", 0, 5, stamp, "", stamp, stamp); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	calls := countDeliverySQL(b, a)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		req := httptest.NewRequest("GET", "/api/admin/delivery-queue?limit=50&page=20", nil)
		recorder := httptest.NewRecorder()
		a.handleAdminDeliveryQueue(recorder, req)
		if recorder.Code != 200 {
			b.Fatalf("list status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

// Exercise both the bounded count and the ordered list with a single matching
// task per channel, including a legacy whole-second timestamp.
func BenchmarkAdminDeliveryQueueSchedule(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	now := a.now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	seedDueSendQueue(b, a, 10000)
	for _, stmt := range []string{
		"INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at) SELECT id,id,'send.queued',mailbox_id,'{}',next_attempt_at,created_at,updated_at FROM send_queue",
		"INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) SELECT id,id,user_id,mailbox_id,'msg','rule','{}',next_attempt_at,created_at,updated_at FROM send_queue",
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			b.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, query string
		first, rest time.Duration
		total       int
	}{
		{"empty", "deliveryState=ready", time.Hour, time.Hour, 0},
		{"overdue", "minReadySeconds=60", -time.Minute, time.Hour, 3},
		{"backoff", "deliveryState=backoff", time.Second, -time.Hour, 3},
	} {
		for _, name := range []string{"send", "webhook", "telegram"} {
			if _, err := a.db.Exec("UPDATE "+deliveryQueueTable(name)+" SET next_attempt_at=CASE WHEN id='due-000001' THEN ? ELSE ? END", now.Add(tc.first).Format(time.RFC3339), queueTimestamp(now.Add(tc.rest))); err != nil {
				b.Fatal(err)
			}
		}
		b.Run(tc.name, func(b *testing.B) {
			req := httptest.NewRequest("GET", "/api/admin/delivery-queue?"+tc.query, nil)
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
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.TotalCount != tc.total || len(page.Items) != tc.total || page.Items == nil {
				b.Fatalf("total=%d items=%d err=%v", page.TotalCount, len(page.Items), err)
			}
		})
	}
}

func TestAdminDeliveryQueueScheduleIndex(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC()
	for _, name := range []string{"send", "telegram", "webhook"} {
		for _, state := range []string{"ready", "backoff"} {
			where, args := deliveryQueueStateWhere(name, state, now, -1)
			for _, list := range []bool{false, true} {
				query := "SELECT 1 FROM " + deliveryQueueTable(name) + " WHERE " + where + " LIMIT ?"
				params := append(args, deliveryQueueMaxScan+1)
				if list {
					query = a.deliveryQueueSelect(name) + " WHERE " + where + " ORDER BY updated_at DESC,id DESC LIMIT ?"
					params = append(args, 50)
					if name != "send" {
						params = append([]any{queueTimestamp(now)}, params...)
					}
				}
				rows, err := a.db.Query("EXPLAIN QUERY PLAN "+query, params...)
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
				if !strings.Contains(plan, "next_attempt_at<?") && !strings.Contains(plan, "next_attempt_at>?") {
					t.Errorf("%s %s list=%t: %s", name, state, list, plan)
				}
			}
		}
	}
}

func BenchmarkAdminDeliveryQueueScheduledSend(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedDueSendQueue(b, a, 10001)
	if _, err := a.db.Exec("UPDATE send_queue SET status='failed',last_error=CASE WHEN id='due-010001' THEN '' ELSE ? END", unknownDeliveryReason); err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/admin/delivery-queue?queueType=send&retryState=scheduled", nil)
	calls.Store(0)
	var rec *httptest.ResponseRecorder
	for b.Loop() {
		rec = httptest.NewRecorder()
		a.handleAdminDeliveryQueue(rec, req)
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	var page struct {
		Items      []AdminDeliveryQueueItem
		TotalCount int
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != "due-010001" {
		b.Fatalf("status=%d count=%d err=%v", rec.Code, page.TotalCount, err)
	}
}

func TestAdminDeliveryQueueScheduledSendBoundary(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	horizon := now.Add(sendQueueTerminalAttemptHorizon)
	seedDueSendQueue(t, a, 6)
	if _, err := a.db.Exec(`UPDATE send_queue SET status='failed',
 next_attempt_at=CASE id WHEN 'due-000001' THEN ? WHEN 'due-000002' THEN ? ELSE ? END,
 delivered_at=CASE WHEN id='due-000003' THEN ? END,
 attempt_count=CASE WHEN id='due-000004' THEN max_attempts ELSE 1 END,
 last_error=CASE WHEN id='due-000005' THEN ? ELSE '' END`,
		horizon.Format(time.RFC3339), queueTimestamp(horizon.Add(time.Nanosecond)), queueTimestamp(horizon), queueTimestamp(now), interruptedFinalReason); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/admin/delivery-queue?queueType=send&retryState=scheduled&status=failed", nil)
	rec := httptest.NewRecorder()
	a.handleAdminDeliveryQueue(rec, req)
	var page struct {
		Items      []AdminDeliveryQueueItem
		TotalCount int
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || page.TotalCount != 2 || len(page.Items) != 2 || page.Items[0].ID != "due-000006" || page.Items[1].ID != "due-000001" {
		t.Fatalf("status=%d page=%s err=%v", rec.Code, rec.Body, err)
	}
	for _, query := range []string{"SELECT 1 FROM send_queue WHERE " + deliveryQueueScheduledSend + " LIMIT ?", a.deliveryQueueSelect("send") + " WHERE " + deliveryQueueScheduledSend + " ORDER BY updated_at DESC,id DESC LIMIT ?"} {
		plan := adminDeliveryQueuePlan(t, a, query, queueTimestamp(horizon.Add(time.Second)), strings.TrimSuffix(queueTimestamp(horizon), "Z"), 50)
		if !strings.Contains(plan, "idx_send_queue_auto_retry_due") || !strings.Contains(plan, "next_attempt_at<?") {
			t.Errorf("scheduled send plan: %s", plan)
		}
	}
}
