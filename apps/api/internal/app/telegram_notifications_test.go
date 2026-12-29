package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

const testTelegramBotToken = "123456789:ABCDEFGHIJKLMNOPQRSTUVWXYZ_abcdefghijk"

func newTelegramTestApp(t *testing.T) *App {
	t.Helper()
	dir := newTestDir(t)
	a := newTestAppWithConfig(t, Config{
		Addr:                  ":0",
		DBPath:                filepath.Join(dir, "blue-mail.db"),
		DataDir:               filepath.Join(dir, "data"),
		CookieName:            "blue_mail_test",
		SessionTTLHours:       24,
		AdminEmail:            "admin@blue-mail.local",
		AdminPassword:         "ChangeMe123!",
		PublicHostname:        "mail.example.test",
		PublicBaseURL:         "https://mail.example.test",
		AllowInsecureHTTP:     true,
		NotificationSecretKey: "notification-test-secret",
	})
	stopTestWorkers(a)
	return a
}

func loginTelegramTestAdmin(t *testing.T, a *App) (*httptest.Server, *testClient) {
	t.Helper()
	server := httptest.NewServer(a.Router())
	t.Cleanup(server.Close)
	client := &testClient{t: t, server: server}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	return server, client
}

func TestTelegramSettingsEncryptsTokenAndSupportsTestDelivery(t *testing.T) {
	a := newTelegramTestApp(t)
	clock := time.Date(2026, time.December, 26, 12, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return clock })
	var mu sync.Mutex
	requests := []map[string]any{}
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/setWebhook") || strings.HasSuffix(r.URL.Path, "/setChatMenuButton") {
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		requests = append(requests, body)
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = io.WriteString(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"from":{"username":"blue_mail_test_bot"}}}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL
	_, client := loginTelegramTestAdmin(t, a)

	var initial TelegramSettings
	if code := client.do("GET", "/api/me/telegram", nil, &initial); code != http.StatusOK || !initial.Available || initial.Configured {
		t.Fatalf("initial code=%d settings=%+v", code, initial)
	}
	var saved TelegramSettings
	if code := client.do("POST", "/api/me/telegram", map[string]any{"botToken": testTelegramBotToken, "chatId": "-1001234567890", "enabled": true, "currentPassword": "ChangeMe123!"}, &saved); code != http.StatusOK {
		t.Fatalf("save code=%d settings=%+v", code, saved)
	}
	if !saved.Configured || !saved.TokenSet || saved.BotUsername != "blue_mail_test_bot" || saved.ChatID != "-1001234567890" {
		t.Fatalf("saved settings=%+v", saved)
	}
	var ciphertext string
	if err := a.db.QueryRow(`SELECT bot_token_ciphertext FROM telegram_notification_settings WHERE user_id=(SELECT id FROM users WHERE email=?)`, a.config().AdminEmail).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if ciphertext == "" || ciphertext == testTelegramBotToken || strings.Contains(ciphertext, testTelegramBotToken) {
		t.Fatalf("bot token was not encrypted: %q", ciphertext)
	}
	plain, err := a.decryptNotificationSecret(ciphertext)
	if err != nil || plain != testTelegramBotToken {
		t.Fatalf("decrypt token=%q err=%v", plain, err)
	}

	if code := client.do("POST", "/api/me/telegram", map[string]any{"botToken": "", "chatId": "@blue_mail_channel", "enabled": true, "currentPassword": "ChangeMe123!"}, &saved); code != http.StatusOK || saved.ChatID != "@blue_mail_channel" {
		t.Fatalf("update code=%d settings=%+v", code, saved)
	}
	if code := client.do("POST", "/api/me/telegram/test", nil, nil); code != http.StatusOK {
		t.Fatalf("test delivery code=%d", code)
	}
	var afterTest TelegramSettings
	if code := client.do("GET", "/api/me/telegram", nil, &afterTest); code != http.StatusOK || afterTest.LastDeliveredAt == nil {
		t.Fatalf("settings after test code=%d settings=%+v", code, afterTest)
	}
	req, err := http.NewRequest(http.MethodPost, client.server.URL+"/api/me/telegram/test", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(client.cookie)
	resp, err := client.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "10" {
		t.Fatalf("second test delivery status=%d Retry-After=%q, want 429 and 10", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("Telegram request count=%d, want 3", len(requests))
	}
	testMessage := requests[2]
	if testMessage["chat_id"] != "@blue_mail_channel" || testMessage["parse_mode"] != "HTML" ||
		testMessage["text"] != "<b>BlueMail Email</b>\n\nTelegram 通知测试成功。" || testMessage["reply_markup"] != nil {
		t.Errorf("test notification should have a distinct heading and success text, with no actions")
	}
}

func TestTelegramRuleOutboxIsIdempotentAndRetriesRateLimit(t *testing.T) {
	a := newTelegramTestApp(t)
	now := time.Date(2026, time.August, 29, 12, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	requestCount := 0
	var deliveredBody map[string]any
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = io.WriteString(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/setWebhook") || strings.HasSuffix(r.URL.Path, "/setChatMenuButton") {
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			return
		}
		requestCount++
		_ = json.NewDecoder(r.Body).Decode(&deliveredBody)
		if requestCount == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"ok":false,"description":"Too Many Requests","parameters":{"retry_after":2}}`)
			return
		}
		if requestCount == 2 {
			w.Header().Set("Retry-After", "181")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL
	_, client := loginTelegramTestAdmin(t, a)
	if code := client.do("POST", "/api/me/telegram", map[string]any{"botToken": testTelegramBotToken, "chatId": "123456789", "enabled": true, "currentPassword": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("save Telegram code=%d", code)
	}
	var rule MailRule
	if code := client.do("POST", "/api/me/rules", map[string]any{
		"name": "Telegram all mail", "mailboxId": "", "matchMode": "all",
		"conditions": []map[string]string{{"field": "all", "operator": "equals", "value": "true"}},
		"actions":    []map[string]string{{"type": "telegram"}}, "enabled": true,
	}, &rule); code != http.StatusCreated {
		t.Fatalf("create rule code=%d rule=%+v", code, rule)
	}
	if code := client.do("POST", "/api/me/rules", map[string]any{
		"name": "Telegram non-matching", "mailboxId": "", "matchMode": "all",
		"conditions": []map[string]string{{"field": "subject", "operator": "equals", "value": "does not match"}},
		"actions":    []map[string]string{{"type": "telegram"}}, "enabled": true,
	}, nil); code != http.StatusCreated {
		t.Fatalf("create non-matching rule code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	inboxID, err := a.ensureFolder(context.Background(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	messageID, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID: mailbox.ID, FolderID: inboxID, MessageUID: newID("uid"), MessageID: "<telegram-test@example.test>",
		Subject: "Build <passed>", From: "sender@example.test", FromName: "Sender & Team", To: []string{mailbox.Address},
		SentAt: now, ReceivedAt: now, Snippet: "Sensitive preview text", BodyText: "Sensitive preview text",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.applyInboundControls(context.Background(), messageID, mailbox.ID, "sender@example.test", "Build <passed>")
	a.applyInboundControls(context.Background(), messageID, mailbox.ID, "sender@example.test", "Build <passed>")
	if err := a.applyRuleActions(context.Background(), mailbox.ID, messageID, newID("rule"), []MailRuleAction{{Type: "telegram"}}, false); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_outbox WHERE user_id=?`, user.ID).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("queued=%d err=%v, want 1", queued, err)
	}

	if err := a.processDueTelegramNotifications(context.Background()); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var nextAttempt string
	if err := a.db.QueryRow(`SELECT attempt_count,next_attempt_at FROM telegram_notification_outbox`).Scan(&attempts, &nextAttempt); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || !parseTime(nextAttempt).Equal(now.Add(2*time.Second)) {
		t.Fatalf("attempts=%d next=%s", attempts, nextAttempt)
	}
	now = now.Add(2 * time.Second)
	if err := a.processDueTelegramNotifications(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT attempt_count,next_attempt_at FROM telegram_notification_outbox`).Scan(&attempts, &nextAttempt); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || !parseTime(nextAttempt).Equal(now.Add(181*time.Second)) {
		t.Fatalf("gateway failure attempts=%d next=%s", attempts, nextAttempt)
	}
	now = now.Add(181 * time.Second)
	if err := a.processDueTelegramNotifications(context.Background()); err != nil {
		t.Fatal(err)
	}
	var deliveredAt string
	if err := a.db.QueryRow(`SELECT delivered_at FROM telegram_notification_outbox`).Scan(&deliveredAt); err != nil || deliveredAt == "" {
		t.Fatalf("deliveredAt=%q err=%v", deliveredAt, err)
	}
	text, _ := deliveredBody["text"].(string)
	if !strings.Contains(text, "Build &lt;passed&gt;") || !strings.Contains(text, "Sender &amp; Team") {
		t.Fatalf("卡片应转义主题与发件人: %q", text)
	}
	if strings.Contains(text, "To		:	") {
		t.Fatalf("卡片不应再显示收件人地址: %q", text)
	}
	if !strings.Contains(text, "<blockquote>Sensitive preview text") {
		t.Fatalf("正文应放进引用块: %q", text)
	}
	if mode, _ := deliveredBody["parse_mode"].(string); mode != "HTML" {
		t.Fatalf("卡片应使用 HTML parse_mode，实际 %q", mode)
	}
	markup, ok := deliveredBody["reply_markup"].(map[string]any)
	if !ok || markup["inline_keyboard"] == nil {
		t.Fatalf("reply markup=%v", deliveredBody["reply_markup"])
	}
}

func TestTelegramSettingsUnavailableWithoutEncryptionKey(t *testing.T) {
	a := newTestApp(t)
	// 夹具默认带密钥；本用例验证的是无密钥路径，显式置空。
	a.updateConfig(func(cfg *Config) { cfg.NotificationSecretKey = "" })
	stopTestWorkers(a)
	_, client := loginTelegramTestAdmin(t, a)
	var settings TelegramSettings
	if code := client.do("GET", "/api/me/telegram", nil, &settings); code != http.StatusOK || settings.Available {
		t.Fatalf("get code=%d settings=%+v", code, settings)
	}
	if code := client.do("POST", "/api/me/telegram", map[string]any{"botToken": testTelegramBotToken, "chatId": "123", "enabled": true}, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("save code=%d, want 503", code)
	}
}

func TestTelegramSettingsAreUserScopedAndCleanupOnlyPendingOutbox(t *testing.T) {
	a := newTelegramTestApp(t)
	upstreamAvailable := true
	upstreamRequests := 0
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamRequests++
		w.Header().Set("Content-Type", "application/json")
		if !upstreamAvailable {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"ok":false,"description":"temporarily unavailable"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL

	server, admin := loginTelegramTestAdmin(t, a)
	anonymous := &testClient{t: t, server: server}
	if code := anonymous.do("GET", "/api/me/telegram", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous get code=%d, want 401", code)
	}

	otherMailbox := createTestMailbox(t, admin, mustDefaultDomainID(t, a), "telegram-other", "Telegram Other", "Password123!", nil)
	other := &testClient{t: t, server: server}
	if code := other.do("POST", "/api/auth/login", map[string]string{"email": otherMailbox.Address, "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("other login code=%d", code)
	}
	if code := admin.do("POST", "/api/me/telegram", map[string]any{"botToken": testTelegramBotToken, "chatId": "111", "enabled": true, "currentPassword": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("save admin Telegram code=%d", code)
	}
	var otherInitial TelegramSettings
	if code := other.do("GET", "/api/me/telegram", nil, &otherInitial); code != http.StatusOK || otherInitial.Configured {
		t.Fatalf("other initial code=%d settings=%+v", code, otherInitial)
	}
	if code := other.do("POST", "/api/me/telegram", map[string]any{"botToken": testTelegramBotToken, "chatId": "222", "enabled": true, "currentPassword": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("save other Telegram code=%d", code)
	}
	var adminSettings TelegramSettings
	if code := admin.do("GET", "/api/me/telegram", nil, &adminSettings); code != http.StatusOK || adminSettings.ChatID != "111" {
		t.Fatalf("admin settings leaked or changed code=%d settings=%+v", code, adminSettings)
	}

	adminUser, _ := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	insertOutbox := func(id, eventKey string, delivered bool) {
		t.Helper()
		var deliveredAt any
		if delivered {
			deliveredAt = now
		}
		_, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,delivered_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, eventKey, adminUser.ID, "mailbox", "message", "rule", `{}`, now, now, now, deliveredAt)
		if err != nil {
			t.Fatal(err)
		}
	}
	insertOutbox("tgn_delivered", "telegram:delivered", true)
	insertOutbox("tgn_pending_disable", "telegram:pending-disable", false)
	requestsBeforeDisable := upstreamRequests
	upstreamAvailable = false
	if code := admin.do("POST", "/api/me/telegram", map[string]any{"botToken": "", "chatId": "111", "enabled": false}, nil); code != http.StatusOK {
		t.Fatalf("disable Telegram code=%d", code)
	}
	if upstreamRequests != requestsBeforeDisable {
		t.Fatalf("disable contacted Telegram: requests before=%d after=%d", requestsBeforeDisable, upstreamRequests)
	}
	var pending, delivered int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_outbox WHERE user_id=? AND delivered_at IS NULL`, adminUser.ID).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending after disable=%d err=%v", pending, err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_outbox WHERE user_id=? AND delivered_at IS NOT NULL`, adminUser.ID).Scan(&delivered); err != nil || delivered != 1 {
		t.Fatalf("delivered history after disable=%d err=%v", delivered, err)
	}

	upstreamAvailable = true
	if code := admin.do("POST", "/api/me/telegram", map[string]any{"botToken": "", "chatId": "111", "enabled": true, "currentPassword": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("re-enable Telegram code=%d", code)
	}
	insertOutbox("tgn_pending_delete", "telegram:pending-delete", false)
	if code := admin.do("DELETE", "/api/me/telegram", nil, nil); code != http.StatusOK {
		t.Fatalf("delete Telegram code=%d", code)
	}
	var settingsCount int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_settings WHERE user_id=?`, adminUser.ID).Scan(&settingsCount); err != nil || settingsCount != 0 {
		t.Fatalf("settings after delete=%d err=%v", settingsCount, err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_outbox WHERE user_id=? AND delivered_at IS NULL`, adminUser.ID).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending after delete=%d err=%v", pending, err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_outbox WHERE user_id=? AND delivered_at IS NOT NULL`, adminUser.ID).Scan(&delivered); err != nil || delivered != 1 {
		t.Fatalf("delivered history after delete=%d err=%v", delivered, err)
	}
	var otherSettings TelegramSettings
	if code := other.do("GET", "/api/me/telegram", nil, &otherSettings); code != http.StatusOK || !otherSettings.Configured || otherSettings.ChatID != "222" {
		t.Fatalf("other settings after admin delete code=%d settings=%+v", code, otherSettings)
	}
}

