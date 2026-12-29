package app

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTelegramManualCooldownUsesIndexedTimestampRange(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	calls := countDeliverySQL(t, a)
	cutoff := time.Date(2026, 8, 29, 14, 0, 0, 500000000, time.UTC)
	insert := func(id, messageID string, created time.Time) {
		t.Helper()
		stamp := queueTimestamp(created)
		if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
 VALUES(?,?,?,?,?,'rule','{}',?,?,?)`, id, id, user.ID, mb.ID, messageID, stamp, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	insert("cooldown-old", "target", cutoff.Add(-time.Nanosecond))
	insert("cooldown-boundary", "target", cutoff)
	insert("cooldown-recent", "target", cutoff.Add(time.Nanosecond))
	insert("other-message", "other", cutoff.Add(time.Second))
	calls.Store(0)
	wait, err := a.telegramManualCooldownRemaining(t.Context(), user.ID, "target", cutoff.Add(telegramNotificationManualCooldown))
	if err != nil || wait != time.Nanosecond || calls.Load() != 1 {
		t.Fatalf("wait=%v SQL=%d err=%v", wait, calls.Load(), err)
	}
	wait, err = a.telegramManualCooldownRemaining(t.Context(), user.ID, "missing", cutoff.Add(telegramNotificationManualCooldown))
	if err != nil || wait != 0 {
		t.Fatalf("missing message wait=%v err=%v", wait, err)
	}
	rows, err := a.db.Query(`EXPLAIN QUERY PLAN `+telegramNotificationRecentQuery, user.ID, "target", queueTimestamp(cutoff))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if detail := strings.Join(plan, " | "); !strings.Contains(detail, "USING COVERING INDEX idx_telegram_cooldown") || !strings.Contains(detail, "message_id=? AND created_at>?") {
		t.Fatalf("cooldown query did not seek the message and time range in the covering index: %s", detail)
	}
}

func BenchmarkTelegramManualCooldown(b *testing.B) {
	a := benchNewApp(b)
	var userID, mailboxID string
	if err := a.db.QueryRowContext(b.Context(), `SELECT user_id,id FROM mailboxes ORDER BY created_at LIMIT 1`).Scan(&userID, &mailboxID); err != nil {
		b.Fatal(err)
	}
	now := time.Date(2026, 8, 29, 14, 0, 0, 500000000, time.UTC)
	stamp := queueTimestamp(now)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<20000)
 INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
 SELECT 'cool-'||i,'cool-'||i,?,?,'target','rule','{}',?,?,? FROM seq`, userID, mailboxID, stamp, stamp, stamp); err != nil {
		b.Fatal(err)
	}
	calls := countDeliverySQL(b, a)
	b.Run("indexed_latest", func(b *testing.B) {
		calls.Store(0)
		b.ResetTimer()
		for b.Loop() {
			if _, err := a.telegramManualCooldownRemaining(b.Context(), userID, "target", now.Add(telegramNotificationManualCooldown-time.Second)); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	})
	b.Run("wrapped_count", func(b *testing.B) {
		calls.Store(0)
		b.ResetTimer()
		for b.Loop() {
			var count int
			if err := a.db.QueryRowContext(b.Context(), `SELECT COUNT(1) FROM telegram_notification_outbox
 WHERE user_id=? AND message_id=? AND julianday(created_at)>julianday(?)`, userID, "target", queueTimestamp(now.Add(-time.Second))).Scan(&count); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	})
}

func BenchmarkTelegramManualCooldownSparseMessage(b *testing.B) {
	a := benchNewApp(b)
	var userID, mailboxID string
	if err := a.db.QueryRowContext(b.Context(), `SELECT user_id,id FROM mailboxes LIMIT 1`).Scan(&userID, &mailboxID); err != nil {
		b.Fatal(err)
	}
	now := a.now().UTC()
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<50000)
 INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
 SELECT 'sparse-'||i,'sparse-'||i,?,?,CASE WHEN i=1 THEN 'target' ELSE 'other-'||i END,'rule','{}',?,?,? FROM seq`,
		userID, mailboxID, queueTimestamp(now), queueTimestamp(now), queueTimestamp(now)); err != nil {
		b.Fatal(err)
	}
	calls := countDeliverySQL(b, a)
	for _, id := range []string{"target", "missing"} {
		b.Run(id, func(b *testing.B) {
			calls.Store(0)
			var want time.Duration
			if id == "target" {
				want = telegramNotificationManualCooldown
			}
			for b.Loop() {
				if remaining, err := a.telegramManualCooldownRemaining(b.Context(), userID, id, now); err != nil || remaining != want {
					b.Fatalf("cooldown=%s want=%s err=%v", remaining, want, err)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func BenchmarkTelegramOutboxIdlePoll(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	a.updateConfig(func(cfg *Config) { cfg.NotificationSecretKey = "test" })
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	stamp := queueTimestamp(now)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<20000)
 INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,delivered_at)
 SELECT 'tg-'||i,'event-'||i,mb.user_id,mb.id,'message','rule','{}',?,?,?,CASE WHEN i%2=0 THEN ? END
 FROM seq CROSS JOIN (SELECT user_id,id FROM mailboxes LIMIT 1) mb`, queueTimestamp(now.Add(time.Hour)), stamp, stamp, stamp); err != nil {
		b.Fatal(err)
	}
	calls.Store(0)
	for b.Loop() {
		if err := a.processDueTelegramNotifications(b.Context()); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestTelegramOutboxIndexedPollAndClaim(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	calls := countDeliverySQL(t, a)
	now := time.Date(2026, 8, 29, 14, 0, 0, 500000000, time.UTC)
	a.setNow(func() time.Time { return now })
	cutoff := now.Add(-30 * 24 * time.Hour)
	insert := func(id string, due, updated time.Time, delivered any) {
		t.Helper()
		if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,delivered_at,delivered_parts)
 VALUES(?,?,?,?,'msg','rule','{}',?,?,?,?,2)`, id, id, user.ID, mb.ID, due.Format(time.RFC3339Nano), queueTimestamp(now), updated.Format(time.RFC3339Nano), delivered); err != nil {
			t.Fatal(err)
		}
	}
	insert("past", now.Truncate(time.Second), now, nil)
	insert("future", now.Add(100*time.Millisecond), now, nil)
	insert("expired", now, cutoff.Truncate(time.Second), queueTimestamp(cutoff))
	insert("boundary", now, cutoff, queueTimestamp(cutoff))
	// 无 Telegram 设置，到期行被 worker 丢弃；未来任务和清理边界上的历史记录应保留。
	if err := a.processDueTelegramNotifications(t.Context()); err != nil {
		t.Fatal(err)
	}
	var ids string
	if err := a.db.QueryRow("SELECT group_concat(id,',') FROM (SELECT id FROM telegram_notification_outbox ORDER BY id)").Scan(&ids); err != nil || ids != "boundary,future" {
		t.Fatalf("remaining=%q err=%v", ids, err)
	}
	now = now.Add(time.Second)
	calls.Store(0)
	item, err := a.claimTelegramNotification(t.Context(), "future")
	if err != nil || item.attempt != 1 || item.deliveredParts != 2 || item.leaseToken == "" || item.payload != "{}" || calls.Load() != 1 {
		t.Fatalf("attempt=%d parts=%d SQL=%d err=%v", item.attempt, item.deliveredParts, calls.Load(), err)
	}
}

func BenchmarkTelegramCompactPreview(b *testing.B) {
	for _, tc := range []struct{ name, body string }{
		{"paragraph", strings.Repeat("外部邮件正文", 50000)},
		{"lines", strings.Repeat("a short line with words\r\n", 40000)},
		{"words", strings.Repeat("a short line with words ", 40000)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var result string
			for b.Loop() {
				result = telegramBodyHTML(tc.body, false)
			}
			if !strings.HasSuffix(result, "\n"+telegramTruncatedHint) || strings.Count(result, "\n") != telegramBodyMaxLines {
				b.Fatalf("preview length=%d", len(result))
			}
		})
	}
}

func TestTelegramCompactPreviewFormatting(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{" \r\n  first\t  line \n\n  \n •\u3000item\r\n\n\tlast & <end>\n\n", "first line\n• item\n\nlast &amp; &lt;end&gt;"},
		{"one\n\n•\n\n•two", "one\n\n•\n\n•two"},
		{strings.Repeat("甲", 15) + " a b", strings.Repeat("甲", 15) + " a\nb"},
		{strings.Repeat("x\n", 12) + " \t\n", strings.TrimSuffix(strings.Repeat("x\n", 12), "\n")},
		{strings.Repeat("x\n", 11) + "\n\n•\tend", strings.Repeat("x\n", 11) + "• end"},
		{"before HTTPS://example.test/?a=1&b=2 after", "before\nHTTPS://example.test/?a=1&amp;b=2\nafter"},
	} {
		if got := telegramBodyHTML(tc.body, false); got != tc.want {
			t.Errorf("input=%q got=%q want=%q", tc.body, got, tc.want)
		}
	}
	lines, truncated := telegramWrapBody("甲乙丙", 1, 2)
	if !truncated || strings.Join(lines, "|") != "甲|乙" {
		t.Errorf("wide runes: lines=%q truncated=%v", lines, truncated)
	}
}

func seedTelegramBackfill(tb testing.TB, a *App) (string, string, string) {
	tb.Helper()
	a.updateConfig(func(c *Config) { c.NotificationSecretKey = "test"; c.TelegramNotifyMaxAgeMinutes = 60 })
	var mailbox, owner string
	if err := a.db.QueryRow("SELECT id,user_id FROM mailboxes LIMIT 1").Scan(&mailbox, &owner); err != nil {
		tb.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,webhook_secret,created_at,updated_at) VALUES(?,'unused','123',1,'test',?,?)`, owner, stamp, stamp); err != nil {
		tb.Fatal(err)
	}
	inbox, err := a.ensureFolder(tb.Context(), mailbox, "Inbox")
	if err != nil {
		tb.Fatal(err)
	}
	old := a.now().Add(-24 * time.Hour)
	id, err := a.insertMessage(tb.Context(), storedMessage{MailboxID: mailbox, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<notify@example.test>", From: "sender@example.test", ReceivedAt: old, SentAt: old, BodyText: strings.Repeat("x", 1<<20)}, nil)
	if err != nil {
		tb.Fatal(err)
	}
	return owner, mailbox, id
}

func BenchmarkTelegramBackfill(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	user, mailbox, id := seedTelegramBackfill(b, a)
	calls.Store(0)
	for b.Loop() {
		if added, err := a.enqueueTelegramNotification(b.Context(), user, mailbox, id, "rule", false); added || err != nil {
			b.Fatalf("added=%t err=%v", added, err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestTelegramBackfillSkipsBodyAndManualResendKeepsLink(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	user, mailbox, id := seedTelegramBackfill(t, a)
	a.updateConfig(func(c *Config) { c.PublicBaseURL = "https://mail.example.test" })
	calls.Store(0)
	if added, err := a.enqueueTelegramNotification(t.Context(), user, mailbox, id, "rule", false); added || err != nil || calls.Load() != 2 {
		t.Fatalf("automatic added=%t err=%v SQL=%d", added, err, calls.Load())
	}
	_, account := seedExternalIMAPUIDBatch(t, a, 1)
	if _, err := a.db.Exec("UPDATE external_imap_messages SET local_message_id=? WHERE account_id=?", id, account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET body_text='manual body' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	if added, err := a.enqueueTelegramNotification(t.Context(), user, mailbox, id, "manual", true); !added || err != nil || calls.Load() != 4 {
		t.Fatalf("manual added=%t err=%v SQL=%d", added, err, calls.Load())
	}
	var url, body string
	if err := a.db.QueryRow(`SELECT json_extract(payload_json,'$.url'),json_extract(payload_json,'$.body') FROM telegram_notification_outbox WHERE message_id=?`, id).Scan(&url, &body); err != nil || !strings.Contains(url, "externalAccountId="+account.ID) || body != "manual body" {
		t.Fatalf("link=%q body=%q err=%v", url, body, err)
	}
}

func seedTelegramRuleReplay(tb testing.TB, a *App) (string, string, string) {
	tb.Helper()
	user, mailbox, id := seedTelegramBackfill(tb, a)
	if _, err := a.db.Exec("UPDATE messages SET received_at=? WHERE id=?", queueTimestamp(a.now()), id); err != nil {
		tb.Fatal(err)
	}
	if added, err := a.enqueueTelegramNotification(tb.Context(), user, mailbox, id, "rule", false); !added || err != nil {
		tb.Fatalf("first enqueue added=%t err=%v", added, err)
	}
	return user, mailbox, id
}

func BenchmarkTelegramRuleReplay(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	user, mailbox, id := seedTelegramRuleReplay(b, a)
	calls.Store(0)
	for b.Loop() {
		if added, err := a.enqueueTelegramNotification(b.Context(), user, mailbox, id, "rule", false); added || err != nil {
			b.Fatalf("replay added=%t err=%v", added, err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestTelegramRuleReplaySkipsBody(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	user, mailbox, id := seedTelegramRuleReplay(t, a)
	for _, tc := range []struct {
		rule  string
		added bool
		sql   int64
	}{{"rule", false, 2}, {"other", true, 4}} {
		calls.Store(0)
		added, err := a.enqueueTelegramNotification(t.Context(), user, mailbox, id, tc.rule, false)
		if err != nil || added != tc.added || calls.Load() != tc.sql {
			t.Fatalf("rule=%s added=%t SQL=%d err=%v", tc.rule, added, calls.Load(), err)
		}
	}
}

func seedTelegramPreflight(tb testing.TB, a *App) telegramNotificationOutboxItem {
	tb.Helper()
	var userID, mailboxID string
	if err := a.db.QueryRow("SELECT m.user_id,m.id FROM mailboxes m JOIN users u ON m.user_id=u.id WHERE u.role='admin' LIMIT 1").Scan(&userID, &mailboxID); err != nil {
		tb.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,'fixture','123',1,?,?)", userID, stamp, stamp); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
 VALUES('preflight','event',?,?,'msg','rule','{}',?,?,?)`, userID, mailboxID, stamp, stamp, stamp); err != nil {
		tb.Fatal(err)
	}
	item, err := a.claimTelegramNotification(tb.Context(), "preflight")
	if err != nil {
		tb.Fatal(err)
	}
	return item
}

func BenchmarkTelegramDeliveryPreflight(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	item := seedTelegramPreflight(b, a)
	for _, role := range []string{"admin", "user"} {
		b.Run(role, func(b *testing.B) {
			if _, err := a.db.Exec("UPDATE users SET role=? WHERE id=?", role, item.userID); err != nil {
				b.Fatal(err)
			}
			calls.Store(0)
			for b.Loop() {
				settings, err := a.telegramDeliverySettings(b.Context(), item)
				if err != nil || !settings.Enabled || settings.ChatID != "123" {
					b.Fatalf("enabled=%t err=%v", settings.Enabled, err)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func TestTelegramDeliveryPreflight(t *testing.T) {
	a := newTelegramTestApp(t)
	calls := countDeliverySQL(t, a)
	item := seedTelegramPreflight(t, a)
	for _, tc := range []struct {
		role string
		want int64
	}{{"admin", 1}, {"user", 2}} {
		if _, err := a.db.Exec("UPDATE users SET role=? WHERE id=?", tc.role, item.userID); err != nil {
			t.Fatal(err)
		}
		calls.Store(0)
		settings, err := a.telegramDeliverySettings(t.Context(), item)
		if err != nil || !settings.Enabled || settings.UserID != item.userID || settings.ChatID != "123" || calls.Load() != tc.want {
			t.Fatalf("role=%s enabled=%t SQL=%d err=%v", tc.role, settings.Enabled, calls.Load(), err)
		}
	}
	// Permissions must be re-read, and a stale worker cannot remove the new owner's row.
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id=?", PermissionGroupRegular); err != nil {
		t.Fatal(err)
	}
	stale := item
	stale.leaseToken = "expired"
	for _, check := range []struct {
		item telegramNotificationOutboxItem
		want int
	}{{stale, 1}, {item, 0}} {
		if _, err := a.telegramDeliverySettings(t.Context(), check.item); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("revoked preflight err=%v", err)
		}
		var count int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM telegram_notification_outbox WHERE id=?", item.id).Scan(&count); err != nil || count != check.want {
			t.Fatalf("remaining=%d want=%d err=%v", count, check.want, err)
		}
	}
}
