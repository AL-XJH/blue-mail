package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
	insert("older", "123456789", 1057, true, now.Add(-time.Hour))
	insert("not_delivered", "123456789", 0, false, now)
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
	for _, plan := range []string{
		adminDeliveryQueuePlan(t, a, telegramReplyExactSQL, user.ID, "123456789", 1057),
		adminDeliveryQueuePlan(t, a, telegramReplyLegacySQL, user.ID, "123456789", queueTimestamp(now.Add(-7*24*time.Hour))),
	} {
		if !strings.Contains(plan, "idx_telegram_reply (user_id=? AND chat_id=? AND telegram_message_id=?") {
			t.Fatalf("reply lookup scanned chat history: %s", plan)
		}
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
	type receipt struct {
		Text  string
		Reply struct {
			MessageID    int64 `json:"message_id"`
			AllowMissing bool  `json:"allow_sending_without_reply"`
		} `json:"reply_parameters"`
	}
	receipts := make(chan receipt, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body receipt
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		receipts <- body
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
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at)
		VALUES(?,?,'123',1,?,?)`, user.ID, token, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	incomingID := int64(77)
	reply := func(want string) {
		t.Helper()
		incomingID++
		a.handleTelegramReply(ctx, settings, &telegramIncomingMessage{Chat: telegramChat{ID: 123}, MessageID: incomingID, Text: "received", ReplyToMessage: &telegramReplyTo{MessageID: 77}})
		select {
		case got := <-receipts:
			if !strings.Contains(got.Text, want) || got.Reply.MessageID != incomingID || !got.Reply.AllowMissing || strings.Contains(got.Text, "internal-test") {
				t.Fatalf("receipt did not match incoming message %d and expected hint %q", incomingID, want)
			}
		default:
			t.Fatal("missing receipt")
		}
	}
	reply("已提交回复给 Help+Case@example.test")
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
	reply("已提交回复给 noreply@example.test")
	if _, err := a.db.Exec(`CREATE TRIGGER fail_reply BEFORE INSERT ON send_queue BEGIN SELECT RAISE(ABORT, 'internal-test'); END`); err != nil {
		t.Fatal(err)
	}
	reply("避免重复发送")
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "" })
	reply("核对收件人和邮箱配置")
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue").Scan(&count); err != nil || count != 2 {
		t.Fatalf("queued=%d err=%v", count, err)
	}
}

func TestTelegramReplyFailureHints(t *testing.T) {
	for cause, hint := range map[error]string{
		errSMTPRateLimited: "发送次数", errMailboxQuotaExceeded: "邮箱空间", errMessageTooLarge: "缩短正文", errSenderNotAuthorized: "发件身份", errInvalidRecipient: "核对收件人", context.DeadlineExceeded: "避免重复发送",
	} {
		got := telegramReplyFailure(fmt.Errorf("internal-test: %w", cause))
		if !strings.Contains(got, hint) || strings.Contains(got, "internal-test") {
			t.Errorf("unexpected hint for %v", cause)
		}
	}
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
				Data      string                 `json:"callback_data"`
				Copy      *struct{ Text string } `json:"copy_text"`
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
			if rows := item.Markup.Rows; len(rows) > 0 && rows[len(rows)-1][0].Copy != nil {
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"ok":false,"description":"Bad Request: BUTTON_TYPE_INVALID"}`)
				return
			}
		}
		io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	var cb telegramCallbackQuery
	if err := json.Unmarshal([]byte(`{"id":"query","message":{"message_id":55,"chat":{"id":123}}}`), &cb); err != nil {
		t.Fatal(err)
	}
	click := func(data string) {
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
		want := "<b>A&amp;B</b>\nSender\n\n<blockquote>" + telegramEscapeText(chunk) + "</blockquote>\n<i>" + footer + "</i>"
		if item.MessageID != 55 || item.Mode != "HTML" || item.Text != want {
			t.Fatalf("%q bad edit: message=%d mode=%q text bytes=%d want=%d", data, item.MessageID, item.Mode, len(item.Text), len(want))
		}
		rows := item.Markup.Rows
		if len(rows) != 2 || len(rows[1]) != 2 || rows[1][0].Text != "返回通知" || rows[1][1].Text != "打开邮件" {
			t.Fatalf("unexpected preview action row: %v", rows)
		}
		if len(rows[0]) != boolInt(prev != "")+boolInt(next != "") || (prev != "" && rows[0][0].Data != prev) {
			t.Fatalf("unexpected page button order: %v", rows[0])
		}
		buttons := map[string]string{}
		for _, row := range rows {
			for _, b := range row {
				if len(b.Data) > 64 {
					t.Fatal("callback exceeds Bot API limit")
				}
				buttons[b.Text] = b.Data + b.URL
			}
		}
		if buttons["← 上一页"] != prev || buttons["下一页 →"] != next || buttons["返回通知"] != "l:notice" || buttons["打开邮件"] != payload.URL {
			t.Fatalf("bad navigation %v", buttons)
		}
		return buttons
	}
	buttons := page("p:notice", first, "第 1 页，共 3 页", "", "p2:notice")
	buttons = page(buttons["下一页 →"], second, "第 2 页，共 3 页", "p:notice", "p3:notice")
	buttons = page(buttons["下一页 →"], "最后一段", "第 3 页，共 3 页", "p2:notice", "")
	buttons = page(buttons["← 上一页"], second, "第 2 页，共 3 页", "p:notice", "p3:notice")
	click(buttons["返回通知"])
	if len(edits) != 1 || (<-edits).Text != "card" {
		t.Fatal("failed to restore original card")
	}
	for _, data := range []string{"p0:notice", "p-1:notice", "p4:notice", "p99999999999:notice"} {
		click(data)
	}
	if len(edits) > 0 {
		t.Fatal("invalid page edited the card")
	}

	t.Run("summary and return", func(t *testing.T) {
		const content = "明天确认 A & B\n</blockquote><b>请核对</b>"
		inputs := make(chan string, 8)
		ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/chat/completions" {
				t.Errorf("unexpected summary endpoint %q", r.URL.Path)
			}
			var req translateAIChatRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 {
				t.Error("expected summary prompt and body")
				http.Error(w, "bad request", 400)
				return
			}
			inputs <- req.Messages[1].Content
			io.WriteString(w, `{"choices":[{"message":{"content":`+jsonEncode(content+strings.Repeat("&", 4000))+`}}]}`)
		}))
		defer ai.Close()
		a.updateConfig(func(cfg *Config) {
			cfg.TelegramSummaryEnabled = true
			cfg.SummaryAIBaseURL = ai.URL
			cfg.SummaryAIKey = "test"
			cfg.SummaryAIModel = "test"
		})
		click("s:notice")
		if len(edits) != 1 {
			t.Fatalf("summary edits = %d", len(edits))
		}
		item := <-edits
		want := "<b>AI 摘要</b>\n\n<blockquote>明天确认 A &amp; B\n&lt;/blockquote&gt;&lt;b&gt;请核对&lt;/b&gt;" + strings.Repeat("&amp;", 3985-len([]rune(content))) + "…</blockquote>"
		if item.MessageID != 55 || item.Mode != "HTML" || item.Text != want {
			t.Fatal("summary must be a single escaped quote with the original text budget")
		}
		rows := item.Markup.Rows
		if len(rows) != 1 || len(rows[0]) != 2 || rows[0][0].Data != "l:notice" || rows[0][1].URL != payload.URL {
			t.Fatal("summary actions changed")
		}
		click(rows[0][0].Data)
		if len(edits) != 1 || (<-edits).Text != "card" {
			t.Fatal("failed to return from summary")
		}
		if len(inputs) != 1 || <-inputs != telegramTruncateRunes(payload.Body, 6000) {
			t.Fatal("notification summary changed")
		}
		for _, bad := range []string{"s0:notice", "s-1:notice", "s4:notice", "s99999999999:notice"} {
			click(bad)
		}
		if len(inputs) != 0 || len(edits) != 0 {
			t.Fatal("invalid page requested summary")
		}
		for _, tc := range []struct{ action, summary, body, number string }{
			{"p:notice", "s1:notice", first, "1"},
			{"p3:notice", "s3:notice", "最后一段", "3"},
		} {
			click(tc.action)
			if len(edits) != 1 {
				t.Fatal("missing preview")
			}
			original := <-edits
			button := original.Markup.Rows[0][0]
			if button.Data != tc.summary || button.Text != "本页摘要" {
				t.Fatalf("unexpected summary button: %+v", button)
			}
			click(button.Data)
			if len(inputs) != 1 || <-inputs != tc.body || len(edits) != 1 {
				t.Fatalf("wrong summary input for page %s", tc.number)
			}
			summary := <-edits
			if !strings.HasPrefix(summary.Text, "<b>AI 摘要 · 第 "+tc.number+" 页，共 3 页</b>") || telegramVisibleRuneLen(summary.Text) > 4096 {
				t.Fatal("wrong page label or too long")
			}
			back := summary.Markup.Rows[0][0]
			if back.Data != tc.action || back.Text != "返回第 "+tc.number+" 页" {
				t.Fatalf("unexpected return button: %+v", back)
			}
			click(back.Data)
			if len(edits) != 1 || jsonEncode(<-edits) != jsonEncode(original) {
				t.Fatal("original page was not restored")
			}
		}
	})

	t.Run("copy code on preview and return with legacy API", func(t *testing.T) {
		payload.Code = "123456"
		if _, err := a.db.Exec("UPDATE telegram_notification_outbox SET payload_json=? WHERE id='notice'", jsonEncode(payload)); err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"p2:notice", "l:notice"} {
			click(action)
			if len(edits) != 2 {
				t.Fatalf("%s: expected one fallback edit, got %d edits", action, len(edits))
			}
			original, fallback := <-edits, <-edits
			rows := original.Markup.Rows
			if len(rows) < 2 || rows[len(rows)-1][0].Copy == nil || rows[len(rows)-1][0].Copy.Text != payload.Code {
				t.Fatalf("%s: missing copy action", action)
			}
			original.Markup.Rows = rows[:len(rows)-1]
			if jsonEncode(original) != jsonEncode(fallback) {
				t.Fatalf("%s: fallback changed text or navigation", action)
			}
		}
	})
}

