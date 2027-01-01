package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type scheduledPreSendConnector struct {
	base        driver.Driver
	dsn         string
	beforeQuery func(string) error
}

func (c *scheduledPreSendConnector) Driver() driver.Driver { return c.base }

func (c *scheduledPreSendConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.base.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &scheduledPreSendConn{Conn: conn, beforeQuery: c.beforeQuery}, nil
}

type scheduledPreSendConn struct {
	driver.Conn
	beforeQuery func(string) error
}

func (c *scheduledPreSendConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.beforeQuery(query); err != nil {
		return nil, err
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func scheduledPreSendWorker(t *testing.T, a *App, beforeQuery func(string) error) *App {
	t.Helper()
	worker := cloneTestApp(a)
	worker.db = sql.OpenDB(&scheduledPreSendConnector{
		base: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: beforeQuery,
	})
	worker.db.SetMaxOpenConns(1)
	t.Cleanup(func() { worker.db.Close() })
	return worker
}

func scheduledPreSendFixture(t *testing.T, batch bool) (*App, ScheduledSend, string) {
	t.Helper()
	a, client, draft := draftConsistencyFixture(t)
	recipients, batchID := []string{"recipient@example.test"}, ""
	if batch {
		recipients, batchID = []string{"head@example.test", "recipient@example.test"}, "interrupted-batch"
	}
	items := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, recipients, batchID)
	item := items[len(items)-1]
	var raw string
	if err := a.db.QueryRow("SELECT payload_json FROM scheduled_sends WHERE id=?", item.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var payload scheduledSendPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	payload.Attachments = []AttachmentInput{{Filename: "keep.txt", ContentType: "text/plain", ContentBase64: "YWJj"}}
	raw = jsonEncode(payload)
	if _, err := a.db.Exec("UPDATE scheduled_sends SET payload_json=?,mailbox_retries=2 WHERE id=?", raw, item.ID); err != nil {
		t.Fatal(err)
	}
	a.setNow(func() time.Time { return item.SendAt })
	return a, item, raw
}

func TestScheduledPreSendCancellationRetriesIntactSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		batch       bool
	}{
		{"single draft lookup", "SELECT COALESCE(f.role,'')", false},
		{"batch association lookup", "SELECT COALESCE(MIN(draft_id),'')", true},
		{"batch draft lookup", "SELECT COALESCE(f.role,'')", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, item, original := scheduledPreSendFixture(t, tc.batch)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reached := false
			worker := scheduledPreSendWorker(t, a, func(query string) error {
				if !strings.HasPrefix(query, tc.query) {
					return nil
				}
				reached = true
				cancel()
				return ctx.Err()
			})
			worker.processScheduledSendByID(ctx, item.ID, queueTimestamp(item.SendAt))
			if !reached {
				t.Fatal("worker did not reach the draft lookup after claiming")
			}
			var status, raw, sendAt string
			var retries, queued, sentCopies int
			if err := a.db.QueryRow(`SELECT status,payload_json,send_at,mailbox_retries,
 (SELECT COUNT(*) FROM send_queue),
 (SELECT COUNT(*) FROM messages m JOIN folders f ON f.id=m.folder_id WHERE f.name='Sent')
 FROM scheduled_sends WHERE id=?`, item.ID).Scan(&status, &raw, &sendAt, &retries, &queued, &sentCopies); err != nil {
				t.Fatal(err)
			}
			if status != "pending" || raw != original || sendAt != queueTimestamp(item.SendAt) || retries != 2 || queued != 0 || sentCopies != 0 {
				t.Fatalf("interrupted status=%s intact=%t originalTime=%t retries=%d queued=%d sentCopies=%d", status, raw == original, sendAt == queueTimestamp(item.SendAt), retries, queued, sentCopies)
			}

			// A fresh worker can still send the full snapshot after the stale-claim window.
			retryAt := item.SendAt.Add(staleScheduledSendGrace + time.Minute)
			a.setNow(func() time.Time { return retryAt })
			a.recoverStaleScheduledSends(t.Context())
			a.processScheduledSendByID(t.Context(), item.ID, queueTimestamp(retryAt))
			a.processScheduledSendByID(t.Context(), item.ID, queueTimestamp(retryAt))
			if err := a.db.QueryRow("SELECT status,payload_json,(SELECT COUNT(*) FROM send_queue) FROM scheduled_sends WHERE id=?", item.ID).Scan(&status, &raw, &queued); err != nil {
				t.Fatal(err)
			}
			if status != "sent" || raw != "" || queued != 1 {
				t.Fatalf("retry status=%s payloadBytes=%d queued=%d", status, len(raw), queued)
			}
			var encoded, recipients string
			if err := a.db.QueryRow("SELECT mime_base64,recipients_json FROM send_queue").Scan(&encoded, &recipients); err != nil {
				t.Fatal(err)
			}
			if recipients != `["recipient@example.test"]` {
				t.Fatalf("unexpected queued recipients: %s", recipients)
			}
			mime, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				t.Fatal(err)
			}
			_, files, err := a.parseMaildirMessage(mime, "recipient@example.test")
			if err != nil || len(files) != 1 || files[0].Filename != "keep.txt" {
				t.Fatalf("retry attachments=%d err=%v", len(files), err)
			}
			if data, err := files[0].contentBytes(); err != nil || string(data) != "abc" {
				t.Fatalf("retry attachment content mismatch: %v", err)
			}
		})
	}
}

