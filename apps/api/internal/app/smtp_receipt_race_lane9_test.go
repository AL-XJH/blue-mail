package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

// 中继在 DATA 的最终应答前发出第一人的回执，另一人 RCPT 暂时失败。
// 重放 API 请求不能重新发送第一人，第二次投递也不能抹掉前一次的回执。
func TestLane9EarlyDeliveryReceiptSurvivesDeferredRetry(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) {
		c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false
		c.DeliveryWebhookSecret = newID("test")
	})
	api := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "receipt-race", []string{"messages:send", "messages:read", "messages:manage"})}
	const first, later = "first@example.test", "later@example.test"
	smtp.setRcptCode(later, 451)
	payload := map[string]any{"mailboxId": box.ID, "to": []string{first, later}, "subject": "receipt before DATA reply", "text": "one per recipient"}
	headers := map[string]string{"Idempotency-Key": "receipt-before-reply"}
	submit := func(want int) openAPISendStatus {
		t.Helper()
		var result openAPISendStatus
		if code := api.doWithHeaders("POST", "/api/open/v1/send", payload, headers, &result); code != want {
			t.Fatalf("submit status=%d want %d", code, want)
		}
		return result
	}
	sent := submit(http.StatusCreated)
	if sent.QueueID == "" || sent.MessageID == "" || sent.Status != "queued" || len(sent.Recipients) != 2 {
		t.Fatalf("initial status=%s recipients=%v", sent.Status, sent.Recipients)
	}
	path := "/api/open/v1/send/" + sent.MessageID
	receipt := func(who, status string) {
		t.Helper()
		row := deliveryWebhookEvent{Provider: "relay", ID: who + "-" + status, QueueID: sent.QueueID, MessageID: sent.MessageID, RFCMessageID: sent.RFCMessageID, Recipient: who, Status: status, OccurredAt: a.now().UTC().Format(time.RFC3339Nano)}
		w := httptest.NewRecorder()
		admin.server.Config.Handler.ServeHTTP(w, lane9ReceiptRequest(a, row))
		var result struct{ Accepted, Skipped, Duplicates int }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK || result.Accepted != 1 {
			t.Fatalf("%s receipt code=%d result=%+v err=%v", who, w.Code, result, err)
		}
	}
	check := func(queue string, want map[string]string) {
		t.Helper()
		var detail openAPISendStatus
		if code := api.do("GET", path, nil, &detail); code != http.StatusOK {
			t.Fatal(code)
		}
		for _, got := range []openAPISendStatus{detail, submit(http.StatusOK)} {
			if got.QueueID != sent.QueueID || got.MessageID != sent.MessageID || got.QueueStatus != queue || got.Status != "partial" || len(got.RecipientStatuses) != len(want) {
				t.Fatalf("queue=%s status=%s receipts=%v want=%v", got.QueueStatus, got.Status, got.RecipientStatuses, want)
			}
			for who, status := range want {
				if !slices.ContainsFunc(got.RecipientStatuses, func(r openAPIRecipientStatus) bool {
					return r.Recipient == who && r.Status == status && r.Provider == "relay"
				}) {
					t.Fatalf("missing %s %s", who, status)
				}
			}
		}
	}
	data, reply := make(chan struct{}), make(chan struct{})
	smtp.mu.Lock()
	smtp.beforeReply = func() { close(data); <-reply }
	smtp.mu.Unlock()
	done := make(chan struct{})
	go func() { defer close(done); a.processSendQueueItem(t.Context(), sent.QueueID) }()
	finish := sync.OnceFunc(func() {
		close(reply)
		<-done
		smtp.mu.Lock()
		smtp.beforeReply = nil
		smtp.mu.Unlock()
	})
	defer finish()
	select {
	case <-data:
	case <-done:
		t.Fatal("worker finished before DATA")
	case <-time.After(3 * time.Second):
		t.Fatal("missing DATA")
	}
	receipt(first, "delivered")
	check("sending", map[string]string{first: "delivered"})
	for _, action := range []string{"retry", "cancel"} {
		if code := api.do("POST", path+"/"+action, nil, nil); code != http.StatusBadRequest {
			t.Fatalf("%s during DATA status=%d", action, code)
		}
	}
	finish()
	if state, n, _, _ := queueRow(t, a, sent.QueueID); state != "failed" || n != 1 {
		t.Fatalf("first pass state=%s attempts=%d", state, n)
	}
	var firstPass struct{ DeliveryEvents []DeliveryEvent }
	if code := api.do("GET", path+"/events", nil, &firstPass); code != http.StatusOK || len(firstPass.DeliveryEvents) != 1 || firstPass.DeliveryEvents[0].Recipient != first || firstPass.DeliveryEvents[0].Status != "delivered" {
		t.Fatalf("first pass history status=%d events=%v", code, firstPass.DeliveryEvents)
	}
	smtp.setRcptCode(later, 250)
	if code := api.do("POST", path+"/retry", nil, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	a.processSendQueueItem(t.Context(), sent.QueueID)
	receipt(later, "bounced")
	check("delivered", map[string]string{first: "delivered", later: "bounced"})
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	attempts, accepted := smtp.snapshot()
	if accepted != 2 || len(attempts) != 2 || !slices.Equal(attempts[0].Rcpts, []string{first, later}) || !slices.Equal(attempts[1].Rcpts, []string{later}) {
		t.Fatalf("attempts=%v accepted=%d", attempts, accepted)
	}
	var history struct{ DeliveryEvents []DeliveryEvent }
	if code := api.do("GET", path+"/events", nil, &history); code != 200 || len(history.DeliveryEvents) != 2 || history.DeliveryEvents[0].ID != firstPass.DeliveryEvents[0].ID || history.DeliveryEvents[1].Recipient != later {
		t.Fatalf("events status=%d count=%d", code, len(history.DeliveryEvents))
	}
}
