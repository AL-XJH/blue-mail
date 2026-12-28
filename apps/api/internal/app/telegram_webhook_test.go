package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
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

func TestTelegramReplyAddressesAndThread(t *testing.T) {
	a := newTelegramTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1"; cfg.SMTPPort = "1" })
	ctx := t.Context()
	user, mb := defaultAdminUserAndMailbox(t, a)
	token, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	settings := telegramSettingsRecord{UserID: user.ID, ChatID: "123", BotTokenCiphertext: token, Enabled: true}
	receipts := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		receipts <- body.Text
		io.WriteString(w, `{"ok":true,"result":{"message_id":77}}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	folder, err := a.ensureFolder(ctx, mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	now := a.now()
	id, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mb.ID, FolderID: folder, MessageUID: newID("uid"), MessageID: "<child@example.test>",
		From: "noreply@example.test", ReplyTo: `"Help, Desk" <Help+Case@EXAMPLE.test>`,
		Subject: "Re: case", To: []string{mb.Address}, SentAt: now, ReceivedAt: now,
		InReplyTo: "<parent@example.test>", References: "<root@example.test> (skip <comment@example.test>) <parent@example.test>",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stamp := queueTimestamp(now)
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox
		(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,delivered_at,telegram_message_id,chat_id)
		VALUES ('notice','evt',?,?,?,'','{}',?,?,?,?,77,'123')`, user.ID, mb.ID, id, stamp, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	reply := func(want string) {
		t.Helper()
		a.handleTelegramReply(ctx, settings, &telegramIncomingMessage{Chat: telegramChat{ID: 123}, MessageID: 78, Text: "received", ReplyToMessage: &telegramReplyTo{MessageID: 77}})
		select {
		case got := <-receipts:
			if !strings.Contains(got, want) {
				t.Fatalf("receipt=%q want %q", got, want)
			}
		default:
			t.Fatal("missing receipt")
		}
	}
	reply("已回复 Help+Case@example.test")
	var mime string
	if err := a.db.QueryRow(`SELECT mime_base64 FROM send_queue`).Scan(&mime); err != nil {
		t.Fatal(err)
	}
	msg, err := mail.ReadMessage(base64.NewDecoder(base64.StdEncoding, strings.NewReader(mime)))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"In-Reply-To": "<child@example.test>", "References": "<root@example.test> <parent@example.test> <child@example.test>", "Subject": "Re: case"} {
		if got := msg.Header.Get(name); got != want {
			t.Errorf("%s=%q want %q", name, got, want)
		}
	}
	if to, err := msg.Header.AddressList("To"); err != nil || len(to) != 1 || to[0].Address != "Help+Case@example.test" {
		t.Fatalf("to=%v err=%v", to, err)
	}
	for _, invalid := range []string{"broken", "a@example.test, b@example.test"} {
		if _, err := a.db.Exec("UPDATE messages SET reply_to=? WHERE id=?", invalid, id); err != nil {
			t.Fatal(err)
		}
		reply("核对收件人")
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue").Scan(&count); err != nil || count != 1 {
		t.Fatalf("queued=%d err=%v", count, err)
	}
	if _, err := a.db.Exec("UPDATE messages SET reply_to='' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	reply("已回复 noreply@example.test")
}

func TestTelegramReplyHeaders(t *testing.T) {
	for _, tc := range []struct{ original, parent, refs, wantID, wantRefs string }{
		{"mid@x", "<old@x>", "", "<mid@x>", "<old@x> <mid@x>"},
		{"mid@x", "<old@x> <other@x>", "", "<mid@x>", "<mid@x>"},
		{"invalid", "<old@x>", "<root@x>", "", "<root@x>"},
		{"mid@x", "", "<root@x> <mid@x>", "<mid@x>", "<root@x> <mid@x>"},
	} {
		if id, refs := telegramReplyHeaders(tc.original, tc.parent, tc.refs); id != tc.wantID || refs != tc.wantRefs {
			t.Errorf("%+v got %q %q", tc, id, refs)
		}
	}
}

func TestTelegramCallbackBoundToDelivery(t *testing.T) {
	a := newTelegramTestApp(t)
	ctx := t.Context()
	user, mb := defaultAdminUserAndMailbox(t, a)
	secret, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'@GroupName',1,?,?)`, user.ID, secret, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
	VALUES('notice','evt',?,?,'mail','rule','{"text":"card","body":"private body"}',?,?,?)`, user.ID, mb.ID, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	calls := make(chan string, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		calls <- body.Text
		io.WriteString(w, `{"ok":true,"result":{"message_id":33,"chat":{"id":-12345}}}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	if err := a.processDueTelegramNotifications(ctx); err != nil {
		t.Fatal(err)
	}
	if _, id, err := a.telegramReplyOutboxTarget(ctx, user.ID, "-12345", 33); err != nil || id != "mail" {
		t.Fatalf("reply target=%q err=%v", id, err)
	}
	settings, err := a.telegramSettingsRecord(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	check := func(chatID int64, username string, id int64, want bool) {
		t.Helper()
		clearCalls := func() {
			for len(calls) > 0 {
				<-calls
			}
		}
		clearCalls()
		var cb telegramCallbackQuery
		if err := json.Unmarshal([]byte(`{"id":"query","data":"p:notice","message":{}}`), &cb); err != nil {
			t.Fatal(err)
		}
		cb.Message.Chat = telegramChat{ID: chatID, Username: username}
		cb.Message.MessageID = id
		a.handleTelegramCallback(ctx, settings, &cb)
		got := false
		for len(calls) > 0 {
			if strings.Contains(<-calls, "private body") {
				got = true
			}
		}
		if got != want {
			t.Fatalf("chat=%d username=%q message=%d got preview=%v want %v", chatID, username, id, got, want)
		}
	}
	check(-12345, "groupname", 33, true)
	check(-12345, "groupname", 34, false)
	check(-12345, "renamed", 33, false)
	check(-56789, "groupname", 33, false)
	check(56789, "groupname", 33, false)
	if _, err := a.db.Exec("UPDATE telegram_notification_outbox SET chat_id='@GroupName'"); err != nil {
		t.Fatal(err)
	}
	check(-12345, "groupname", 33, true)
	check(56789, "groupname", 33, false)
	if _, err := a.db.Exec("UPDATE telegram_notification_settings SET chat_id='-999'"); err != nil {
		t.Fatal(err)
	}
	check(-12345, "groupname", 33, false)
}

func TestTelegramPreviewPagination(t *testing.T) {
	a := newTelegramTestApp(t)
	ctx := t.Context()
	user, mb := defaultAdminUserAndMailbox(t, a)
	secret, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)`, user.ID, secret, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	settings, err := a.telegramSettingsRecord(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	first := strings.Repeat("<&>", 1000)
	second := strings.Repeat("邮件📫", 1000)
	payload := telegramNotificationPayload{Text: "card", Subject: "A&B", From: "Sender", Body: first + second + "最后一段", URL: "https://example.test/mail"}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
	VALUES('notice','evt',?,?,'mail','rule',?,?,?,?)`, user.ID, mb.ID, jsonEncode(payload), stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	type edit struct {
		MessageID int64 `json:"message_id"`
		Text      string
		Mode      string `json:"parse_mode"`
		Markup    struct {
			Rows [][]struct {
				Text, URL string
				Data      string `json:"callback_data"`
			} `json:"inline_keyboard"`
		} `json:"reply_markup"`
	}
	edits := make(chan edit, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/editMessageText") {
			var item edit
			if err := json.NewDecoder(r.Body).Decode(&item); err != nil {
				t.Error(err)
			}
			edits <- item
		}
		io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	click := func(data string) {
		t.Helper()
		var cb telegramCallbackQuery
		if err := json.Unmarshal([]byte(`{"id":"query","message":{"message_id":55,"chat":{"id":123}}}`), &cb); err != nil {
			t.Fatal(err)
		}
		cb.Data = data
		a.handleTelegramCallback(ctx, settings, &cb)
	}
	page := func(data, chunk, footer, prev, next string) map[string]string {
		t.Helper()
		click(data)
		if len(edits) != 1 {
			t.Fatalf("edits for %q=%d", data, len(edits))
		}
		item := <-edits
		want := "<b>A&amp;B</b>\n<code>Sender</code>\n<blockquote>" + telegramEscapeText(chunk) + "</blockquote>\n" + footer
		if item.MessageID != 55 || item.Mode != "HTML" || item.Text != want {
			t.Fatalf("%q bad edit: message=%d mode=%q text bytes=%d want=%d", data, item.MessageID, item.Mode, len(item.Text), len(want))
		}
		buttons := map[string]string{}
		for _, row := range item.Markup.Rows {
			for _, b := range row {
				if len(b.Data) > 64 {
					t.Fatal("callback exceeds Bot API limit")
				}
				buttons[b.Text] = b.Data + b.URL
			}
		}
		if buttons["上一页"] != prev || buttons["下一页"] != next || buttons["返回"] != "l:notice" || buttons["打开邮件"] != payload.URL {
			t.Fatalf("bad navigation %v", buttons)
		}
		return buttons
	}
	buttons := page("p:notice", first, "1 / 3", "", "p2:notice")
	buttons = page(buttons["下一页"], second, "2 / 3", "p:notice", "p3:notice")
	buttons = page(buttons["下一页"], "最后一段", "3 / 3", "p2:notice", "")
	buttons = page(buttons["上一页"], second, "2 / 3", "p:notice", "p3:notice")
	click(buttons["返回"])
	if len(edits) != 1 || (<-edits).Text != "card" {
		t.Fatal("failed to restore original card")
	}
	for _, data := range []string{"p0:notice", "p-1:notice", "p4:notice", "p99999999999:notice"} {
		click(data)
	}
	if len(edits) > 0 {
		t.Fatal("invalid page edited the card")
	}
}

func TestTelegramPreviewLegacyAndLongURL(t *testing.T) {
	legacy := telegramNotificationPayload{Text: "old card", Body: strings.Repeat("word ", 590) + "end of the first page " + strings.Repeat("中文", 100)}
	p1, count := telegramPreviewPage(legacy, 1)
	p2, _ := telegramPreviewPage(legacy, 2)
	if count != 2 || !strings.HasPrefix(p1, "old card\n\n") || !strings.HasSuffix(p1, "page\n1 / 2") || p2 != strings.Repeat("中文", 100)+"\n2 / 2" {
		t.Fatal("unexpected legacy text page boundary")
	}
	card := telegramCardHTML(telegramMessageContent{From: "abc", Subject: "long url", Body: "https://example.test/" + strings.Repeat("&", 5000)}, false)
	if !strings.HasSuffix(card, "&amp;\n…</blockquote>") || telegramVisibleRuneLen(card) > 4096 {
		t.Fatalf("long URL broke card, length=%d", telegramVisibleRuneLen(card))
	}
}