func TestScheduledPreSendCancellationKeepsConcurrentState(t *testing.T) {
	for _, tc := range []struct {
		name, update, status, reason string
		keepPayload                  bool
	}{
		{"removed snapshot", "payload_json='',error='draft removed'", "canceled", "draft removed", false},
		{"canceled task", "status='canceled',payload_json='',error='canceled elsewhere'", "canceled", "canceled elsewhere", false},
		{"new claim", "updated_at=?,error='new claim'", "sending", "new claim", true},
		{"postponed task", "status='pending',updated_at=?,error='postponed',send_at=?", "pending", "postponed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, item, original := scheduledPreSendFixture(t, false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			nextAt := queueTimestamp(item.SendAt.Add(time.Hour))
			reached := false
			worker := scheduledPreSendWorker(t, a, func(query string) error {
				if !strings.HasPrefix(query, "SELECT COALESCE(f.role,'')") {
					return nil
				}
				args := make([]any, strings.Count(tc.update, "?"))
				for i := range args {
					args[i] = nextAt
				}
				args = append(args, item.ID)
				if _, err := a.db.Exec("UPDATE scheduled_sends SET "+tc.update+" WHERE id=?", args...); err != nil {
					t.Fatal(err)
				}
				reached = true
				cancel()
				return ctx.Err()
			})
			worker.processScheduledSendByID(ctx, item.ID, queueTimestamp(item.SendAt))
			var status, reason, raw, updatedAt, sendAt string
			var retries, queued int
			if err := a.db.QueryRow(`SELECT status,error,payload_json,updated_at,send_at,mailbox_retries,
 (SELECT COUNT(*) FROM send_queue) FROM scheduled_sends WHERE id=?`, item.ID).Scan(&status, &reason, &raw, &updatedAt, &sendAt, &retries, &queued); err != nil {
				t.Fatal(err)
			}
			wantPayload := ""
			if tc.keepPayload {
				wantPayload = original
			}
			wantUpdated, wantSendAt := queueTimestamp(item.SendAt), queueTimestamp(item.SendAt)
			if strings.Contains(tc.update, "updated_at=?") {
				wantUpdated = nextAt
			}
			if strings.Contains(tc.update, "send_at=?") {
				wantSendAt = nextAt
			}
			if !reached || status != tc.status || reason != tc.reason || raw != wantPayload || updatedAt != wantUpdated || sendAt != wantSendAt || retries != 2 || queued != 0 {
				t.Fatalf("reached=%t status=%s reason=%q payloadIntact=%t updatedIntact=%t sendAtIntact=%t retries=%d queued=%d", reached, status, reason, raw == wantPayload, updatedAt == wantUpdated, sendAt == wantSendAt, retries, queued)
			}
		})
	}
}

func TestScheduledPreSendQueryFailureStillFails(t *testing.T) {
	a, item, _ := scheduledPreSendFixture(t, false)
	reached := false
	worker := scheduledPreSendWorker(t, a, func(query string) error {
		if strings.HasPrefix(query, "SELECT COALESCE(f.role,'')") {
			reached = true
			return errors.New("simulated draft query failure")
		}
		return nil
	})
	worker.processScheduledSendByID(t.Context(), item.ID, queueTimestamp(item.SendAt))
	var status, reason, raw string
	if err := a.db.QueryRow("SELECT status,error,payload_json FROM scheduled_sends WHERE id=?", item.ID).Scan(&status, &reason, &raw); err != nil {
		t.Fatal(err)
	}
	if !reached || status != "failed" || reason != "draft state unavailable" || strings.Contains(raw, "contentBase64") || !strings.Contains(raw, "batch cancel") {
		t.Fatalf("reached=%t status=%s reason=%q payloadBytes=%d", reached, status, reason, len(raw))
	}
}

func TestScheduledCancellationAfterSendStartsKeepsClaim(t *testing.T) {
	a, item, original := scheduledPreSendFixture(t, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	draftChecked, reached := false, false
	worker := scheduledPreSendWorker(t, a, func(query string) error {
		if draftChecked {
			reached = true
			cancel()
			return ctx.Err()
		}
		if strings.HasPrefix(query, "SELECT COALESCE(f.role,'')") {
			draftChecked = true
		}
		return nil
	})
	worker.processScheduledSendByID(ctx, item.ID, queueTimestamp(item.SendAt))
	var status, raw string
	var queued int
	if err := a.db.QueryRow("SELECT status,payload_json,(SELECT COUNT(*) FROM send_queue) FROM scheduled_sends WHERE id=?", item.ID).Scan(&status, &raw, &queued); err != nil {
		t.Fatal(err)
	}
	if !reached || status != "sending" || raw != original || queued != 0 {
		t.Fatalf("reached=%t status=%s intact=%t queued=%d", reached, status, raw == original, queued)
	}
	recoveryAt := item.SendAt.Add(staleScheduledSendGrace + time.Minute)
	a.setNow(func() time.Time { return recoveryAt })
	a.recoverStaleScheduledSends(t.Context())
	if err := a.db.QueryRow("SELECT status,payload_json FROM scheduled_sends WHERE id=?", item.ID).Scan(&status, &raw); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || strings.Contains(raw, "contentBase64") {
		t.Fatalf("recovered dispatch status=%s payloadBytes=%d", status, len(raw))
	}
}
