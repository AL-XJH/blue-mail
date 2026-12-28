package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Telegram 回调必须同时带对 URL 里的随机串和 secret_token 头，否则一律 404；
// 带对之后「预览」按钮应当把卡片编辑成卡片+完整正文。
func TestTelegramWebhookPreviewEditsMessage(t *testing.T) {
	a := newTelegramTestApp(t)
	var mu sync.Mutex
	type call struct {
		method string
		body   map[string]any
	}
	calls := []call{}
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		mu.Lock()
		calls = append(calls, call{method: method, body: body})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "getMe":
			_, _ = io.WriteString(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
		case "sendMessage", "editMessageText":
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":77}}`)
		default:
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL

	server, client := loginTelegramTestAdmin(t, a)
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": testTelegramBotToken, "chatId": "123456789", "enabled": true, "currentPassword": "ChangeMe123!",
	}, nil); code != http.StatusOK {
		t.Fatalf("save Telegram code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	var stored string
	if err := a.db.QueryRow(`SELECT webhook_secret FROM telegram_notification_settings WHERE user_id=?`, user.ID).Scan(&stored); err != nil || !strings.HasPrefix(stored, "sha256:") {
		t.Fatalf("stored webhook secret must be sha256-hashed, prefix ok=%v err=%v", strings.HasPrefix(stored, "sha256:"), err)
	}
	// 明文只在 setWebhook 调用里出现过一次，从模拟的 Bot API 取回。
	secret := ""
	mu.Lock()
	for _, c := range calls {
		if c.method == "setWebhook" {
			secret, _ = c.body["secret_token"].(string)
		}
	}
	mu.Unlock()
	if secret == "" || hashTelegramWebhookSecret(secret) != stored {
		t.Fatalf("setWebhook secret_token missing or does not match stored hash")
	}

	outboxID := newID("tgn")
	payload, err := json.Marshal(telegramNotificationPayload{
		Text:    "主题\n-----------\nFrom\t:\tSender",
		Parts:   []string{"主题\n-----------\nFrom\t:\tSender"},
		Body:    "这是完整正文内容，只在点「预览」时出现。",
		Subject: "主题",
		From:    "Sender",
		Mailbox: mailbox.Address,
		URL:     "https://mail.example.test/?messageId=msg_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := queueTimestamp(a.now().UTC())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox
		(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		outboxID, "evt_"+outboxID, user.ID, mailbox.ID, "msg_1", "", string(payload), now, now, now); err != nil {
		t.Fatal(err)
	}

	update := `{"update_id":1,"callback_query":{"id":"cb_1","data":"p:` + outboxID + `","message":{"message_id":66,"chat":{"id":123456789}}}}`
	post := func(header string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, server.URL+"/api/telegram/webhook/"+secret, bytes.NewBufferString(update))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if header != "" {
			req.Header.Set(telegramWebhookSecretHeader, header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	if code := post("wrong-secret"); code != http.StatusForbidden {
		t.Fatalf("wrong secret code=%d, want 403", code)
	}
	if code := post(secret); code != http.StatusOK {
		t.Fatalf("webhook code=%d, want 200", code)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, c := range calls {
		if c.method != "editMessageText" {
			continue
		}
		text, _ := c.body["text"].(string)
		if !strings.Contains(text, "这是完整正文内容") {
			t.Fatalf("预览没有展开正文: %q", text)
		}
		if c.body["chat_id"] != "123456789" {
			t.Fatalf("chat_id=%v", c.body["chat_id"])
		}
		return
	}
	t.Fatalf("没有调用 editMessageText: %#v", calls)
}

// 回复定位优先按 Telegram message_id；旧推送没有 message_id，退回到最近
// 7 天内最后一条已投递的推送，不能静默丢掉用户的回复。
func TestTelegramReplyOutboxTarget(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	insert := func(id, chatID string, telegramMessageID int64, delivered bool, created time.Time) {
		t.Helper()
		deliveredAt := any(nil)
		if delivered {
			deliveredAt = queueTimestamp(created)
		}
		if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox
			(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,delivered_at,telegram_message_id,chat_id)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, "evt_"+id, user.ID, mailbox.ID, "msg_"+id, "", "{}", queueTimestamp(created), queueTimestamp(created), queueTimestamp(created), deliveredAt, telegramMessageID, chatID); err != nil {
			t.Fatal(err)
		}
	}
	insert("tgn_exact", "123456789", 1057, true, now.Add(-time.Minute))
	insert("tgn_legacy", "123456789", 0, true, now.Add(-time.Hour))
	insert("tgn_stale", "123456789", 0, true, now.Add(-8*24*time.Hour))
	insert("tgn_other_chat", "999", 1057, true, now)

	if mailboxID, messageID, err := a.telegramReplyOutboxTarget(context.Background(), user.ID, "123456789", 1057); err != nil || mailboxID != mailbox.ID || messageID != "msg_tgn_exact" {
		t.Fatalf("exact target mailbox=%q message=%q err=%v", mailboxID, messageID, err)
	}
	if mailboxID, messageID, err := a.telegramReplyOutboxTarget(context.Background(), user.ID, "123456789", 999); err != nil || mailboxID != mailbox.ID || messageID != "msg_tgn_legacy" {
		t.Fatalf("fallback target mailbox=%q message=%q err=%v", mailboxID, messageID, err)
	}
	if mailboxID, messageID, err := a.telegramReplyOutboxTarget(context.Background(), user.ID, "123456789", 12345); err != nil || messageID != "msg_tgn_legacy" {
		// 精确命中失败后只回退到没有 message_id 的旧推送。
		t.Fatalf("fallback should find legacy delivered row: mailbox=%q message=%q err=%v", mailboxID, messageID, err)
	}
	if _, _, err := a.telegramReplyOutboxTarget(context.Background(), user.ID, "no-such-chat", 1057); err == nil {
		t.Fatal("expected error for unknown chat")
	}
}