func TestTelegramWorkerHandlesTransientAndPermanentFailuresWithoutLeakingContent(t *testing.T) {
	a := newTelegramTestApp(t)
	now := time.Date(2026, time.August, 29, 14, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	responses := 0
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responses++
		w.Header().Set("Content-Type", "application/json")
		switch responses {
		case 1:
			_, _ = io.WriteString(w, `{"ok":false,"description":"temporary rejection"}`)
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "description": "upstream failure\x00" + strings.Repeat("错", 400)})
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"ok":false,"description":"invalid credentials"}`)
		}
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL

	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ciphertext, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	nowText := now.Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,bot_username,chat_id,enabled,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, user.ID, ciphertext, "blue_mail_test_bot", "123456789", 1, nowText, nowText); err != nil {
		t.Fatal(err)
	}
	payload := telegramNotificationPayload{Text: "private subject and private preview", URL: "https://mail.example.test/?mailboxId=mbx&messageId=mail"}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, "tgn_failures", "telegram:failures", user.ID, mailbox.ID, "mail", "rule", jsonEncode(payload), nowText, nowText, nowText); err != nil {
		t.Fatal(err)
	}

	if err := a.processDueTelegramNotifications(context.Background()); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var nextAttempt, lastError string
	if err := a.db.QueryRow(`SELECT attempt_count,next_attempt_at,last_error FROM telegram_notification_outbox WHERE id=?`, "tgn_failures").Scan(&attempts, &nextAttempt, &lastError); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || !parseTime(nextAttempt).Equal(now.Add(sendRetryDelay(1))) || !strings.Contains(lastError, "temporary rejection") {
		t.Fatalf("first failure attempts=%d next=%s error=%q", attempts, nextAttempt, lastError)
	}

	if _, err := a.db.Exec(`UPDATE telegram_notification_outbox SET next_attempt_at=? WHERE id=?`, nowText, "tgn_failures"); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueTelegramNotifications(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT attempt_count,last_error FROM telegram_notification_outbox WHERE id=?`, "tgn_failures").Scan(&attempts, &lastError); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || !strings.Contains(lastError, "upstream failure") || len(lastError) > 1000 || !utf8.ValidString(lastError) || strings.IndexByte(lastError, 0) >= 0 {
		t.Fatalf("second failure attempts=%d bytes=%d validUTF8=%t hasNUL=%t", attempts, len(lastError), utf8.ValidString(lastError), strings.IndexByte(lastError, 0) >= 0)
	}
	var settingsError string
	if err := a.db.QueryRow("SELECT last_error FROM telegram_notification_settings WHERE user_id=?", user.ID).Scan(&settingsError); err != nil || settingsError != lastError {
		t.Fatalf("settings error differs from outbox: %v", err)
	}

	if _, err := a.db.Exec(`UPDATE telegram_notification_outbox SET next_attempt_at=? WHERE id=?`, nowText, "tgn_failures"); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueTelegramNotifications(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT attempt_count,last_error FROM telegram_notification_outbox WHERE id=?`, "tgn_failures").Scan(&attempts, &lastError); err != nil {
		t.Fatal(err)
	}
	if attempts != telegramNotificationMaxAttempts || !strings.Contains(lastError, "invalid credentials") {
		t.Fatalf("permanent failure attempts=%d error=%q", attempts, lastError)
	}
	if strings.Contains(lastError, payload.Text) || strings.Contains(lastError, testTelegramBotToken) {
		t.Fatalf("Telegram error leaked message content or token: %q", lastError)
	}
}

func TestTelegramRequestTimeoutAndNotificationTextLimit(t *testing.T) {
	a := newTelegramTestApp(t)
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := a.callTelegramAPI(ctx, testTelegramBotToken, "sendMessage", map[string]string{"text": "private body"}); err == nil || err.Error() != "Telegram request failed" || strings.Contains(err.Error(), testTelegramBotToken) || strings.Contains(err.Error(), "private body") {
		t.Fatalf("timeout error=%v", err)
	}

	text := telegramCardText("Subject <&>", "Sender", "", "", "")
	if telegramVisibleRuneLen(text) > 4096 {
		t.Fatalf("notification text length=%d", telegramVisibleRuneLen(text))
	}
	if !strings.Contains(text, "Subject <&>") {
		t.Fatalf("card lost literal text: %q", text)
	}
}

func TestTelegramHeaderSenderSubjectAndNoAddresses(t *testing.T) {
	pinRuleDateZoneUTC(t)
	text := telegramCardText("您的临时 ChatGPT 验证码", "ChatGPT", "noreply@example.test", "me@example.test", "2026-12-04T10:53:21Z")
	lines := strings.Split(text, "\n")
	if len(lines) != 5 {
		t.Fatalf("卡片应为 5 行，实际 %d: %q", len(lines), text)
	}
	if lines[0] != "您的临时 ChatGPT 验证码" || lines[1] != telegramCardDivider {
		t.Fatalf("标题/分隔线不对: %q", text)
	}
	if !strings.HasPrefix(lines[2], "From\t:\tChatGPT") || !strings.Contains(lines[2], "noreply@example.test") {
		t.Fatalf("From 行不对: %q", lines[2])
	}
	if lines[3] != "To\t\t:\tme@example.test" {
		t.Fatalf("To 行不对: %q", lines[3])
	}
	if lines[4] != "Date\t:\t12/04 10:53" {
		t.Fatalf("Date 行不对: %q", lines[4])
	}
	if strings.Contains(text, "<blockquote>") || strings.Contains(text, "<b>") {
		t.Fatalf("卡片应是纯文本: %q", text)
	}
}

func TestTelegramReplyMarkup(t *testing.T) {
	payload := telegramNotificationPayload{Text: "新邮件", URL: "https://mail.example.test/?messageId=1", Code: "857149"}
	markup := telegramReplyMarkup(payload, "tgn_test", true, true)
	rows, _ := markup["inline_keyboard"].([][]map[string]any)
	if len(rows) != 3 {
		t.Fatalf("expected 3 button rows, got %d: %#v", len(rows), markup)
	}
	if rows[0][0]["text"] != "展开全文" || rows[0][0]["callback_data"] != "p:tgn_test" {
		t.Fatalf("展开 button wrong: %#v", rows[0])
	}
	if rows[0][1]["text"] != "AI 摘要" || rows[0][1]["callback_data"] != "s:tgn_test" {
		t.Fatalf("summary button wrong: %#v", rows[0])
	}
	if rows[1][0]["text"] != "打开邮件" || rows[1][0]["url"] != payload.URL {
		t.Fatalf("open button missing url: %#v", rows[1][0])
	}
	copyButton := rows[2][0]
	if copyButton["text"] != "复制验证码 857149" {
		t.Fatalf("unexpected copy button text: %#v", copyButton)
	}
	copyText, _ := copyButton["copy_text"].(map[string]string)
	if copyText["text"] != "857149" {
		t.Fatalf("copy_text payload wrong: %#v", copyButton)
	}

	fallback := telegramReplyMarkup(payload, "tgn_test", false, false)
	fbRows, _ := fallback["inline_keyboard"].([][]map[string]any)
	if len(fbRows) != 2 || fbRows[0][0]["callback_data"] != "p:tgn_test" || fbRows[1][0]["url"] != payload.URL {
		t.Fatalf("fallback markup wrong: %#v", fallback)
	}

	if markup := telegramReplyMarkup(telegramNotificationPayload{Text: "x"}, "", true, false); markup != nil {
		t.Fatalf("expected nil markup, got %#v", markup)
	}
}

func TestTelegramNotificationCarriesVerificationCodeButton(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)

	var mu sync.Mutex
	delivered := map[string]any{}
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = io.WriteString(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/setChatMenuButton") {
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		delivered = body
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL

	_, client := loginTelegramTestAdmin(t, a)
	if code := client.do("POST", "/api/me/telegram", map[string]any{"botToken": testTelegramBotToken, "chatId": "424242", "enabled": true, "currentPassword": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("save Telegram settings code=%d", code)
	}

	ctx := context.Background()
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	inboxID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	messageID, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mailbox.ID, FolderID: inboxID, MessageUID: newID("uid"), MessageID: "<code-test@example.test>",
		Subject: "您的临时 ChatGPT 验证码", From: "noreply@example.test", FromName: "ChatGPT", To: []string{mailbox.Address},
		SentAt: now, ReceivedAt: now,
		Snippet:  "输入此临时验证码以继续：857149",
		BodyText: "输入此临时验证码以继续：857149\n如果并非你本人尝试创建帐户，请忽略此电子邮件。",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.applyRuleActions(ctx, mailbox.ID, messageID, newID("rule"), []MailRuleAction{{Type: "telegram"}}, true); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueTelegramNotifications(ctx); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	text, _ := delivered["text"].(string)
	if !strings.HasPrefix(text, "<b>您的临时 ChatGPT 验证码</b>\nChatGPT\n\n<blockquote>") {
		t.Fatalf("卡片应为标题、发件人、正文引用块: %q", text)
	}
	if !strings.Contains(text, "输入此临时验证码以继续：857149") {
		t.Fatalf("正文应进引用块: %q", text)
	}
	if mode, _ := delivered["parse_mode"].(string); mode != "HTML" {
		t.Fatalf("卡片应使用 HTML parse_mode，实际 %q", mode)
	}
	markup, ok := delivered["reply_markup"].(map[string]any)
	if !ok {
		t.Fatalf("missing reply_markup: %#v", delivered)
	}
	rows, ok := markup["inline_keyboard"].([]any)
	if !ok || len(rows) == 0 {
		t.Fatalf("inline_keyboard=%#v", markup["inline_keyboard"])
	}
	foundCopy := false
	for _, row := range rows {
		items, _ := row.([]any)
		for _, item := range items {
			button, _ := item.(map[string]any)
			if copyText, _ := button["copy_text"].(map[string]any); copyText["text"] == "857149" {
				foundCopy = true
			}
		}
	}
	if !foundCopy {
		t.Fatalf("copy_text button missing: %#v", rows)
	}
}

// 外部邮箱导入的邮件，推送深链必须带 externalAccountId：网页端只从
// external 视图读这类邮件，少了这个参数点进去就是「内容不存在」。
func TestTelegramMessageURLIncludesExternalAccount(t *testing.T) {
	a := &App{}
	a.setConfig(Config{PublicBaseURL: "https://mail.example.test"})
	plain := a.telegramMessageURLFor("mbx_1", "mail_1", "")
	external := a.telegramMessageURLFor("mbx_1", "mail_1", "ximap_1")
	if strings.Contains(plain, "externalAccountId=") {
		t.Fatalf("普通邮件不该带 externalAccountId: %q", plain)
	}
	if !strings.Contains(external, "externalAccountId=ximap_1") {
		t.Fatalf("外部邮件深链缺少 externalAccountId: %q", external)
	}
	if !strings.Contains(external, "mailboxId=mbx_1") || !strings.Contains(external, "messageId=mail_1") {
		t.Fatalf("深链缺少邮箱或邮件参数: %q", external)
	}
}

func TestTelegramCallAcceptsBooleanResult(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL
	if _, err := a.callTelegramAPI(context.Background(), testTelegramBotToken, "setWebhook", map[string]any{}); err != nil {
		t.Fatalf("setWebhook boolean result rejected: %v", err)
	}
}

func TestTelegramAPIKeepsRequestsAndCredentialsAtConfiguredEndpoint(t *testing.T) {
	a := newTelegramTestApp(t)
	forwarded := make(chan struct{}, 1)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded <- struct{}{}
		json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))
	defer other.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "description": "Invalid request to " + r.URL.Path})
	}))
	defer api.Close()
	a.telegramAPIBaseURL = api.URL
	_, err := a.callTelegramAPI(t.Context(), testTelegramBotToken, "sendMessage", map[string]string{"text": "private notification"})
	if err == nil || len(forwarded) != 0 {
		t.Errorf("redirect err=%v forwarded=%d", err, len(forwarded))
	}
	_, err = a.callTelegramAPI(t.Context(), testTelegramBotToken, "getMe", nil)
	if err == nil || strings.Contains(err.Error(), testTelegramBotToken) {
		t.Error("provider error must not echo bot credentials")
	}
}

func TestTelegramManualResendCooldownHint(t *testing.T) {
	a := newTelegramTestApp(t)
	start := a.now().UTC().Truncate(telegramNotificationManualCooldown).Add(9500 * time.Millisecond)
	now := start
	a.setNow(func() time.Time { return now })
	_, client := loginTelegramTestAdmin(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	secret, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	inbox, err := a.ensureFolder(ctx, mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.insertMessage(ctx, storedMessage{MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<resend@example.test>", From: "sender@example.test", To: []string{mb.Address}, Subject: "manual", BodyText: "private mail", ReceivedAt: start, SentAt: start}, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/mail/messages/" + id + "/telegram"
	check := func(want int, after string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, client.server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(client.cookie)
		resp, err := client.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want || resp.Header.Get("Retry-After") != after {
			t.Fatalf("at %v code=%d Retry-After=%q want %d %q", now, resp.StatusCode, resp.Header.Get("Retry-After"), want, after)
		}
	}
	check(http.StatusConflict, "")
	if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)", user.ID, secret, queueTimestamp(now), queueTimestamp(now)); err != nil {
		t.Fatal(err)
	}
	for _, target := range []struct{ table, id string }{{"mailboxes", mb.ID}, {"domains", mb.DomainID}} {
		setStatus := func(status string) {
			t.Helper()
			if _, err := a.db.Exec("UPDATE "+target.table+" SET status=? WHERE id=?", status, target.id); err != nil {
				t.Fatal(err)
			}
		}
		setStatus("disabled")
		check(http.StatusConflict, "")
		setStatus("active")
	}
	check(http.StatusOK, "")
	check(http.StatusTooManyRequests, "10")
	now = start.Add(1200 * time.Millisecond)
	// 模拟已通过预检但在下一个固定窗口才执行 INSERT 的请求。
	if added, err := a.enqueueTelegramNotification(ctx, user.ID, mb.ID, id, "manual:"+now.Truncate(telegramNotificationManualCooldown).Format("20060102150405"), true); err != nil || added {
		t.Fatalf("cross-window duplicate added=%v err=%v", added, err)
	}
	check(http.StatusTooManyRequests, "9")
	now = start.Add(telegramNotificationManualCooldown - time.Nanosecond)
	check(http.StatusTooManyRequests, "1")
	now = start.Add(telegramNotificationManualCooldown)
	check(http.StatusOK, "")
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM telegram_notification_outbox WHERE message_id=?", id).Scan(&count); err != nil || count != 2 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}

func TestTelegramCompactPreviewLineBreaks(t *testing.T) {
	cjk := strings.Repeat("文", 15)
	text := strings.Repeat("x", 30)
	for _, tc := range []struct{ name, first, second string }{
		{"closing punctuation", cjk, "好，明天见"},
		{"closing pair", strings.Repeat("文", 14), "好！”"},
		{"opening bracket", cjk, "《通知》"},
		{"accent", text + "ae\u0301", "z"},
		{"skin tone", text + "👍🏽", "好"},
		{"joined emoji", text + "👩‍💻", "完成"},
		{"flag", text + "x", "🇨🇳行程"},
		{"emoji variation", text + "x", "✈️出发"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.first + tc.second
			if got := telegramBodyHTML(body, false); got != tc.first+"\n"+tc.second {
				t.Errorf("compact preview = %q", got)
			}
			if got := telegramBodyHTML(body, true); got != body {
				t.Errorf("expanded text changed: %q", got)
			}
			if width := telegramDisplayWidth(tc.first); width > telegramBodyLineMaxColumns {
				t.Errorf("line width = %d", width)
			}
		})
	}
}
