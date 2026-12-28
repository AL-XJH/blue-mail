package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

type lane9TelegramAck struct {
	*httptest.ResponseRecorder
	disconnect context.CancelFunc
}

func (ack lane9TelegramAck) Flush() { ack.ResponseRecorder.Flush(); ack.disconnect() }

// Telegram 收到 200 就断开。回调仍应按用户回复的那张卡片投递，
// 即使同一聊天已有更新的邮件，也不能把回复发给最新的发件人。
func TestLane9TelegramReplyAfterFlush(t *testing.T) {
	a := newTelegramTestApp(t)
	server, client := loginTelegramTestAdmin(t, a)
	ctx := t.Context()
	user, mb := defaultAdminUserAndMailbox(t, a)
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false })
	var calls atomic.Int32
	bot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string
			Chat string `json:"chat_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		n := calls.Add(1)
		if body.Chat != "123" || !strings.HasSuffix(r.URL.Path, "/sendMessage") {
			t.Error("unexpected bot destination")
		}
		if n <= 2 && !strings.Contains(body.Text, fmt.Sprintf("ticket %d", n)) {
			t.Errorf("wrong card at position %d", n)
		}
		fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, 100+n)
	}))
	defer bot.Close()
	a.telegramAPIBaseURL = bot.URL
	secret := newID("fixture")
	cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,webhook_secret,created_at,updated_at)
 VALUES(?,?,'123',1,?,?,?)`, user.ID, cipher, hashTelegramWebhookSecret(secret), stamp, stamp); err != nil {
		t.Fatal(err)
	}
	inbox, err := a.ensureFolder(ctx, mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	for i, sender := range []string{"first@example.test", "second@example.test"} {
		msg := storedMessage{
			MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: fmt.Sprintf("<ticket%d@example.test>", i+1),
			Subject: fmt.Sprintf("ticket %d", i+1), From: sender, To: []string{mb.Address}, SentAt: a.now(), ReceivedAt: a.now(), BodyText: "ticket details",
		}
		id, err := a.insertMessage(ctx, msg, nil)
		if err != nil {
			t.Fatal(err)
		}
		if code := client.do("POST", "/api/mail/messages/"+id+"/telegram", nil, nil); code != 200 {
			t.Fatalf("notify %d: HTTP %d", i, code)
		}
		if err := a.processDueTelegramNotifications(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("notifications=%d", calls.Load())
	}
	const reply = "Please confirm shipping."
	update := func(target int64) {
		t.Helper()
		body := telegramUpdate{UpdateID: target + 10, Message: &telegramIncomingMessage{MessageID: target + 20, Chat: telegramChat{ID: 123}, Text: reply, ReplyToMessage: &telegramReplyTo{MessageID: target}}}
		requestCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		req := httptest.NewRequestWithContext(requestCtx, http.MethodPost, "/api/telegram/webhook/"+secret, strings.NewReader(jsonEncode(body)))
		req.Header.Set(telegramWebhookSecretHeader, secret)
		req.Header.Set("Content-Type", "application/json")
		ack := lane9TelegramAck{httptest.NewRecorder(), cancel}
		server.Config.Handler.ServeHTTP(ack, req)
		if ack.Code != 200 || !ack.Flushed || requestCtx.Err() == nil {
			t.Fatalf("webhook HTTP %d flushed=%v", ack.Code, ack.Flushed)
		}
	}
	update(999)
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue").Scan(&count); err != nil || count != 0 {
		t.Fatalf("unknown card queued=%d err=%v", count, err)
	}
	update(101)
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatal(err)
	}
	attempts, accepted := smtp.snapshot()
	if len(attempts) != 1 || accepted != 1 {
		t.Fatalf("SMTP attempts=%d accepted=%d", len(attempts), accepted)
	}
	smtp.mu.Lock()
	raw := bytes.Clone(smtp.accepted[0])
	smtp.mu.Unlock()
	msg, _, err := a.parseMaildirMessage(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"first@example.test"}
	if !slices.Equal(attempts[0].Rcpts, want) || !slices.Equal(msg.To, want) || msg.From != mb.Address || msg.Subject != "Re: ticket 1" || strings.TrimSpace(msg.BodyText) != reply {
		t.Fatalf("wrong SMTP reply: to=%v subject=%q", msg.To, msg.Subject)
	}
	page := getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&folder=Sent")
	if len(page.Items) != 1 || page.Items[0].MessageID != msg.MessageID || msg.MessageID == "" || !slices.Equal(page.Items[0].To, want) {
		t.Fatalf("expected one Sent copy matching SMTP, got %d", len(page.Items))
	}
}
