package app

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func insertNotificationRetentionRow(t *testing.T, a *App, tc outboxRetentionCase, id, updated string, attempts int, delivered any) {
	t.Helper()
	query := tc.insertSQL() + " SELECT ?,?," + tc.values + ",'{}',?,?,?,?,? FROM (SELECT user_id,id FROM mailboxes LIMIT 1) mb"
	if _, err := a.db.Exec(query, id, id, attempts, queueTimestamp(a.now().Add(time.Hour)), updated, updated, delivered); err != nil {
		t.Fatal(err)
	}
}

func insertNotificationRetentionBatch(t *testing.T, a *App, tc outboxRetentionCase, count int, old string) {
	t.Helper()
	oldTime, err := time.Parse(time.RFC3339Nano, old)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := a.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	query := tc.insertSQL() + " SELECT ?,?," + tc.values + ",'{}',1,?,?,?,? FROM (SELECT user_id,id FROM mailboxes LIMIT 1) mb"
	for i := range count {
		id := fmt.Sprintf("expired-%03d", i)
		stamp := queueTimestamp(oldTime.Add(time.Duration(i) * time.Second))
		if _, err := tx.Exec(query, id, id, queueTimestamp(a.now().Add(time.Hour)), stamp, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationRetentionAfterDisabledRestart(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	old := queueTimestamp(a.now().Add(-31 * 24 * time.Hour))
	for _, tc := range outboxRetentionCases {
		insertNotificationRetentionRow(t, a, tc, "expired-delivered", old, 1, old)
		insertNotificationRetentionRow(t, a, tc, "expired-exhausted", old, tc.maxAttempts, nil)
		insertNotificationRetentionRow(t, a, tc, "old-pending", old, tc.maxAttempts-1, nil)
	}
	cfg := *a.config()
	cfg.StatusWebhookURL = ""
	cfg.NotificationSecretKey = ""
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(cfg, a.log)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var remaining int
		for _, tc := range outboxRetentionCases {
			var count int
			if err := restarted.db.QueryRow("SELECT COUNT(*) FROM " + tc.table + " WHERE id LIKE 'expired-%'").Scan(&count); err != nil {
				t.Fatal(err)
			}
			remaining += count
		}
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("restart with both channels off retained %d expired terminal notifications, want 0", remaining)
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, tc := range outboxRetentionCases {
		var count int
		if err := restarted.db.QueryRow("SELECT COUNT(*) FROM " + tc.table + " WHERE id='old-pending'").Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s pending rows=%d, want 1, err=%v", tc.name, count, err)
		}
	}
}

func TestOutboxPollingDoesNotRunRetention(t *testing.T) {
	for _, tc := range outboxRetentionCases {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			now := setupOutboxRetentionPoll(a)
			old := queueTimestamp(now.Add(-31 * 24 * time.Hour))
			insertNotificationRetentionBatch(t, a, tc, 450, old)
			calls := countDeliverySQL(t, a)
			if err := tc.poll(a, context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := calls.Load(); got != 1 {
				t.Errorf("delivery poll SQL=%d, want only one due query", got)
			}
			var count int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM " + tc.table).Scan(&count); err != nil || count != 450 {
				t.Fatalf("delivery poll left %d terminal notifications, want 450, err=%v", count, err)
			}
		})
	}
}

func TestNotificationRetentionWorkerBatches(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now()
	a.setNow(func() time.Time { return now })
	a.updateConfig(func(cfg *Config) {
		cfg.StatusWebhookURL = ""
		cfg.NotificationSecretKey = ""
	})
	old := queueTimestamp(a.now().Add(-31 * 24 * time.Hour))
	for _, tc := range outboxRetentionCases {
		insertNotificationRetentionBatch(t, a, tc, 450, old)
		insertNotificationRetentionRow(t, a, tc, "old-pending", old, tc.maxAttempts-1, nil)
	}
	calls := countDeliverySQL(t, a)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.notificationRetentionWorker(ctx)
		}()
		defer func() { cancel(); <-done }()
		for pass, want := range []int{250, 50, 0, 0} {
			if pass > 0 {
				calls.Store(0)
				time.Sleep(notificationRetentionInterval)
			}
			synctest.Wait()
			wantSQL := int64(4)
			if pass == 3 {
				wantSQL = 2
			}
			if got := calls.Load(); got != wantSQL {
				t.Fatalf("pass %d SQL=%d, want %d", pass, got, wantSQL)
			}
			for _, tc := range outboxRetentionCases {
				var expired, pending int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM " + tc.table + " WHERE id LIKE 'expired-%'").Scan(&expired); err != nil {
					t.Fatal(err)
				}
				if err := a.db.QueryRow("SELECT COUNT(*) FROM "+tc.table+" WHERE id='old-pending' AND attempt_count=? AND delivered_at IS NULL", tc.maxAttempts-1).Scan(&pending); err != nil {
					t.Fatal(err)
				}
				if expired != want || pending != 1 {
					t.Fatalf("%s pass %d expired/pending=%d/%d, want %d/1", tc.name, pass, expired, pending, want)
				}
				var earlier int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM "+tc.table+" WHERE id LIKE 'expired-%' AND id<?", fmt.Sprintf("expired-%03d", 450-want)).Scan(&earlier); err != nil || earlier != 0 {
					t.Fatalf("%s pass %d retained %d earlier candidates, err=%v", tc.name, pass, earlier, err)
				}
			}
		}
	})
	// A canceled worker must exit before issuing another cleanup query.
	calls.Store(0)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a.notificationRetentionWorker(ctx)
	if calls.Load() != 0 {
		t.Fatalf("canceled worker executed %d SQL calls", calls.Load())
	}
}

func TestNotificationRetentionRetriesFailedTable(t *testing.T) {
	for _, blocked := range outboxRetentionCases {
		t.Run(blocked.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			old := queueTimestamp(a.now().Add(-31 * 24 * time.Hour))
			for _, tc := range outboxRetentionCases {
				insertNotificationRetentionRow(t, a, tc, "expired", old, 1, old)
			}
			if _, err := a.db.Exec("CREATE TRIGGER block_retention BEFORE DELETE ON " + blocked.table + " BEGIN SELECT RAISE(ABORT,'retention unavailable'); END"); err != nil {
				t.Fatal(err)
			}
			if err := a.cleanupNotificationOutboxes(t.Context()); err == nil || !strings.Contains(err.Error(), blocked.table) || !strings.Contains(err.Error(), "retention unavailable") {
				t.Fatalf("cleanup error=%v, want table and delete failure", err)
			}
			for _, tc := range outboxRetentionCases {
				var count int
				want := 0
				if tc.table == blocked.table {
					want = 1
				}
				if err := a.db.QueryRow("SELECT COUNT(*) FROM " + tc.table + " WHERE id='expired'").Scan(&count); err != nil || count != want {
					t.Fatalf("%s expired rows=%d, want %d, err=%v", tc.name, count, want, err)
				}
			}
			if _, err := a.db.Exec("DROP TRIGGER block_retention"); err != nil {
				t.Fatal(err)
			}
			if err := a.cleanupNotificationOutboxes(t.Context()); err != nil {
				t.Fatal(err)
			}
			var remaining int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM " + blocked.table + " WHERE id='expired'").Scan(&remaining); err != nil || remaining != 0 {
				t.Fatalf("retry retained %d expired rows, err=%v", remaining, err)
			}
		})
	}
}
