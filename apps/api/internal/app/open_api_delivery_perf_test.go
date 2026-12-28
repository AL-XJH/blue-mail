package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

type deliveryBatchResult struct{ Accepted, Skipped, Duplicates int }

func deliveryBatchFixture(tb testing.TB, n int) (*App, []deliveryWebhookEvent) {
	tb.Helper()
	a, _, _ := seedQueuePage(tb, n, 32)
	a.updateConfig(func(c *Config) { c.DeliveryWebhookSecret = randomToken() })
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	events := make([]deliveryWebhookEvent, n)
	for i := range events {
		events[i] = deliveryWebhookEvent{ID: fmt.Sprint(i + 1), Provider: "relay", QueueID: fmt.Sprintf("entry-%06d", i+1), Recipient: "TO@example.test", Status: "delivered", OccurredAt: queueTimestamp(now)}
	}
	return a, events
}

func submitDeliveryBatch(tb testing.TB, a *App, events []deliveryWebhookEvent, want int) deliveryBatchResult {
	tb.Helper()
	body := jsonEncode(map[string]any{"events": events})
	stamp := strconv.FormatInt(a.now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(a.config().DeliveryWebhookSecret))
	mac.Write([]byte(stamp + "." + body))
	r := httptest.NewRequest("POST", "/api/open/v1/delivery-events", strings.NewReader(body))
	r.Header.Set("X-BlueMail-Timestamp", stamp)
	r.Header.Set("X-BlueMail-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	a.handleOpenAPIDeliveryWebhook(w, r)
	var result deliveryBatchResult
	if w.Code != want || want == 200 && json.Unmarshal(w.Body.Bytes(), &result) != nil {
		tb.Fatalf("status %d, want %d", w.Code, want)
	}
	return result
}

func BenchmarkOpenAPIDeliveryBatch(b *testing.B) {
	a, events := deliveryBatchFixture(b, 100)
	reads := countMailQueries(b, a)
	for b.Loop() {
		if got := submitDeliveryBatch(b, a, events, 200); got.Accepted != 100 {
			b.Fatal(got)
		}
		b.StopTimer()
		if _, err := a.db.Exec("DELETE FROM delivery_events"); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(reads.Load())/float64(b.N), "reads/op")
}

func TestOpenAPIDeliveryBatch(t *testing.T) {
	a, events := deliveryBatchFixture(t, 100)
	reads := countMailQueries(t, a)
	events[0].QueueID = " " + events[0].QueueID + " "
	events[1].MessageID = "sent-1"
	events[2].RFCMessageID = "<m1@example.test>"
	events[3].Recipient = "other@example.test"
	events[4].QueueID = "missing"
	events[4].MessageID = "sent-5"
	events[5] = events[0]
	if got := submitDeliveryBatch(t, a, events, 200); got != (deliveryBatchResult{95, 4, 1}) || reads.Load() != 1 {
		t.Fatal(got, reads.Load())
	}
	if got := submitDeliveryBatch(t, a, events, 200); got != (deliveryBatchResult{0, 4, 96}) {
		t.Fatal(got)
	}
	// Without a queue ID, resolve the newest send by the strongest available identifier.
	events[1].QueueID = ""
	events[1].MessageID = "sent-2"
	events[2].QueueID = ""
	events[2].RFCMessageID = "<m3@example.test>"
	events[3].Status = "invalid"
	submitDeliveryBatch(t, a, events[1:4], 400)
	if got := submitDeliveryBatch(t, a, events[1:3], 200); got != (deliveryBatchResult{Accepted: 2}) {
		t.Fatal(got)
	}
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM delivery_events WHERE recipient='to@example.test' AND queue_id=printf('entry-%06d',CAST(external_id AS INTEGER))`).Scan(&n); err != nil || n != 97 {
		t.Fatal(n, err)
	}
}

func seedSendReceiptHistory(tb testing.TB, history int) (*App, *User, string) {
	tb.Helper()
	a, user, path := seedQueuePage(tb, 31, 32)
	if _, err := a.db.Exec("UPDATE send_queue SET sent_message_id='' WHERE id='entry-000030'"); err != nil {
		tb.Fatal(err)
	}
	// One row can qualify for both lookup types. Queue-only sends can have
	// their own receipts and message-based sends can have queue-less receipts.
	if _, err := a.db.Exec(`WITH RECURSIVE history(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM history WHERE n<?)
 INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,recipient,status,reason,occurred_at,created_at)
 SELECT printf('%s-%06d',sq.id,n),printf('%s-%06d',sq.id,n),'relay',
 CASE WHEN sq.id='entry-000031' AND n%2=1 THEN '' ELSE sq.id END,
 CASE WHEN sq.id='entry-000030' AND n%2=1 THEN 'sent-31' ELSE sq.sent_message_id END,
 'to@example.test', CASE WHEN n=? THEN 'delivered' ELSE 'deferred' END,?,
 '2026-01-01T00:00:00.000000000Z','' FROM send_queue sq CROSS JOIN history`, history, history, strings.Repeat("r", 512)); err != nil {
		tb.Fatal(err)
	}
	return a, user, strings.Replace(path, "/api/mail/send-queue", "/api/open/v1/send", 1) + "&limit=30"
}

func BenchmarkOpenAPISendReceiptHistory(b *testing.B) {
	for _, history := range []int{1, 300} {
		b.Run(fmt.Sprintf("history-%d", history), func(b *testing.B) {
			a, user, path := seedSendReceiptHistory(b, history)
			req := benchHandlerReq(b, user, path)
			reads := countMailQueries(b, a)
			b.ReportAllocs()
			for b.Loop() {
				w := httptest.NewRecorder()
				a.handleOpenAPIListSends(w, req)
				if w.Code != 200 {
					b.Fatal(w.Code)
				}
			}
			b.ReportMetric(float64(reads.Load())/float64(b.N), "reads/op")
		})
	}
}

func TestOpenAPISendReceiptHistory(t *testing.T) {
	a, user, path := seedSendReceiptHistory(t, 4)
	if _, err := a.db.Exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,recipient,status,reason,occurred_at,created_at)
 VALUES ('extra','extra','relay','entry-000031','sent-31','TO@example.test','deferred','case variant','2026-01-01T00:00:00.000000000Z','')`); err != nil {
		t.Fatal(err)
	}
	reads := countMailQueries(t, a)
	w := httptest.NewRecorder()
	a.handleOpenAPIListSends(w, benchHandlerReq(t, user, path))
	var result struct {
		Items      []openAPISendStatus
		NextCursor string
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Items) != 30 || result.NextCursor == "" || reads.Load() != 2 {
		t.Fatalf("status=%d items=%d reads=%d", w.Code, len(result.Items), reads.Load())
	}
	for i, item := range result.Items {
		statuses := item.RecipientStatuses
		if item.QueueID != fmt.Sprintf("entry-%06d", 31-i) || len(statuses) == 0 || statuses[len(statuses)-1].Recipient != "to@example.test" || statuses[len(statuses)-1].Status != "delivered" {
			t.Fatalf("unexpected receipt at %d: %+v", i, statuses)
		}
		if i == 0 {
			if len(statuses) != 2 || statuses[0].Recipient != "TO@example.test" || statuses[0].Reason != "case variant" {
				t.Fatal(statuses)
			}
		} else if len(statuses) != 1 {
			t.Fatal(statuses)
		}
	}
	// A receipt matching both lookup types must remain eligible in each branch,
	// even though another matching receipt wins the message lookup above.
	rows, err := a.latestSendReceiptRows(t.Context(), []string{"sent-31"}, []string{"entry-000030"})
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		count++
	}
	if err := rows.Err(); err != nil || count != 3 {
		t.Fatalf("returned %d receipt rows, want 3: %v", count, err)
	}
}
