package app

import (
	"context"
	"strings"
	"testing"
	"time"
)

func BenchmarkExhaustedOutboxPoll(b *testing.B) {
	for _, name := range []string{"webhook", "telegram"} {
		b.Run(name, func(b *testing.B) {
			a := benchNewApp(b)
			calls := countDeliverySQL(b, a)
			a.updateConfig(func(cfg *Config) {
				cfg.NotificationSecretKey = "test"
				cfg.StatusWebhookURL = "http://127.0.0.1"
				cfg.StatusWebhookSecret = "test"
				cfg.StatusWebhookAllowPrivateHosts = true
			})
			now := a.now().UTC()
			a.setNow(func() time.Time { return now })
			stamp := queueTimestamp(now.Add(-time.Hour))
			var poll func(context.Context) error
			var seed string
			var attempts int
			switch name {
			case "webhook":
				poll = a.processDueStatusWebhooks
				attempts = statusWebhookMaxAttempts
				seed = `INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at)
 SELECT 'wh-'||i,'event-'||i,'event',mb.id,'{}',?,?,?,?`
			case "telegram":
				poll = a.processDueTelegramNotifications
				attempts = telegramNotificationMaxAttempts
				seed = `INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at)
 SELECT 'tg-'||i,'event-'||i,mb.user_id,mb.id,'message','rule','{}',?,?,?,?`
			}
			if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<20000) `+seed+` FROM seq CROSS JOIN (SELECT user_id,id FROM mailboxes LIMIT 1) mb`, attempts, stamp, stamp, stamp); err != nil {
				b.Fatal(err)
			}
			calls.Store(0)
			for b.Loop() {
				if err := poll(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
			if calls.Load() != int64(b.N)*2 {
				b.Fatalf("unexpected SQL count %d", calls.Load())
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func TestOutboxPollUsesRetryBudgetIndexes(t *testing.T) {
	a := newTestApp(t)
	now := queueTimestamp(a.now())
	for _, tc := range []struct {
		sql, index string
		args       []any
	}{
		{sendQueuePollSQL, "idx_send_queue_auto_retry_due", []any{now, now, now, now}},
		{webhookPollSQL, "idx_webhook_ready", []any{now, now}},
		{telegramPollSQL, "idx_telegram_ready", []any{now, now, now}},
	} {
		rows, err := a.db.Query("EXPLAIN QUERY PLAN "+tc.sql, tc.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			plan += detail + " | "
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan, tc.index) || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("want ordered seek on %s, got %s", tc.index, plan)
		}
	}
}
