package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// 同一封信命中两条规则。第一条已部分转发，第二条还在排队。
// 在撤销转发时模拟持久化失败，确保先删除的规则和 Telegram 通知一起回滚。
func TestLane9RuleRemovalAfterPartialForward(t *testing.T) {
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
		io.WriteString(w, `{"ok":true,"result":{"message_id":91}}`)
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
	addRule := func(targets []string) string {
		t.Helper()
		actions := []MailRuleAction{{Type: "telegram"}}
		for _, target := range targets {
			actions = append(actions, MailRuleAction{Type: "forward", Value: target})
		}
		var rule MailRule
		code := client.do("POST", "/api/me/rules", map[string]any{
			"mailboxId": mb.ID, "name": "notify and forward to " + targets[0],
			"conditions": []MailRuleCondition{{Field: "all"}}, "actions": actions,
		}, &rule)
		if code != http.StatusCreated || rule.ID == "" {
			t.Fatalf("create rule HTTP %d", code)
		}
		return rule.ID
	}
	targets := seedVerifiedForwardRecipients(t, a, user.ID)[:3]
	remove, keep := addRule(targets[:2]), addRule(targets[2:])
	id, msg, _ := insertInboxMessage(t, a, ctx, mb.ID, "<dispatch@example.test>", false)
	a.applyInboundControls(ctx, id, mb.ID, msg.From, msg.Subject)
	forward := func(rule string) string {
		t.Helper()
		var queueID string
		if err := a.db.QueryRow("SELECT id FROM send_queue WHERE source=? AND message_id=?", ruleForwardSource(rule), "local:"+id).Scan(&queueID); err != nil {
			t.Fatal(err)
		}
		return queueID
	}
	first, second := forward(remove), forward(keep)
	notices := func(rule string, total, done int) {
		t.Helper()
		var n, d int
		if err := a.db.QueryRow("SELECT COUNT(*),COUNT(delivered_at) FROM telegram_notification_outbox WHERE message_id=? AND rule_id=?", id, rule).Scan(&n, &d); err != nil || n != total || d != done {
			t.Fatalf("rule %s notices=%d delivered=%d want %d/%d err=%v", rule, n, d, total, done, err)
		}
	}
	notices(remove, 1, 0)
	notices(keep, 1, 0)
	smtp.setRcptCode(targets[1], 451)
	a.processSendQueueItem(ctx, first)
	status, attempts, _, due := queueRow(t, a, first)
	if status != "failed" || attempts != 1 || due.IsZero() {
		t.Fatalf("first attempt=%s count=%d due=%v", status, attempts, due)
	}
	if got, n := smtp.snapshot(); len(got) != 1 || n != 1 || !slices.Equal(got[0].Rcpts, targets[:2]) {
		t.Fatalf("partial forward attempts=%v accepted=%d", got, n)
	}
	deletePath := "/api/me/rules/" + remove
	addressPath := "/api/me/forward-addresses/" + forwardAddressID(targets[1])
	if _, err := a.db.Exec(`CREATE TRIGGER fail_cancel BEFORE UPDATE OF status ON send_queue
 WHEN NEW.status='canceled' BEGIN SELECT RAISE(ABORT,'cancel unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if code := client.do("DELETE", deletePath, nil, nil); code != http.StatusInternalServerError {
		t.Fatalf("failed delete HTTP %d", code)
	}
	if _, err := a.db.Exec("DROP TRIGGER fail_cancel"); err != nil {
		t.Fatal(err)
	}
	notices(remove, 1, 0)
	if code := client.do("DELETE", addressPath, nil, nil); code != http.StatusConflict {
		t.Fatalf("rule no longer protects destination after rollback: HTTP %d", code)
	}
	if state, n, _, next := queueRow(t, a, first); state != status || n != attempts || !next.Equal(due) {
		t.Fatalf("rollback changed retry: %s/%d/%v", state, n, next)
	}
	if code := client.do("DELETE", deletePath, nil, nil); code != http.StatusOK {
		t.Fatalf("retry delete HTTP %d", code)
	}
	notices(remove, 0, 0)
	notices(keep, 1, 0)
	if state, n, _, _ := queueRow(t, a, first); state != "canceled" || n != 1 {
		t.Fatalf("after delete: %s/%d", state, n)
	}
	// 保留验证地址到两轮扫描之后，避免地址失效掩盖了取消失败。
	smtp.setRcptCode(targets[1], 250)
	a.setNow(func() time.Time { return due.Add(time.Second) })
	for range 2 {
		if err := a.processDueSendQueue(ctx); err != nil {
			t.Fatal(err)
		}
		if err := a.processDueTelegramNotifications(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got, n := smtp.snapshot(); len(got) != 2 || n != 2 || !slices.Equal(got[1].Rcpts, targets[2:]) {
		t.Fatalf("after deletion attempts=%v accepted=%d", got, n)
	}
	if state, n, _, _ := queueRow(t, a, second); state != "delivered" || n != 1 {
		t.Fatalf("sibling forward: %s/%d", state, n)
	}
	notices(remove, 0, 0)
	notices(keep, 1, 1)
	if calls.Load() != 1 {
		t.Fatalf("bot calls=%d", calls.Load())
	}
	if code := client.do("DELETE", addressPath, nil, nil); code != http.StatusOK {
		t.Fatalf("destination still in use: HTTP %d", code)
	}
}
