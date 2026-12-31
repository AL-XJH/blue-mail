package app

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"
)

// cleanupStaleEvents 只删 sent/canceled/cancelled；failed 行没有界面清除入口，
// payload 里还留着主题/收件人/正文预览，会永久累积。这里锁住：超过 30 天的
// failed 行被清理，近期失败与仍在排期的行不受影响。
func TestCleanupPrunesOldFailedScheduledSends(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	var userID string
	if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	insert := func(id, status string, updated time.Time) {
		t.Helper()
		stamp := updated.Format(time.RFC3339Nano)
		if _, err := a.db.ExecContext(ctx, `INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,NULL,'{}',?,?,?,?)`, id, userID, mailboxID, stamp, status, stamp, stamp); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	insert("sched-failed-old", "failed", now.Add(-31*24*time.Hour))
	insert("sched-failed-recent", "failed", now.Add(-time.Hour))
	insert("sched-pending-old", "pending", now.Add(-31*24*time.Hour))
	insert("sched-canceled-old", "canceled", now.Add(-31*24*time.Hour))

	a.cleanupStaleEvents(ctx)

	rows, err := a.db.QueryContext(ctx, `SELECT id FROM scheduled_sends`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	remaining := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		remaining[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if remaining["sched-failed-old"] {
		t.Fatalf("old failed schedule still present: %v", remaining)
	}
	if remaining["sched-canceled-old"] {
		t.Fatalf("old canceled schedule still present: %v", remaining)
	}
	if !remaining["sched-failed-recent"] {
		t.Fatalf("recent failed schedule was pruned: %v", remaining)
	}
	if !remaining["sched-pending-old"] {
		t.Fatalf("pending schedule must never be pruned: %v", remaining)
	}
}

func TestScheduledSendCleanupExternalDatabases(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			a.log = slog.Default()
			ctx := t.Context()
			now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
			a.setNow(func() time.Time { return now })
			cutoff := now.Add(-30 * 24 * time.Hour)
			old := cutoff.Add(-time.Nanosecond)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := a.db.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			for _, item := range []struct {
				id, mailbox, batch, status string
				draft                      any
				updated                    time.Time
			}{
				{"pending-head", "a", "pending-batch", "canceled", "m", old},
				{"pending-sibling", "a", "pending-batch", "pending", nil, old},
				{"sending-head", "a", "sending-batch", "failed", "m", old},
				{"sending-sibling", "a", "sending-batch", "sending", nil, old},
				{"finished-sibling", "a", "sending-batch", "sent", nil, old},
				{"other-mailbox-head", "a", "cross-mailbox", "cancelled", "m", old},
				{"other-mailbox-sibling", "b", "cross-mailbox", "pending", nil, old},
				{"no-batch", "a", "", "sent", "m", old},
				{"at-cutoff", "a", "", "failed", nil, cutoff},
				{"recent", "a", "", "canceled", nil, cutoff.Add(time.Nanosecond)},
			} {
				exec(`INSERT INTO scheduled_sends
 (id,user_id,mailbox_id,draft_id,batch_id,payload_json,send_at,status,created_at,updated_at)
 VALUES (?,'u',?,?,?,'{}',?,?,?,?)`, item.id, item.mailbox, item.draft, item.batch,
					queueTimestamp(now), item.status, queueTimestamp(old), queueTimestamp(item.updated))
			}
			remaining := func(want ...string) {
				t.Helper()
				rows, err := a.db.QueryContext(ctx, "SELECT id FROM scheduled_sends ORDER BY id")
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var got []string
				for rows.Next() {
					var id string
					if err := rows.Scan(&id); err != nil {
						t.Fatal(err)
					}
					got = append(got, id)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("remaining schedules = %v, want %v", got, want)
				}
			}

			a.cleanupStaleEvents(ctx)
			remaining("at-cutoff", "other-mailbox-sibling", "pending-head", "pending-sibling", "recent", "sending-head", "sending-sibling")
			exec("UPDATE scheduled_sends SET status='sent',updated_at=? WHERE id IN ('pending-sibling','sending-sibling')", queueTimestamp(now))
			a.cleanupStaleEvents(ctx)
			remaining("at-cutoff", "other-mailbox-sibling", "pending-sibling", "recent", "sending-sibling")
		})
	}
}

// 删草稿/邮件会按 draft_id 取消排期（每条删信路径跑两次），没有索引就是全表扫。
func TestScheduledSendDraftIDIndexExists(t *testing.T) {
	a := newTestApp(t)
	var indexes int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_scheduled_sends_draft'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 1 {
		t.Fatalf("idx_scheduled_sends_draft missing (count=%d)", indexes)
	}
}
