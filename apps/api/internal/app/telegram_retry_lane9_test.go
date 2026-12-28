package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// 旧版多段推送的首段已到达。管理员重置失败次数后只能发送余段，
// 否则首段按钮会重复出现，用户对第一条推送的回复也可能找不到原邮件。
func TestLane9TelegramPartialDeliveryThroughAdminRetry(t *testing.T) {
	a := newTelegramTestApp(t)
	_, admin := loginTelegramTestAdmin(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	msg, _, _ := insertInboxMessage(t, a, ctx, mb.ID, "<parts@example.test>", false)
	cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	now := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at)
 VALUES(?,?,'123',1,?,?)`, user.ID, cipher, now, now); err != nil {
		t.Fatal(err)
	}
	payload := telegramNotificationPayload{Parts: []string{"首段卡片", "剩余正文"}}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
 VALUES('parts','evt-parts',?,?,?,'rule',?,?,?,?)`, user.ID, mb.ID, msg, jsonEncode(payload), now, now, now); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	bot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text   string
			Markup json.RawMessage `json:"reply_markup"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		n := calls.Add(1)
		if body.Text != payload.Parts[min(n-1, 1)] || (len(body.Markup) > 0) != (n == 1) {
			t.Errorf("unexpected text or buttons on request %d", n)
		}
		switch n {
		case 1:
			io.WriteString(w, `{"ok":true,"result":{"message_id":71}}`)
		case 2:
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"ok":false,"description":"message rejected"}`)
		default:
			io.WriteString(w, `{"ok":true,"result":{"message_id":72}}`)
		}
	}))
	defer bot.Close()
	a.telegramAPIBaseURL = bot.URL
	poll := func(want int32) {
		t.Helper()
		if err := a.processDueTelegramNotifications(ctx); err != nil {
			t.Fatal(err)
		}
		if got := calls.Load(); got != want {
			t.Fatalf("Bot API requests=%d want %d", got, want)
		}
	}
	item := func() AdminDeliveryQueueItem {
		t.Helper()
		var page struct{ Items []AdminDeliveryQueueItem }
		if code := admin.do("GET", "/api/admin/delivery-queue?queueType=telegram&queueId=parts", nil, &page); code != 200 || len(page.Items) != 1 || page.Items[0].ID != "parts" {
			t.Fatalf("queue status=%d rows=%d", code, len(page.Items))
		}
		return page.Items[0]
	}
	checkTarget := func() {
		t.Helper()
		mailboxID, messageID, err := a.telegramReplyOutboxTarget(ctx, user.ID, "123", 71)
		if err != nil || mailboxID != mb.ID || messageID != msg {
			t.Fatalf("lost original reply target: %v", err)
		}
	}
	poll(2)
	if row := item(); row.Status != "failed" || !row.Retryable || !row.Cancelable || row.AttemptCount != telegramNotificationMaxAttempts || row.LastError == "" {
		t.Fatalf("failed row=%+v", row)
	}
	checkTarget()
	poll(2)
	const path = "/api/admin/delivery-queue/telegram/parts"
	if code := admin.do("POST", path+"/retry", nil, nil); code != http.StatusOK {
		t.Fatalf("retry status=%d", code)
	}
	if row := item(); row.Status != "pending" || row.Retryable || row.AttemptCount != 0 || row.LastError != "" {
		t.Fatalf("reset row=%+v", row)
	}
	if code := admin.do("POST", path+"/retry", nil, nil); code != http.StatusConflict {
		t.Fatalf("duplicate retry status=%d", code)
	}
	poll(3)
	if row := item(); row.Status != "delivered" || row.Retryable || row.Cancelable || row.AttemptCount != 1 || row.DeliveredAt == "" {
		t.Fatalf("completed row=%+v", row)
	}
	if code := admin.do("DELETE", path, nil, nil); code != http.StatusConflict {
		t.Fatalf("cancel delivered status=%d", code)
	}
	poll(3)
	checkTarget()
	if _, _, err := a.telegramReplyOutboxTarget(ctx, user.ID, "123", 72); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("tail replaced reply target: %v", err)
	}
	var settings TelegramSettings
	if code := admin.do("GET", "/api/me/telegram", nil, &settings); code != 200 || settings.LastError != "" || settings.LastDeliveredAt == nil {
		t.Fatalf("delivery status not refreshed, HTTP %d", code)
	}
}
