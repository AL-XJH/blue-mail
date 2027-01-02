package app

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestNotificationRetentionStopsWithoutProgress(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	old := queueTimestamp(a.now().Add(-31 * 24 * time.Hour))
	for i, tc := range outboxRetentionCases {
		insertNotificationRetentionBatch(t, a, tc, notificationRetentionBatchSize, old)
		if _, err := a.db.Exec(fmt.Sprintf("CREATE TRIGGER skip_retention_%d BEFORE DELETE ON %s BEGIN SELECT RAISE(IGNORE); END", i, tc.table)); err != nil {
			t.Fatal(err)
		}
	}
	calls := countDeliverySQL(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := a.cleanupNotificationOutboxes(ctx); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 4 {
		t.Fatalf("SQL=%d, want one unchanged batch per table", got)
	}
	for _, tc := range outboxRetentionCases {
		var remaining int
		if err := a.db.QueryRow("SELECT count(*) FROM " + tc.table).Scan(&remaining); err != nil || remaining != notificationRetentionBatchSize {
			t.Fatalf("%s remaining=%d err=%v", tc.name, remaining, err)
		}
	}
}

func TestNotificationRetentionContinuesAfterPartialProgress(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now()
	a.setNow(func() time.Time { return now })
	old := queueTimestamp(now.Add(-31 * 24 * time.Hour))
	for _, tc := range outboxRetentionCases {
		insertNotificationRetentionBatch(t, a, tc, 450, old)
	}
	original := a.db
	table := outboxRetentionCases[0].table
	hook := &notificationRetentionRecheckConnector{
		deliverySQLCounter: &deliverySQLCounter{driver: original.Driver(), dsn: sqliteDSN(a.config().DBPath)},
		table:              table,
		update:             "UPDATE " + table + " SET attempt_count=0,delivered_at=NULL WHERE id='expired-000'",
	}
	a.db = sql.OpenDB(hook)
	a.db.SetMaxOpenConns(1)
	t.Cleanup(func() { a.db.Close(); a.db = original })
	synctest.Test(t, func(t *testing.T) {
		if err := a.cleanupNotificationOutboxes(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	for i, tc := range outboxRetentionCases {
		var remaining int
		want := 0
		if i == 0 {
			want = 1
		}
		if err := a.db.QueryRow("SELECT count(*) FROM " + tc.table).Scan(&remaining); err != nil || remaining != want {
			t.Fatalf("%s remaining=%d, want %d, err=%v", tc.name, remaining, want, err)
		}
	}
	if !hook.changed {
		t.Fatal("fixture did not change a selected row")
	}
}

func TestNotificationRetentionYieldsAfterBudget(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now()
	old := queueTimestamp(now.Add(-31 * 24 * time.Hour))
	for _, tc := range outboxRetentionCases {
		insertNotificationRetentionBatch(t, a, tc, 450, old)
	}
	synctest.Test(t, func(t *testing.T) {
		connection, err := a.db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer connection.Close()
		started := make(chan struct{})
		signalStarted := sync.OnceFunc(func() { close(started) })
		a.setNow(func() time.Time { signalStarted(); return now })
		done := make(chan error, 1)
		go func() { done <- a.cleanupNotificationOutboxes(context.Background()) }()
		<-started
		synctest.Wait()
		time.Sleep(notificationRetentionTimeout)
		if err := connection.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
	for i, tc := range outboxRetentionCases {
		var remaining int
		want := 450
		if i == 0 {
			want -= notificationRetentionBatchSize
		}
		if err := a.db.QueryRow("SELECT count(*) FROM " + tc.table).Scan(&remaining); err != nil || remaining != want {
			t.Fatalf("%s remaining=%d, want %d after budget, err=%v", tc.name, remaining, want, err)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		if err := a.cleanupNotificationOutboxes(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	for _, tc := range outboxRetentionCases {
		var remaining int
		if err := a.db.QueryRow("SELECT count(*) FROM " + tc.table).Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("%s next pass remaining=%d err=%v", tc.name, remaining, err)
		}
	}
}
