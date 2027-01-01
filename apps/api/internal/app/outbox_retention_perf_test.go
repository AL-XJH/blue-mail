package app

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type outboxRetentionCase struct {
	name, table, columns, values string
	maxAttempts                  int
	poll                         func(*App, context.Context) error
}

var outboxRetentionCases = []outboxRetentionCase{
	{"webhook", "status_webhook_outbox", "event_type,mailbox_id", "'event',mb.id", statusWebhookMaxAttempts, (*App).processDueStatusWebhooks},
	{"telegram", "telegram_notification_outbox", "user_id,mailbox_id,message_id,rule_id", "mb.user_id,mb.id,'message','rule'", telegramNotificationMaxAttempts, (*App).processDueTelegramNotifications},
}

func (tc outboxRetentionCase) insertSQL() string {
	return "INSERT INTO " + tc.table + "(id,event_key," + tc.columns + ",payload_json,attempt_count,next_attempt_at,created_at,updated_at,delivered_at)"
}

func setupOutboxRetentionPoll(a *App) time.Time {
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) {
		cfg.NotificationSecretKey = "test"
		cfg.StatusWebhookURL = "http://127.0.0.1"
		cfg.StatusWebhookSecret = "test"
		cfg.StatusWebhookAllowPrivateHosts = true
	})
	now := time.Date(2026, 8, 29, 14, 0, 0, 500000000, time.UTC)
	a.setNow(func() time.Time { return now })
	return now
}

func BenchmarkOutboxCleanupWithOldPendingRows(b *testing.B) {
	for _, tc := range outboxRetentionCases {
		b.Run(tc.name, func(b *testing.B) {
			a := benchNewApp(b)
			now := setupOutboxRetentionPoll(a)
			old, future := queueTimestamp(now.Add(-31*24*time.Hour)), queueTimestamp(now.Add(time.Hour))
			query := "WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<50000) " + tc.insertSQL() +
				" SELECT 'cleanup-'||i,'cleanup-'||i," + tc.values + ",'{}', CASE WHEN i%100=0 THEN ? ELSE 1 END,?, ?,CASE WHEN i%100=0 THEN ? ELSE ? END," +
				" CASE WHEN i%200=0 THEN ? END FROM seq CROSS JOIN (SELECT user_id,id FROM mailboxes LIMIT 1) mb"
			if _, err := a.db.Exec(query, tc.maxAttempts, future, old, queueTimestamp(now), old, queueTimestamp(now)); err != nil {
				b.Fatal(err)
			}
			calls := countDeliverySQL(b, a)
			for b.Loop() {
				if err := tc.poll(a, b.Context()); err != nil {
					b.Fatal(err)
				}
			}
			if calls.Load() != int64(b.N) {
				b.Fatalf("unexpected SQL count %d", calls.Load())
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func TestOutboxCleanupPreservesPendingAndRetentionBoundary(t *testing.T) {
	for i, tc := range outboxRetentionCases {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			now := setupOutboxRetentionPoll(a)
			cutoff := now.Add(-30 * 24 * time.Hour)
			old := queueTimestamp(cutoff.Add(-time.Millisecond))
			delivered := queueTimestamp(cutoff.Add(-time.Hour))
			for _, row := range []struct {
				id, updated string
				attempts    int
				delivered   any
			}{
				{"old-delivered", old, tc.maxAttempts - 1, delivered},
				{"old-exhausted", old, tc.maxAttempts, nil},
				{"old-both", old, tc.maxAttempts, delivered},
				{"old-pending", old, tc.maxAttempts - 1, nil},
				{"boundary-delivered", queueTimestamp(cutoff), 1, delivered},
				{"boundary-exhausted", queueTimestamp(cutoff), tc.maxAttempts, nil},
				{"new-delivered", queueTimestamp(cutoff.Add(time.Millisecond)), 1, delivered},
			} {
				query := tc.insertSQL() + " SELECT ?,?," + tc.values + ",'{}',?,?,?,?,? FROM (SELECT user_id,id FROM mailboxes LIMIT 1) mb"
				if _, err := a.db.Exec(query, row.id, row.id, row.attempts, queueTimestamp(now.Add(time.Hour)), old, row.updated, row.delivered); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "telegram" {
				query := tc.insertSQL() + " SELECT 'legacy','legacy'," + tc.values + ",'{}',0,?,?,?,? FROM (SELECT user_id,id FROM mailboxes LIMIT 1) mb"
				if _, err := a.db.Exec(query, queueTimestamp(now.Add(time.Hour)), old, cutoff.Truncate(time.Second).Format(time.RFC3339), delivered); err != nil {
					t.Fatal(err)
				}
			}
			calls := countDeliverySQL(t, a)
			if _, err := a.cleanupNotificationOutbox(t.Context(), notificationRetentionTargets(a.config().DBDriver, now)[i]); err != nil || calls.Load() != 2 {
				t.Fatalf("cleanup SQL=%d err=%v", calls.Load(), err)
			}
			var ids string
			query := fmt.Sprintf("SELECT group_concat(id,',') FROM (SELECT id FROM %s ORDER BY id)", tc.table)
			want := "boundary-delivered,boundary-exhausted,new-delivered,old-pending"
			if err := a.db.QueryRow(query).Scan(&ids); err != nil || ids != want {
				t.Fatalf("remaining=%q want=%q err=%v", ids, want, err)
			}
		})
	}
}

func TestOutboxCleanupSeeksTerminalRows(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	for _, target := range notificationRetentionTargets(a.config().DBDriver, a.now()) {
		index := target.index
		t.Run(index, func(t *testing.T) {
			rows, err := a.db.Query("EXPLAIN QUERY PLAN "+target.selectSQL(a.config().DBDriver), target.args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var plan strings.Builder
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				fmt.Fprintln(&plan, detail)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(plan.String(), "USING INDEX "+index+" (updated_at<?)") {
				t.Fatalf("cleanup did not seek old terminal rows: %s", plan.String())
			}
			if strings.Contains(plan.String(), "USE TEMP B-TREE") {
				t.Fatalf("cleanup sorted candidates before applying the batch limit: %s", plan.String())
			}
		})
	}
}
