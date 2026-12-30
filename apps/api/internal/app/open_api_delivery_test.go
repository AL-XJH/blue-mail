package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestOpenAPISendListMatchesMixedDeliveryDetail(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	api := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "sends", []string{"messages:read"})}
	const sentID = "sent-mixed"
	const first, second = "first@example.org", "second@example.org"
	queueID, err := a.enqueueSend(context.Background(), sendQueueInput{UserID: box.UserID, MailboxID: box.ID, SentMessageID: sentID, MessageID: "<mixed@example.org>", Source: sendSourceOpenAPI, MailFrom: box.Address, HeaderFrom: box.Address, Recipients: []string{first, second}, MIMEBytes: []byte("Subject: mixed\r\n\r\ntext")})
	if err != nil || queueID == "" {
		t.Fatal(queueID, err)
	}
	now := a.now().UTC()
	receipt := func(provider, recipient, status string) {
		t.Helper()
		now = now.Add(time.Second)
		id := newID("dev")
		queue := queueID
		if provider == "local" {
			queue = ""
		}
		if _, err := a.db.Exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, id, provider, queue, sentID, "<mixed@example.org>", recipient, status, "", queueTimestamp(now), queueTimestamp(now)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string, recipients int) {
		t.Helper()
		var list struct{ Items []openAPISendStatus }
		var detail openAPISendStatus
		if code := api.do("GET", "/api/open/v1/send", nil, &list); code != 200 || len(list.Items) != 1 {
			t.Fatalf("list status=%d body=%+v", code, list)
		}
		if code := api.do("GET", "/api/open/v1/send/"+queueID, nil, &detail); code != 200 {
			t.Fatal("detail", code)
		}
		item := list.Items[0]
		if item.Status != want || detail.Status != want || len(item.RecipientStatuses) != recipients || !reflect.DeepEqual(item.RecipientStatuses, detail.RecipientStatuses) {
			t.Errorf("want %s with %d receipts, list=%s %+v detail=%s %+v", want, recipients, item.Status, item.RecipientStatuses, detail.Status, detail.RecipientStatuses)
		}
	}
	receipt("local", box.Address, "delivered")
	check("queued", 1)
	receipt("smtp", first, "delivered")
	check("partial", 2)
	receipt("smtp", second, "delivered")
	check("delivered", 3)
	receipt("local", box.Address, "failed")
	check("failed", 3)
	receipt("local", box.Address, "delivered")
	if _, err := a.db.Exec("UPDATE send_queue SET status='failed',attempt_count=max_attempts WHERE id=?", queueID); err != nil {
		t.Fatal(err)
	}
	check("failed", 3)
}

func TestOpenAPIDeliveryWebhookPreservesEnvelopeRecipient(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	const secret = "delivery-test-secret"
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1"; cfg.DeliveryWebhookSecret = secret })
	const recipient = "O'Brien@example.org"
	queueID, err := a.enqueueSend(context.Background(), sendQueueInput{
		UserID: box.UserID, MailboxID: box.ID, MessageID: "<external@example.org>", Source: sendSourceOpenAPI,
		MailFrom: box.Address, HeaderFrom: box.Address, Recipients: []string{recipient}, MIMEBytes: []byte("Subject: external\r\n\r\ntext"),
	})
	if err != nil || queueID == "" {
		t.Fatal(queueID, err)
	}
	now := a.now().UTC()
	event := func(id, address string) deliveryWebhookEvent {
		return deliveryWebhookEvent{ID: id, Provider: "relay", QueueID: queueID, Recipient: address, Status: "delivered", OccurredAt: now.Format(time.RFC3339Nano)}
	}
	type result struct{ Accepted, Skipped, Duplicates int }
	post := func(want int, events ...deliveryWebhookEvent) result {
		t.Helper()
		payload := map[string]any{"events": events}
		stamp := strconv.FormatInt(now.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(stamp + "." + jsonEncode(payload)))
		headers := map[string]string{"X-BlueMail-Timestamp": stamp, "X-BlueMail-Signature": "sha256=" + hex.EncodeToString(mac.Sum(nil))}
		var got result
		if code := admin.doWithHeaders("POST", "/api/open/v1/delivery-events", payload, headers, &got); code != want {
			t.Errorf("status=%d want=%d response=%+v", code, want, got)
		}
		return got
	}
	valid := event("valid", "o'brien@EXAMPLE.ORG")
	if got := post(200, event("different", "obrien@example.org"), valid, valid); got != (result{Accepted: 1, Skipped: 1, Duplicates: 1}) {
		t.Errorf("unexpected result %+v", got)
	}
	post(400, event("rolled-back", recipient), event("malformed", "O'Br\r\nien@example.org"))
	var count int
	var address string
	if err := a.db.QueryRow("SELECT COUNT(*),COALESCE(MIN(recipient),'') FROM delivery_events WHERE queue_id=?", queueID).Scan(&count, &address); err != nil || count != 1 || address != recipient {
		t.Fatalf("count=%d recipient=%q err=%v", count, address, err)
	}
}

