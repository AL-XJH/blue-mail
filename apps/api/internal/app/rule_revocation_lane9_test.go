package app

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

func TestLane9RuleRevocationDuringInboundActions(t *testing.T) {
	a := newTelegramTestApp(t)
	_, client := loginTelegramTestAdmin(t, a)
	ctx := t.Context()
	user, mb := defaultAdminUserAndMailbox(t, a)
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false })
	var calls atomic.Int32
	bot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"ok":true,"result":{"message_id":81}}`)
	}))
	defer bot.Close()
	a.telegramAPIBaseURL = bot.URL
	cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at)
 VALUES(?,?,'123',1,?,?)`, user.ID, cipher, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	target := seedVerifiedForwardRecipients(t, a, user.ID)[0]
	var rule MailRule
	if code := client.do("POST", "/api/me/rules", map[string]any{
		"mailboxId": mb.ID, "name": "star before delivery",
		"conditions": []MailRuleCondition{{Field: "all"}},
		"actions":    []MailRuleAction{{Type: "star"}, {Type: "telegram"}, {Type: "forward", Value: target}},
	}, &rule); code != http.StatusCreated {
		t.Fatalf("create rule HTTP %d", code)
	}

	if _, err := a.db.Exec("UPDATE users SET role='user' WHERE id=?", user.ID); err != nil {
		t.Fatal(err)
	}
	setPermissions := func(grants []string) {
		t.Helper()
		if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", jsonEncode(grants), PermissionGroupRegular); err != nil {
			t.Fatal(err)
		}
	}
	all := []string{PermissionMailRules, PermissionMailAccess, PermissionMailRead, PermissionMailSend}
	for i, tc := range []struct {
		name                   string
		grants                 []string
		wantSMTP, wantTelegram int
	}{
		{"unchanged", all, 1, 1},
		{"send-revoked", all[:3], 0, 1},
		{"read-revoked", []string{PermissionMailRules, PermissionMailAccess, PermissionMailSend}, 0, 0},
		{"rules-revoked", all[1:], 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPermissions(all)
			id, msg, _ := insertInboxMessage(t, a, ctx, mb.ID, fmt.Sprintf("<held%d@example.test>", i), false)
			// 第一项星标动作阻塞在消息锁上，此时入站引擎已匹配规则但还未执行外发动作。
			release := sync.OnceFunc(a.lockMaildirMessage(id))
			done := make(chan struct{})
			go func() { defer close(done); a.applyInboundControls(ctx, id, mb.ID, msg.From, msg.Subject) }()
			defer func() { release(); <-done }()
			waitForMaildirLockWaiters(t, a, id, 1)
			setPermissions(tc.grants)
			release()
			<-done
			// 恢复权限后才轮询，避免 worker 的二次检查掩盖入队时的错误。
			setPermissions(all)
			var forwards, notifications int
			if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM send_queue WHERE source=? AND message_id=?),
 (SELECT COUNT(*) FROM telegram_notification_outbox WHERE rule_id=? AND message_id=?)`, ruleForwardSource(rule.ID), "local:"+id, rule.ID, id).Scan(&forwards, &notifications); err != nil || forwards != tc.wantSMTP || notifications != tc.wantTelegram {
				t.Fatalf("queued forwards=%d notifications=%d err=%v", forwards, notifications, err)
			}
			before, accepted := smtp.snapshot()
			previous := calls.Load()
			if err := a.processDueSendQueue(ctx); err != nil {
				t.Fatal(err)
			}
			if err := a.processDueTelegramNotifications(ctx); err != nil {
				t.Fatal(err)
			}
			if after, n := smtp.snapshot(); len(after)-len(before) != tc.wantSMTP || n-accepted != tc.wantSMTP || int(calls.Load()-previous) != tc.wantTelegram {
				t.Fatalf("SMTP attempts=%d accepted=%d Telegram=%d", len(after)-len(before), n-accepted, calls.Load()-previous)
			}
		})
	}
}
