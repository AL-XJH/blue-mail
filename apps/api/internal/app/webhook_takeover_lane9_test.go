package app

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 第一次 HTTP 请求还在等待响应时推进时钟，让第二个 worker 接管。
// 旧请求迟到的成功不能清掉新退避，迟到的失败也不能覆盖新成功。
func TestLane9StatusWebhookTakeoverDuringHTTP(t *testing.T) {
	for _, tc := range []struct {
		name             string
		manual           bool
		oldCode, newCode int
	}{
		{"automatic", false, http.StatusNoContent, http.StatusServiceUnavailable},
		{"admin-after-final-attempt", true, http.StatusBadRequest, http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, id := queueFixture(t, startQueueFakeSMTP(t))
			a.processSendQueueItem(t.Context(), id)
			server, admin := testServerClient(t, a)
			start := a.now().UTC().Truncate(time.Second)
			a.setNow(func() time.Time { return start })
			secret := newID("test")
			var calls atomic.Int32
			entered := make(chan struct{})
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			var eventID string
			var payload []byte
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				data, err := io.ReadAll(r.Body)
				stamp := r.Header.Get("X-BlueMail-Timestamp")
				mac := hmac.New(sha256.New, []byte(secret))
				mac.Write([]byte(stamp + "."))
				mac.Write(data)
				if err != nil || r.Method != "POST" || stamp != strconv.FormatInt(a.now().Unix(), 10) || r.Header.Get("X-BlueMail-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
					t.Errorf("invalid signed request on attempt %d", n)
				}
				if r.Header.Get("X-BlueMail-Webhook-Id") != eventID || !bytes.Equal(data, payload) {
					t.Errorf("webhook identity or payload changed on attempt %d", n)
				}
				switch n {
				case 1:
					close(entered)
					<-release
					w.WriteHeader(tc.oldCode)
				case 2:
					w.Header().Set("Retry-After", "300")
					w.WriteHeader(tc.newCode)
				default:
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer receiver.Close()
			a.updateConfig(func(c *Config) {
				c.DeliveryWebhookSecret = newID("test")
				c.StatusWebhookURL = receiver.URL
				c.StatusWebhookSecret = secret
				c.StatusWebhookAllowPrivateHosts = true
			})
			event := deliveryWebhookEvent{ID: "final", Provider: "relay", QueueID: id, Recipient: "ok@example.test", Status: "delivered", OccurredAt: start.Format(time.RFC3339)}
			rec := httptest.NewRecorder()
			server.Config.Handler.ServeHTTP(rec, lane9ReceiptRequest(a, event))
			if rec.Code != http.StatusOK {
				t.Fatalf("receipt status=%d", rec.Code)
			}
			if err := a.db.QueryRow("SELECT id,payload_json FROM status_webhook_outbox WHERE event_type='delivery.delivered'").Scan(&eventID, &payload); err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				ID, Type string
				Data     DeliveryEvent
			}
			if err := json.Unmarshal(payload, &envelope); err != nil || envelope.ID != eventID || envelope.Type != "delivery.delivered" || envelope.Data.QueueID != id || envelope.Data.ExternalID != event.ID {
				t.Fatal("wrong receipt in outbox")
			}
			attempts := 1
			if tc.manual {
				attempts = statusWebhookMaxAttempts
				if _, err := a.db.Exec("UPDATE status_webhook_outbox SET attempt_count=? WHERE id=?", attempts-1, eventID); err != nil {
					t.Fatal(err)
				}
			}
			item := func() AdminDeliveryQueueItem {
				t.Helper()
				var page struct{ Items []AdminDeliveryQueueItem }
				if code := admin.do("GET", "/api/admin/delivery-queue?webhookEvent=delivery.delivered&queueId="+eventID, nil, &page); code != 200 || len(page.Items) != 1 || page.Items[0].ID != eventID {
					t.Fatalf("admin status=%d rows=%d", code, len(page.Items))
				}
				return page.Items[0]
			}
			done := make(chan error, 1)
			go func() { done <- a.processDueStatusWebhooks(t.Context()); close(done) }()
			defer func() { unblock(); <-done }()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("worker stopped before POST: %v", err)
			case <-time.After(3 * time.Second):
				t.Fatal("missing first POST")
			}
			path := "/api/admin/delivery-queue/webhook/" + eventID
			if got := item(); got.AttemptCount != attempts || !got.InFlight || got.Retryable || got.Cancelable || got.DeliveryState != "in_flight" {
				t.Fatalf("active=%+v", got)
			}
			if code := admin.do("DELETE", path, nil, nil); code != http.StatusConflict {
				t.Fatalf("cancel during POST=%d", code)
			}
			poll := func(at time.Time, want int32) {
				t.Helper()
				a.setNow(func() time.Time { return at })
				if err := a.processDueStatusWebhooks(t.Context()); err != nil {
					t.Fatal(err)
				}
				if calls.Load() != want {
					t.Fatalf("at %s got %d posts, want %d", at, calls.Load(), want)
				}
			}
			expiry := start.Add(outboxLeaseDuration)
			poll(expiry.Add(-time.Nanosecond), 1)
			if tc.manual {
				poll(expiry, 1)
				if got := item(); got.Status != "failed" || !got.Retryable || got.InFlight {
					t.Fatalf("expired=%+v", got)
				}
				if code := admin.do("POST", path+"/retry", nil, nil); code != http.StatusOK {
					t.Fatalf("manual retry=%d", code)
				}
			}
			poll(expiry, 2)
			replacement := item()
			unblock()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if got := item(); got != replacement {
				t.Fatalf("stale response changed queue: %+v -> %+v", replacement, got)
			}
			finalAttempts := 1
			if !tc.manual {
				if replacement.DeliveryState != "backoff" || replacement.AttemptCount != 2 || replacement.NextAttemptInSeconds != 300 || replacement.LastError == "" {
					t.Fatalf("backoff=%+v", replacement)
				}
				due := expiry.Add(5 * time.Minute)
				poll(due.Add(-time.Nanosecond), 2)
				poll(due, 3)
				finalAttempts = 3
			}
			if got := item(); got.Status != "delivered" || got.AttemptCount != finalAttempts || got.LastError != "" || got.DeliveredAt == "" || got.Retryable || got.Cancelable || got.InFlight {
				t.Fatalf("final=%+v", got)
			}
			poll(expiry.Add(time.Hour), calls.Load())
		})
	}
}