func TestOpenAPIDeliveryWebhookRequiresCompleteBatch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	const secret = "test-delivery-secret"
	a.updateConfig(func(c *Config) { c.DeliveryWebhookSecret = secret; c.SMTPHost = "127.0.0.1" })
	_, box := defaultAdminUserAndMailbox(t, a)
	const recipient = "test@example.org"
	id, err := a.enqueueSend(t.Context(), sendQueueInput{UserID: box.UserID, MailboxID: box.ID, MessageID: "<batch@example.org>", Source: sendSourceOpenAPI, MailFrom: box.Address, HeaderFrom: box.Address, Recipients: []string{recipient}, MIMEBytes: []byte("Subject: batch\r\n\r\ntext")})
	if err != nil || id == "" {
		t.Fatal(id, err)
	}
	now := a.now().UTC()
	stamp := strconv.FormatInt(now.Unix(), 10)
	for _, tc := range []struct {
		name, at, tail string
		want           int
	}{
		{"second document", now.Format(time.RFC3339Nano), " {}", 400},
		{"trailing text", now.Format(time.RFC3339Nano), " broken", 400},
		{"zero instant", "0001-01-01T00:00:00Z", "", 400},
		{"UTC year overflow", "9999-12-31T23:59:59-01:00", "", 400},
		{"UTC year underflow", "0000-01-01T00:00:00+01:00", "", 400},
		{"extension and whitespace", now.Format(time.RFC3339Nano), " \n", 200},
	} {
		body := jsonEncode(map[string]any{"providerExtension": true, "events": []deliveryWebhookEvent{{ID: tc.name, Provider: "relay", QueueID: id, Recipient: recipient, Status: "delivered", OccurredAt: tc.at}}}) + tc.tail
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(stamp + "." + body))
		r := httptest.NewRequest("POST", "/api/open/v1/delivery-events", strings.NewReader(body))
		r.Header.Set("X-BlueMail-Timestamp", stamp)
		r.Header.Set("X-BlueMail-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		a.handleOpenAPIDeliveryWebhook(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: status=%d want=%d", tc.name, w.Code, tc.want)
		}
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM delivery_events WHERE queue_id=?", id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("stored=%d err=%v", count, err)
	}
}

func TestOpenAPIDeliveryOutboxPreservesEventPairs(t *testing.T) {
	a, events := deliveryBatchFixture(t, 3)
	a.updateConfig(func(c *Config) { c.StatusWebhookURL = "https://hooks.example.test/status" })
	events[0].Provider, events[0].ID = "relay:west", "123"
	events[1].Provider, events[1].ID = "relay", "west:123"
	events[2].Provider, events[2].ID = strings.Repeat("a", 80), strings.Repeat("b", 200)
	if got := submitDeliveryBatch(t, a, events, 200); got != (deliveryBatchResult{Accepted: 3}) {
		t.Fatal(got)
	}
	if got := submitDeliveryBatch(t, a, events, 200); got != (deliveryBatchResult{Duplicates: 3}) {
		t.Fatal(got)
	}
	var count, longest int
	if err := a.db.QueryRow("SELECT COUNT(*), MAX(LENGTH(event_key)) FROM status_webhook_outbox WHERE event_type='delivery.delivered'").Scan(&count, &longest); err != nil || count != 3 || longest > 255 {
		t.Fatalf("notifications=%d longest key=%d err=%v", count, longest, err)
	}
}

func TestOpenAPIDeliveryWebhookQueueSelectionOnTimestampTie(t *testing.T) {
	a, events := deliveryBatchFixture(t, 4)
	const first, newest = "entry-000001", "entry-000003"
	const tiedAt, olderAt = "2026-01-01T00:00:01.000000000Z", "2026-01-01T00:00:00.000000000Z"
	// The same RFC Message-ID can appear under different send sources.
	for _, row := range []struct{ id, source, stamp string }{
		{first, sendSourceWebmail, tiedAt},
		{"entry-000002", sendSourceSubmission, tiedAt},
		{newest, sendSourceOpenAPI, tiedAt},
		{"entry-000004", sendSourceRuleForward, olderAt},
	} {
		if _, err := a.db.Exec("UPDATE send_queue SET sent_message_id='sent-1',message_id='<m1@example.test>',source=?,created_at=? WHERE id=?", row.source, row.stamp, row.id); err != nil {
			t.Fatal(err)
		}
	}
	events = events[:3]
	events[0].QueueID, events[0].MessageID = "", "sent-1"
	events[1].QueueID, events[1].RFCMessageID = "", "<m1@example.test>"
	events[2].QueueID = first
	reads := countMailQueries(t, a)
	if got := submitDeliveryBatch(t, a, events, 200); got.Accepted != len(events) {
		t.Fatalf("accepted %d events, want %d", got.Accepted, len(events))
	}
	if got := reads.Load(); got != 3 {
		t.Errorf("delivery webhook made %d reads, want one queue prefetch and two fallback lookups", got)
	}
	for i, want := range []string{newest, newest, first} {
		var got string
		if err := a.db.QueryRow("SELECT queue_id FROM delivery_events WHERE provider=? AND external_id=?", events[i].Provider, events[i].ID).Scan(&got); err != nil || got != want {
			t.Errorf("event %d: queue %q, want %q, error %v", i, got, want, err)
		}
	}
}
