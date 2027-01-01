package app

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestScheduledDomainLookup(t *testing.T) {
	for _, mode := range []string{"recovery", "exhaustion", "interrupted", "inactive"} {
		t.Run(mode, func(t *testing.T) {
			a, client, box := draftConsistencyFixture(t)
			now := a.now().UTC().Add(time.Hour)
			var item ScheduledSend
			if code := client.do("POST", "/api/mail/schedule-send", map[string]any{
				"mailboxId": box.MailboxID, "sendAt": now, "subject": "domain lookup", "text": "body",
				"to":          []string{"recipient@example.test"},
				"attachments": []AttachmentInput{{Filename: "keep.txt", ContentType: "text/plain", ContentBase64: "YWJj"}},
			}, &item); code != http.StatusCreated {
				t.Fatalf("schedule HTTP=%d", code)
			}
			var original string
			if err := a.db.QueryRow("SELECT payload_json FROM scheduled_sends WHERE id=? AND draft_id IS NULL", item.ID).Scan(&original); err != nil {
				t.Fatal(err)
			}
			if mode == "inactive" {
				if _, err := a.db.Exec("UPDATE domains SET status='inactive' WHERE id=(SELECT domain_id FROM mailboxes WHERE id=?)", box.MailboxID); err != nil {
					t.Fatal(err)
				}
			}
			failing := mode != "inactive"
			attempts := 0
			var cancelAttempt context.CancelFunc
			worker := scheduledPreSendWorker(t, a, func(query string) error {
				if !failing || !strings.HasPrefix(query, "SELECT COUNT(1) FROM domains") {
					return nil
				}
				attempts++
				if mode == "interrupted" {
					cancelAttempt()
					return context.Canceled
				}
				return errors.New("temporary domain lookup failure")
			})
			poll := func(at time.Time) {
				t.Helper()
				a.setNow(func() time.Time { return at })
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				cancelAttempt = cancel
				if err := worker.processDueScheduledSends(ctx); err != nil {
					t.Fatal(err)
				}
			}
			check := func(wantStatus, wantReason string, retries, queued int) string {
				t.Helper()
				var status, reason, sendAt, raw string
				var gotRetries, gotQueued, copies int
				if err := a.db.QueryRow(`SELECT status,error,send_at,payload_json,mailbox_retries,
 (SELECT COUNT(*) FROM send_queue),
 (SELECT COUNT(*) FROM messages m JOIN folders f ON f.id=m.folder_id WHERE f.name='Sent')
 FROM scheduled_sends WHERE id=?`, item.ID).Scan(&status, &reason, &sendAt, &raw, &gotRetries, &gotQueued, &copies); err != nil {
					t.Fatal(err)
				}
				if status != wantStatus || !strings.Contains(reason, wantReason) || sendAt != queueTimestamp(now) || gotRetries != retries || gotQueued != queued || copies != queued {
					t.Fatalf("status=%s reason=%q sendAt=%s retries=%d queued=%d copies=%d", status, reason, sendAt, gotRetries, gotQueued, copies)
				}
				if status == "sent" && (reason != "" || raw != "") {
					t.Fatal("sent task retained its error or snapshot")
				}
				return raw
			}
			poll(now)
			if mode == "inactive" {
				check("failed", "domain", 0, 0)
				return
			}
			for i, delay := range []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute} {
				now = now.Add(delay)
				if check("pending", "发件域读取失败", i+1, 0) != original {
					t.Fatal("domain retry changed the scheduled snapshot")
				}
				poll(now.Add(-time.Second))
				if check("pending", "发件域读取失败", i+1, 0) != original || attempts != i+1 {
					t.Fatal("early poll attempted delivery or changed the snapshot")
				}
				if mode != "exhaustion" {
					failing = false
					break
				}
				poll(now)
			}
			if mode == "exhaustion" {
				poll(now.Add(time.Hour))
				raw := check("failed", "发件域读取失败，已达到重试上限", 3, 0)
				if attempts != 4 || !strings.Contains(raw, "domain lookup") || strings.Contains(raw, "keep.txt") {
					t.Fatal("exhausted lookup did not retain the failure preview or stop retrying")
				}
				return
			}
			poll(now)
			poll(now)
			check("sent", "", 1, 1)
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
				t.Fatalf("queued attachments=%d err=%v", len(files), err)
			}
			if data, err := files[0].contentBytes(); err != nil || string(data) != "abc" {
				t.Fatalf("queued attachment content mismatch: %v", err)
			}
		})
	}
}

