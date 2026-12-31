package app

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSendQueueExternalDatabases(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			a := labelFixture(t, driver)
			cfg := *a.config()
			cfg.DataDir = t.TempDir()
			cfg.SMTPHost = "relay.example.test"
			a.setConfig(cfg)
			a.log = slog.Default()
			now := time.Date(2026, 12, 30, 1, 2, 3, 0, time.UTC)
			a.setNow(func() time.Time { return now })
			if err := a.recoverStaleSendQueueItems(ctx); err != nil {
				t.Error("empty queue recovery:", err)
			}

			in := sendQueueInput{
				UserID: "u", MailboxID: "a", SentMessageID: "m", MessageID: "<queue@example.test>",
				Source: sendSourceSubmission, MailFrom: "a@example.test", HeaderFrom: "a@example.test",
				Recipients: []string{"first@example.test"}, MIMEBytes: []byte("original"),
				expectedRelay: &submissionRelayVersion{},
			}
			id, err := a.enqueueSend(ctx, in)
			if err != nil || id == "" {
				t.Fatal("first enqueue:", err)
			}
			if _, err := a.enqueueSend(ctx, in); !errors.Is(err, errSendQueueInFlight) {
				t.Fatal("duplicate with no prior relay:", err)
			}
			in.expectedRelay = &submissionRelayVersion{id: id, status: sendQueueStatusQueued, updatedAt: queueTimestamp(now)}
			in.Recipients = []string{"second@example.test"}
			in.MIMEBytes = []byte("replacement")
			if got, err := a.enqueueSend(ctx, in); err != nil || got != id {
				t.Fatal("replace existing relay:", got, err)
			}
			in.MIMEBytes = []byte("stale")
			if _, err := a.enqueueSend(ctx, in); !errors.Is(err, errSendQueueInFlight) {
				t.Fatal("stale relay version:", err)
			}
			if ids, err := a.dueSendQueueIDs(ctx); err != nil || !slices.Equal(ids, []string{id}) {
				t.Fatal("due after resubmission:", ids, err)
			}
			// A marker left by the first submission must not complete the new payload after restart.
			if err := a.writeSendQueueDeliveredMarker(id); err != nil {
				t.Fatal(err)
			}
			if err := initializeExternalSchema(ctx, a.db, driver); err != nil {
				t.Fatal(err)
			}
			item, err := a.claimSendQueueItem(ctx, id)
			if err != nil || item.markerValidAfter != queueTimestamp(now.Add(time.Nanosecond)) ||
				string(item.MIMEBytes) != "replacement" || !slices.Equal(item.Recipients, in.Recipients) {
				t.Fatal("claim did not retain the replacement and its marker cutoff:", err)
			}
			in.expectedRelay = nil
			if _, err := a.enqueueSend(ctx, in); !errors.Is(err, errSendQueueInFlight) {
				t.Fatal("replace claimed relay:", err)
			}
			in.MessageID = ""
			first, err := a.enqueueSend(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			if second, err := a.enqueueSend(ctx, in); err != nil || second == first {
				t.Fatal("empty Message-ID must not deduplicate:", err)
			}
			in.MessageID = strings.Repeat("x", 513)
			if _, err := a.enqueueSend(ctx, in); err == nil || errors.Is(err, errSendQueueInFlight) {
				t.Fatal("overlong Message-ID must return a write error:", err)
			}
		})
	}
}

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
