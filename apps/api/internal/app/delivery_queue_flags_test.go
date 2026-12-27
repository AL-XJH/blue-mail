package app

import (
	"net/http"
	"testing"
	"time"
)

// 管理端「取消/重试」按钮必须跟后端的守卫一致：
// 视图状态会把正在投递的 send 行（status='sending'）归成 pending，
// 旧前端据此渲染「取消」，点了必然 409。
func TestAdminDeliveryQueueFlagsMatchMutationGuards(t *testing.T) {
	a := newTelegramTestApp(t)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	var adminID, mailboxID string
	if err := a.db.QueryRow(`SELECT id FROM users WHERE email=?`, a.config().AdminEmail).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT id FROM mailboxes WHERE user_id=? LIMIT 1`, adminID).Scan(&mailboxID); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	futureLease := now.Add(10 * time.Minute).Format(time.RFC3339Nano)
	insertSend := func(id, status, payload, lastError string, leaseUntil any) {
		t.Helper()
		if _, err := a.db.Exec(`INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,attempt_count,max_attempts,next_attempt_at,last_error,created_at,updated_at,delivered_at,lease_owner,lease_token,lease_until)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, adminID, mailboxID, "", "", "webmail", "a@example.test", "a@example.test", `["a@example.test"]`, payload, status, 3, 5, stamp, lastError, stamp, stamp, nil, "", "", leaseUntil); err != nil {
			t.Fatal(err)
		}
	}
	insertSend("flag-queued", "queued", "b64", "", nil)
	insertSend("flag-sending", "sending", "b64", "", futureLease)
	insertSend("flag-failed", "failed", "b64", "550 mailbox unavailable", nil)
	insertSend("flag-unknown", "failed", "b64", "smtp: delivery outcome unknown", nil)
	insertSend("flag-pruned", "failed", "", "", nil)
	insertSend("flag-canceled", "canceled", "", "", nil)
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,last_error,created_at,updated_at,lease_owner,lease_token,lease_until)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "flag-tg-exhausted", "event-flag-tg", adminID, mailboxID, "msg", "rule", `{}`, 10, stamp, "boom", stamp, stamp, "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,last_error,created_at,updated_at,delivered_at,lease_owner,lease_token,lease_until)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "flag-tg-delivered", "event-flag-tg-2", adminID, mailboxID, "msg", "rule", `{}`, 1, stamp, "", stamp, stamp, stamp, "", "", nil); err != nil {
		t.Fatal(err)
	}

	var listed struct {
		Items []AdminDeliveryQueueItem `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/delivery-queue?queueType=all&status=all&limit=100", nil, &listed); code != http.StatusOK {
		t.Fatalf("list code=%d", code)
	}
	byID := map[string]AdminDeliveryQueueItem{}
	for _, item := range listed.Items {
		byID[item.ID] = item
	}
	check := func(id string, wantCancelable, wantRetryable bool) {
		t.Helper()
		item, ok := byID[id]
		if !ok {
			t.Fatalf("%s missing from queue listing", id)
		}
		if item.Cancelable != wantCancelable || item.Retryable != wantRetryable {
			t.Fatalf("%s cancelable=%v retryable=%v (status=%s attempts=%d/%d), want %v/%v",
				id, item.Cancelable, item.Retryable, item.Status, item.AttemptCount, item.MaxAttempts, wantCancelable, wantRetryable)
		}
	}
	check("flag-queued", true, false)
	check("flag-sending", false, false)
	check("flag-failed", true, true)
	check("flag-unknown", true, false)
	check("flag-pruned", true, false)
	check("flag-canceled", false, false)
	check("flag-tg-exhausted", true, true)
	check("flag-tg-delivered", false, false)

	// flags 与实际接口一致：正在投递的行点了确实 409。
	if code := admin.do("DELETE", "/api/admin/delivery-queue/send/flag-sending", nil, nil); code != http.StatusConflict {
		t.Fatalf("cancel of sending row code=%d, want 409 (flag said not cancelable)", code)
	}
	if code := admin.do("POST", "/api/admin/delivery-queue/telegram/flag-tg-exhausted/retry", nil, nil); code != http.StatusOK {
		t.Fatalf("retry of exhausted telegram row code=%d, want 200 (flag said retryable)", code)
	}
}

func TestAdminDeliveryQueueOutboxRetryLifecycle(t *testing.T) {
	a := newTelegramTestApp(t)
	_, admin := loginTelegramTestAdmin(t, a)
	u, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	stamp := queueTimestamp(now)
	if _, err := a.db.Exec("INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at) VALUES('whk_last','event','send.failed',?,'{}',9,?,?,?)", mb.ID, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at) VALUES('tgn_last','event',?,?,'mail','rule','{}',9,?,?,?)", u.ID, mb.ID, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	type entry struct {
		ID, Status, RetryState          string
		InFlight, Cancelable, Retryable bool
	}
	list := func(filter string, want int) []entry {
		t.Helper()
		var page struct {
			Items      []entry
			TotalCount int
		}
		if code := admin.do("GET", "/api/admin/delivery-queue?"+filter, nil, &page); code != http.StatusOK || page.TotalCount != want || len(page.Items) != want {
			t.Fatalf("filter=%s code=%d page=%+v want=%d", filter, code, page, want)
		}
		return page.Items
	}
	for _, item := range list("status=pending", 2) {
		if item.RetryState != "scheduled" || item.InFlight || !item.Cancelable || item.Retryable {
			t.Errorf("before claim: %+v", item)
		}
	}
	if _, err := a.claimStatusWebhook(t.Context(), "whk_last"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.claimTelegramNotification(t.Context(), "tgn_last"); err != nil {
		t.Fatal(err)
	}
	list("status=failed", 0)
	for _, item := range list("status=pending", 2) {
		if item.Status != "pending" || !item.InFlight || item.RetryState != "" || item.Cancelable || item.Retryable {
			t.Errorf("active: %+v", item)
		}
	}
	list("queueType=webhook&queueId=whk_last&status=pending", 1)
	list("queueType=telegram&queueId=tgn_last&status=failed", 0)
	a.setNow(func() time.Time { return now.Add(outboxLeaseDuration) })
	list("status=pending", 0)
	for _, item := range list("status=failed", 2) {
		if item.Status != "failed" || item.RetryState != "terminal" || item.InFlight || !item.Cancelable || !item.Retryable {
			t.Errorf("expired: %+v", item)
		}
	}
	if code := admin.do("POST", "/api/admin/delivery-queue/webhook/whk_last/retry", nil, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	if item := list("status=pending", 1)[0]; item.RetryState != "" || item.InFlight || item.ID != "whk_last" {
		t.Errorf("after retry: %+v", item)
	}
}
