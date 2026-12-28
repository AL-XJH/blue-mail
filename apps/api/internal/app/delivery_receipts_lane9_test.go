package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func lane9ReceiptRequest(a *App, events ...deliveryWebhookEvent) *http.Request {
	body := jsonEncode(map[string]any{"events": events})
	stamp := strconv.FormatInt(a.now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(a.config().DeliveryWebhookSecret))
	mac.Write([]byte(stamp + "." + body))
	req := httptest.NewRequest("POST", "/api/open/v1/delivery-events", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-BlueMail-Timestamp", stamp)
	req.Header.Set("X-BlueMail-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return req
}

func TestLane9ConcurrentReceiptsAcrossSendAndWebhookViews(t *testing.T) {
	a, id := queueFixture(t, startQueueFakeSMTP(t))
	a.processSendQueueItem(t.Context(), id)
	if state, n, _, _ := queueRow(t, a, id); state != "delivered" || n != 1 {
		t.Fatalf("SMTP state=%s attempts=%d", state, n)
	}
	server, admin := testServerClient(t, a)
	api := &testClient{t: t, server: server, bearer: createTestAPITokenWithScopes(t, admin, "receipts", []string{"messages:read"})}
	a.updateConfig(func(c *Config) {
		c.DeliveryWebhookSecret = newID("test")
		c.StatusWebhookURL = "https://receiver.example.test"
	})
	now := a.now().UTC().Truncate(time.Second)
	latest := deliveryWebhookEvent{Provider: "relay:west", ID: "42", QueueID: id, Recipient: "OK@example.test", Status: "delivered", OccurredAt: now.Format(time.RFC3339Nano)}
	older := deliveryWebhookEvent{Provider: "relay", ID: "42", RFCMessageID: "<queue-fault@example.test>", Recipient: "ok@example.test", Status: "deferred", OccurredAt: now.Add(-time.Nanosecond).Format(time.RFC3339Nano)}
	// 同一批尾部的非法事件应连同已写的回执和推送一起回滚。
	invalid := older
	invalid.Status = "invalid"
	w := httptest.NewRecorder()
	server.Config.Handler.ServeHTTP(w, lane9ReceiptRequest(a, latest, invalid))
	var events, pushes int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM delivery_events),(SELECT COUNT(*) FROM status_webhook_outbox)").Scan(&events, &pushes); err != nil || w.Code != http.StatusBadRequest || events != 0 || pushes != 0 {
		t.Fatalf("rollback status=%d events=%d pushes=%d err=%v", w.Code, events, pushes, err)
	}
	// 两个并发请求用不同标识重放同一条回执。另一家提供方复用事件 ID，晚到的旧回执只进入历史。
	replay := latest
	replay.QueueID = ""
	replay.RFCMessageID = older.RFCMessageID
	replay.Provider = strings.ToUpper(latest.Provider)
	unmatched := latest
	unmatched.ID = "missing"
	unmatched.RFCMessageID = "<different@example.test>"
	start := make(chan struct{})
	done := make(chan *httptest.ResponseRecorder, 2)
	for _, req := range []*http.Request{lane9ReceiptRequest(a, latest, unmatched), lane9ReceiptRequest(a, replay, unmatched)} {
		go func() { rec := httptest.NewRecorder(); <-start; server.Config.Handler.ServeHTTP(rec, req); done <- rec }()
	}
	close(start)
	type counts struct{ Accepted, Duplicates, Skipped int }
	decode := func(rec *httptest.ResponseRecorder) counts {
		t.Helper()
		var c counts
		if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("receipt response=%d err=%v", rec.Code, err)
		}
		return c
	}
	left, right := decode(<-done), decode(<-done)
	if left.Skipped != 1 || right.Skipped != 1 || left.Accepted+right.Accepted != 1 || left.Duplicates+right.Duplicates != 1 {
		t.Fatalf("receipts=%+v %+v", left, right)
	}
	w = httptest.NewRecorder()
	server.Config.Handler.ServeHTTP(w, lane9ReceiptRequest(a, older, latest))
	if got := decode(w); got != (counts{Accepted: 1, Duplicates: 1}) {
		t.Fatalf("late batch=%+v", got)
	}
	path := "/api/open/v1/send/" + id
	var history struct{ DeliveryEvents []DeliveryEvent }
	if code := api.do("GET", path+"/events", nil, &history); code != 200 || len(history.DeliveryEvents) != 2 {
		t.Fatalf("history status=%d rows=%d", code, len(history.DeliveryEvents))
	}
	for i, want := range []deliveryWebhookEvent{older, latest} {
		got := history.DeliveryEvents[i]
		if got.ExternalID != want.ID || got.QueueID != id || got.Provider != want.Provider || got.Recipient != "ok@example.test" || got.Status != want.Status || got.OccurredAt.Format(time.RFC3339Nano) != want.OccurredAt {
			t.Fatalf("history row %d = %+v", i, got)
		}
		var page struct {
			Items      []AdminDeliveryQueueItem
			TotalCount int
		}
		event := "delivery." + want.Status
		if code := admin.do("GET", "/api/admin/delivery-queue?webhookEvent="+event, nil, &page); code != 200 || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].WebhookEvent != event || page.Items[0].DeliveryState != "ready" {
			t.Fatalf("%s status=%d pushes=%d", event, code, page.TotalCount)
		}
	}
	var detail openAPISendStatus
	var list struct{ Items []openAPISendStatus }
	if api.do("GET", path, nil, &detail) != 200 || api.do("GET", "/api/open/v1/send", nil, &list) != 200 || len(list.Items) != 1 {
		t.Fatal("send views unavailable")
	}
	for _, got := range []openAPISendStatus{detail, list.Items[0]} {
		if got.QueueID != id || got.Status != "delivered" || len(got.RecipientStatuses) != 1 {
			t.Fatalf("status=%s recipients=%d", got.Status, len(got.RecipientStatuses))
		}
		r := got.RecipientStatuses[0]
		if r.Provider != latest.Provider || r.Status != latest.Status || r.Recipient != "ok@example.test" || !r.OccurredAt.Equal(now) {
			t.Fatalf("stale receipt=%+v", r)
		}
	}
}
