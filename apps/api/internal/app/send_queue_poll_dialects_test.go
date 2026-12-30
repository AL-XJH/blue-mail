package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSendQueuePollDialects(t *testing.T) {
	for _, tc := range []struct{ driver, env string }{
		{databaseDriverSQLite, ""},
		{databaseDriverPostgres, "BLUE_MAIL_TEST_SEND_QUEUE_POSTGRES_DSN"},
		{databaseDriverMySQL, "BLUE_MAIL_TEST_SEND_QUEUE_MYSQL_DSN"},
	} {
		t.Run(tc.driver, func(t *testing.T) {
			ctx := t.Context()
			cfg := Config{DBDriver: tc.driver}
			if tc.env == "" {
				cfg.DBPath = filepath.Join(t.TempDir(), "queue.db")
			} else {
				cfg.DBDSN = os.Getenv(tc.env)
				if cfg.DBDSN == "" {
					t.Skip("isolated test database not configured")
				}
			}
			db, err := openDatabase(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })

			// Use a dedicated empty database. MySQL cannot read the same
			// temporary table in both branches of the UNION.
			if _, err := db.ExecContext(ctx, `CREATE TABLE send_queue (
				id VARCHAR(64) PRIMARY KEY, status VARCHAR(16) NOT NULL,
				next_attempt_at VARCHAR(35) NOT NULL, created_at VARCHAR(35) NOT NULL,
				lease_until VARCHAR(35), delivered_at VARCHAR(35),
				attempt_count INTEGER NOT NULL, max_attempts INTEGER NOT NULL, last_error TEXT
			)`); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := db.Exec("DROP TABLE send_queue"); err != nil {
					t.Error(err)
				}
			})
			a := newTestAppWithConfigValue(cfg)
			a.db = db
			now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
			a.setNow(func() time.Time { return now })

			insert := func(id, status string, due time.Time, lease, delivered any, attempts int, lastError string) {
				t.Helper()
				if _, err := db.ExecContext(ctx, `INSERT INTO send_queue
					(id,status,next_attempt_at,created_at,lease_until,delivered_at,attempt_count,max_attempts,last_error)
					VALUES (?,?,?,?,?,?,?,?,?)`, id, status, queueTimestamp(due), queueTimestamp(now.Add(-time.Hour)),
					lease, delivered, attempts, 5, lastError); err != nil {
					t.Fatal(err)
				}
			}
			future := now.Add(time.Minute)
			early := now.Add(-time.Minute)
			insert("leased", "queued", early, queueTimestamp(future), nil, 0, "")
			insert("future", "failed", future, nil, nil, 1, "")
			insert("delivered", "failed", early, nil, queueTimestamp(early), 1, "")
			insert("exhausted", "failed", early, nil, nil, 5, "")
			insert("unknown", "failed", early, nil, nil, 1, unknownDeliveryReason)

			want := make([]string, 0, 20)
			for i := 0; i < 22; i++ {
				status := "queued"
				if i%2 == 0 {
					status = "failed"
				}
				id := fmt.Sprintf("due-%02d", i)
				insert(id, status, now.Add(time.Duration(i-21)*time.Second), nil, nil, 1, "")
				if i < 20 {
					want = append(want, id)
				}
			}
			got, err := a.dueSendQueueIDs(ctx)
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("due IDs = %v, err = %v, want %v", got, err, want)
			}
		})
	}
}