func TestTelegramPreviewActionsWithoutLink(t *testing.T) {
	for _, tc := range []struct{ page, pages, wantRows int }{{1, 1, 1}, {1, 3, 2}, {2, 3, 2}, {3, 3, 2}} {
		markup := telegramExpandedMarkup("", "notice", tc.page, tc.pages)
		rows := markup["inline_keyboard"].([][]map[string]any)
		if len(rows) != tc.wantRows || len(rows[0]) == 0 {
			t.Fatalf("unexpected keyboard for page %d/%d: %v", tc.page, tc.pages, rows)
		}
		bottom := rows[len(rows)-1]
		if len(bottom) != 1 || bottom[0]["text"] != "返回通知" || bottom[0]["callback_data"] != "l:notice" {
			t.Fatalf("unexpected action row without URL: %v", bottom)
		}
	}
}

func TestTelegramPreviewFooter(t *testing.T) {
	pinRuleDateZoneUTC(t)
	payload := telegramNotificationPayload{
		Subject: "日程", From: "Team", SentAt: "2026-12-04T10:53:21Z",
		Body: strings.Repeat("&", telegramPreviewBodyMaxRunes),
	}
	single, pages := telegramPreviewPage(payload, 1)
	if pages != 1 || !strings.HasSuffix(single, "</blockquote>\n<i>12/04 10:53</i>") {
		t.Fatal("single page should show only the receipt time")
	}
	payload.Body += "结束"
	first, pages := telegramPreviewPage(payload, 1)
	if pages != 2 || !strings.HasSuffix(first, "</blockquote>\n<i>12/04 10:53 · 第 1 页，共 2 页</i>") ||
		strings.Count(first, "&amp;") != telegramPreviewBodyMaxRunes || telegramVisibleRuneLen(first) > 4096 {
		t.Fatal("date and page should share one footer without cutting off content")
	}
	payload.SentAt = "invalid"
	last, _ := telegramPreviewPage(payload, 2)
	if !strings.HasSuffix(last, "<blockquote>结束</blockquote>\n<i>第 2 页，共 2 页</i>") {
		t.Fatal("missing timestamp should not leave a separator before the page")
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

func TestTelegramPrivatePreviewFlags(t *testing.T) {
	a := newTelegramTestApp(t)
	ctx := t.Context()
	user, mb := defaultAdminUserAndMailbox(t, a)
	_, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41})
	client := &externalReadSyncClient{}
	a.externalIMAP = &externalReadSyncFactory{client: client}
	cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := a.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	stamp := queueTimestamp(a.now())
	exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)", user.ID, cipher, stamp, stamp)
	settings, err := a.telegramSettingsRecord(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	payload := telegramNotificationPayload{Text: "card", Subject: "preview", Body: strings.Repeat("a", telegramPreviewBodyMaxRunes) + "第二页", URL: "https://example.test/mail"}
	exec("INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES('notice','evt',?,?,?,'rule',?,?,?,?)", user.ID, mb.ID, ids[0], jsonEncode(payload), stamp, stamp, stamp)
	type edit struct {
		Text   string
		Markup struct {
			Rows [][]struct {
				Text string `json:"text"`
				Data string `json:"callback_data"`
			} `json:"inline_keyboard"`
		} `json:"reply_markup"`
	}
	edits := make(chan edit, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/editMessageText") {
			var item edit
			if err := json.NewDecoder(r.Body).Decode(&item); err != nil {
				t.Error(err)
			}
			edits <- item
		}
		io.WriteString(w, `{"ok":true,"result":{"message_id":55,"chat":{"id":123}}}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	if err := a.processDueTelegramNotifications(ctx); err != nil {
		t.Fatal(err)
	}
	var cb telegramCallbackQuery
	if err := json.Unmarshal([]byte(`{"id":"query","from":{"id":123},"message":{"message_id":55,"chat":{"type":"private","id":123}}}`), &cb); err != nil {
		t.Fatal(err)
	}
	click := func(data string) { cb.Data = data + ":notice"; a.handleTelegramCallback(ctx, settings, &cb) }
	check := func(data, read, star string) int64 {
		t.Helper()
		click(data)
		if len(edits) != 1 {
			t.Fatalf("%s edits=%d", data, len(edits))
		}
		item := <-edits
		rows := item.Markup.Rows
		if !strings.Contains(item.Text, "第二页") || !strings.HasSuffix(item.Text, "<i>第 2 页，共 2 页</i>") || len(rows) != 3 || len(rows[0]) != 2 || rows[0][0].Data != read+":2:notice" || rows[0][1].Data != star+":2:notice" || rows[1][0].Data != "p:notice" || rows[2][0].Data != "l:notice" {
			t.Fatalf("%s lost page or controls: %+v", data, rows)
		}
		labels := map[string]string{"read": "标为已读", "unread": "标为未读", "star": "添加星标", "unstar": "取消星标"}
		if rows[0][0].Text != labels[read] || rows[0][1].Text != labels[star] {
			t.Fatalf("%s labels do not describe the next actions: %+v", data, rows[0])
		}
		state, err := a.maildirMessageState(ctx, ids[0])
		if err != nil || state.IsRead != (read == "unread") || state.IsStarred != (star == "unstar") {
			t.Fatalf("%s read=%v starred=%v err=%v", data, state.IsRead, state.IsStarred, err)
		}
		return state.IMAPModSeq
	}
	check("p2", "read", "star")
	seq := check("read:2", "unread", "star")
	if seq == 0 || check("read:2", "unread", "star") != seq {
		t.Fatal("replay advanced MODSEQ")
	}
	if len(client.reads) != 2 || mappingRead(t, a, ids[0]) != 1 {
		t.Fatal("read state was not synced")
	}
	check("star:2", "unread", "unstar")
	check("unread:2", "read", "unstar")
	check("unstar:2", "read", "star")
	if mappingRead(t, a, ids[0]) != 0 {
		t.Fatal("unread state was not synced")
	}
	cb.From.ID = 456
	click("read:2")
	cb.From.ID = 123
	cb.Message.Chat.Type = "group"
	click("star:2")
	cb.Message.Chat.Type = "private"
	click("read:3")
	click("star:0")
	exec("UPDATE telegram_notification_outbox SET telegram_message_id=0")
	click("read:2")
	exec("UPDATE telegram_notification_outbox SET telegram_message_id=55,delivered_at=NULL")
	click("star:2")
	exec("UPDATE telegram_notification_outbox SET delivered_at=?", stamp)
	unlock := sync.OnceFunc(a.lockMaildirMessage(ids[0]))
	defer unlock()
	done := make(chan struct{})
	go func() { defer close(done); click("read:2") }()
	waitForMaildirLockWaiters(t, a, ids[0], 1)
	exec("UPDATE telegram_notification_settings SET enabled=0")
	unlock()
	<-done
	state, err := a.maildirMessageState(ctx, ids[0])
	if err != nil || state.IsRead || state.IsStarred || len(edits) != 0 || len(client.reads) != 3 {
		t.Fatalf("unexpected write read=%v star=%v edits=%d writes=%d err=%v", state.IsRead, state.IsStarred, len(edits), len(client.reads), err)
	}
}

func BenchmarkTelegramReplyHistory(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	var user, mailbox string
	if err := a.db.QueryRow("SELECT user_id,id FROM mailboxes LIMIT 1").Scan(&user, &mailbox); err != nil {
		b.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<20000)
 INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,delivered_at,telegram_message_id,chat_id)
 SELECT 'notice-'||i,'event-'||i,?,?,'msg-'||i,'rule','{}',?,?,?,?,i-1,'123' FROM seq`, user, mailbox, stamp, stamp, stamp, stamp); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		id   int64
		want string
	}{{"exact", 1, "msg-2"}, {"legacy", 20001, "msg-1"}} {
		b.Run(tc.name, func(b *testing.B) {
			calls.Store(0)
			for b.Loop() {
				mb, id, err := a.telegramReplyOutboxTarget(b.Context(), user, "123", tc.id)
				if err != nil || mb != mailbox || id != tc.want {
					b.Fatalf("target=%q err=%v", id, err)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func TestTelegramWebhookReplyRedelivery(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mailbox, original := seedTelegramRuleReplay(t, a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1"; cfg.SMTPPort = "1" })
	bot, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "reply-test"
	if _, err := a.db.Exec("UPDATE telegram_notification_settings SET bot_token_ciphertext=?,webhook_secret=? WHERE user_id=?", bot, hashTelegramWebhookSecret(secret), user); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE telegram_notification_outbox SET delivered_at=?,telegram_message_id=77,chat_id='123' WHERE message_id=?", queueTimestamp(a.now()), original); err != nil {
		t.Fatal(err)
	}
	receipts := make(chan struct{}, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receipts <- struct{}{}
		io.WriteString(w, `{"ok":true,"result":{"message_id":99}}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	router := a.Router()
	post := func(id int) {
		body := fmt.Sprintf(`{"update_id":1,"message":{"message_id":%d,"text":"confirmed","chat":{"id":123,"type":"private"},"reply_to_message":{"message_id":77}}}`, id)
		req := httptest.NewRequest(http.MethodPost, "/api/telegram/webhook/"+secret, strings.NewReader(body))
		req.Header.Set(telegramWebhookSecretHeader, secret)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("webhook status %d", rec.Code)
		}
	}
	check := func(want int) {
		t.Helper()
		var queued, sent int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue WHERE mailbox_id=?", mailbox).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if err := a.db.QueryRow("SELECT COUNT(*) FROM messages m JOIN folders f ON m.folder_id=f.id WHERE m.mailbox_id=? AND f.name='Sent'", mailbox).Scan(&sent); err != nil {
			t.Fatal(err)
		}
		if queued != want || sent != want || len(receipts) != want {
			t.Fatalf("queued=%d Sent=%d receipts=%d want=%d", queued, sent, len(receipts), want)
		}
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { post(78) })
	}
	wg.Wait()
	check(1)
	if err := a.migrateQueueLeases(t.Context()); err != nil {
		t.Fatal(err)
	}
	post(78)
	check(1)
	settings, err := a.telegramSettingsRecord(t.Context(), user)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE telegram_notification_settings SET enabled=0 WHERE user_id=?", user); err != nil {
		t.Fatal(err)
	}
	a.handleTelegramReply(t.Context(), settings, &telegramIncomingMessage{Chat: telegramChat{ID: 123}, MessageID: 79, Text: "confirmed", ReplyToMessage: &telegramReplyTo{MessageID: 77}})
	check(1)
	if _, err := a.db.Exec("UPDATE telegram_notification_settings SET enabled=1 WHERE user_id=?", user); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO telegram_reply_claims(reply_hash,created_at) VALUES('expired',?)", queueTimestamp(a.now().Add(-31*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	post(79)
	check(2)
	var claims int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM telegram_reply_claims").Scan(&claims); err != nil || claims != 2 {
		t.Fatalf("claims=%d err=%v", claims, err)
	}
}