func TestScheduledDomainLookupKeepsConcurrentState(t *testing.T) {
	for _, tc := range []struct {
		name, update, status, reason string
		keepPayload                  bool
		retries                      int
	}{
		{"removed snapshot", "payload_json='',error='draft removed'", "canceled", "draft removed", false, 3},
		{"canceled task", "status='canceled',payload_json='',error='canceled elsewhere'", "canceled", "canceled elsewhere", false, 2},
		{"new claim", "updated_at=?,error='new claim'", "sending", "new claim", true, 2},
		{"postponed task", "status='pending',updated_at=?,error='postponed',send_at=?", "pending", "postponed", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, item, original := scheduledPreSendFixture(t, false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			nextAt := queueTimestamp(item.SendAt.Add(time.Hour))
			reached := false
			worker := scheduledPreSendWorker(t, a, func(query string) error {
				if !strings.HasPrefix(query, "SELECT COUNT(1) FROM domains") {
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
			if !reached || status != tc.status || reason != tc.reason || raw != wantPayload || updatedAt != wantUpdated || sendAt != wantSendAt || retries != tc.retries || queued != 0 {
				t.Fatalf("reached=%t status=%s reason=%q payloadIntact=%t updatedIntact=%t sendAtIntact=%t retries=%d queued=%d", reached, status, reason, raw == wantPayload, updatedAt == wantUpdated, sendAt == wantSendAt, retries, queued)
			}
		})
	}
}

func TestScheduledSenderLookupsShareRetryLimit(t *testing.T) {
	a, item, original := scheduledPreSendFixture(t, false)
	mailboxFailure := false
	worker := scheduledPreSendWorker(t, a, func(query string) error {
		if mailboxFailure && strings.HasPrefix(query, openAPIMailboxesSelect) {
			return errors.New("temporary mailbox lookup failure")
		}
		if !mailboxFailure && strings.HasPrefix(query, "SELECT COUNT(1) FROM domains") {
			return errors.New("temporary domain lookup failure")
		}
		return nil
	})
	worker.processScheduledSendByID(t.Context(), item.ID, queueTimestamp(item.SendAt))
	var status, reason, raw, sendAt string
	var retries, queued int
	read := func() {
		t.Helper()
		if err := a.db.QueryRow(`SELECT status,error,payload_json,send_at,mailbox_retries,
 (SELECT COUNT(*) FROM send_queue) FROM scheduled_sends WHERE id=?`, item.ID).Scan(&status, &reason, &raw, &sendAt, &retries, &queued); err != nil {
			t.Fatal(err)
		}
	}
	read()
	next := item.SendAt.Add(10 * time.Minute)
	if status != "pending" || raw != original || retries != 3 || sendAt != queueTimestamp(next) || queued != 0 {
		t.Fatalf("domain retry status=%s intact=%t retries=%d sendAt=%s queued=%d", status, raw == original, retries, sendAt, queued)
	}
	mailboxFailure = true
	a.setNow(func() time.Time { return next })
	worker.processScheduledSendByID(t.Context(), item.ID, queueTimestamp(next))
	read()
	if status != "failed" || !strings.Contains(reason, "发件邮箱读取失败，已达到重试上限") || retries != 3 || raw == "" || strings.Contains(raw, "keep.txt") || queued != 0 {
		t.Fatalf("mixed lookup failure status=%s reason=%q retries=%d hasAttachment=%t queued=%d", status, reason, retries, strings.Contains(raw, "keep.txt"), queued)
	}
}
