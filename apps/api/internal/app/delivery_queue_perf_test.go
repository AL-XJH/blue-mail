package app

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAdminDeliveryQueueListUsesTwoSQLCalls(t *testing.T) {
	a := newTelegramTestApp(t)
	calls := countDeliverySQL(t, a)
	for _, query := range []string{"", "?queueType=send", "?queueType=telegram&status=failed&page=2&limit=25"} {
		calls.Store(0)
		req := httptest.NewRequest("GET", "/api/admin/delivery-queue"+query, nil)
		recorder := httptest.NewRecorder()
		a.handleAdminDeliveryQueue(recorder, req)
		if recorder.Code != 200 || calls.Load() != 2 {
			t.Fatalf("query %q: status=%d sql=%d body=%s", query, recorder.Code, calls.Load(), recorder.Body.String())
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
