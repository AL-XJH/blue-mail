package app

import (
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestScheduledMailboxLookup(t *testing.T) {
	for _, mode := range []string{"recovery", "exhaustion", "missing"} {
		t.Run(mode, func(t *testing.T) {
			a, client, box := draftConsistencyFixture(t)
			now := a.now().UTC().Add(time.Hour)
			var item ScheduledSend
			req := map[string]any{
				"mailboxId": box.MailboxID, "sendAt": now, "subject": "lookup", "text": "body",
				"to":          []string{"recipient@example.test"},
				"attachments": []AttachmentInput{{Filename: "keep.txt", ContentType: "text/plain", ContentBase64: "YWJj"}},
			}
			if code := client.do("POST", "/api/mail/schedule-send", req, &item); code != http.StatusCreated {
				t.Fatalf("schedule HTTP=%d", code)
			}
			calls := countDeliverySQL(t, a)
			var original string
			if err := a.db.QueryRow("SELECT payload_json FROM scheduled_sends WHERE id=? AND draft_id IS NULL", item.ID).Scan(&original); err != nil {
				t.Fatal(err)
			}
			// Shadow only mailbox reads on the worker's SQLite connection.
			view := "CREATE TEMP VIEW mailboxes AS SELECT * FROM main.unavailable_mailboxes"
			if mode == "missing" {
				view = "CREATE TEMP VIEW mailboxes AS SELECT * FROM main.mailboxes WHERE 0"
			}
			if _, err := a.db.Exec(view); err != nil {
				t.Fatal(err)
			}
			poll := func(at time.Time) {
				t.Helper()
				a.setNow(func() time.Time { return at })
				start := calls.Load()
				if err := a.processDueScheduledSends(t.Context()); err != nil {
					t.Fatal(err)
				}
				t.Logf("poll SQL calls: %d", calls.Load()-start)
			}
			check := func(status, reason string, at time.Time, queued int) string {
				t.Helper()
				var got, message, sendAt, raw string
				var n int
				if err := a.db.QueryRow(`SELECT status,error,send_at,payload_json,(SELECT COUNT(*) FROM send_queue)
 FROM scheduled_sends WHERE id=?`, item.ID).Scan(&got, &message, &sendAt, &raw, &n); err != nil {
					t.Fatal(err)
				}
				if got != status || !strings.Contains(message, reason) || sendAt != queueTimestamp(at) || n != queued || (status == "sent" && message != "") {
					t.Fatalf("status=%s error=%q sendAt=%s intact=%t queued=%d", got, message, sendAt, raw == original, n)
				}
				return raw
			}
			poll(now)
			if mode == "missing" {
				check("failed", "mailbox not found", now, 0)
				return
			}
			for _, delay := range []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute} {
				now = now.Add(delay)
				if check("pending", "邮箱", now, 0) != original {
					t.Fatal("retry changed the scheduled payload")
				}
				poll(now.Add(-time.Second))
				if check("pending", "邮箱", now, 0) != original {
					t.Fatal("early poll changed the scheduled payload")
				}
				if mode == "recovery" {
					if _, err := a.db.Exec("DROP VIEW temp.mailboxes"); err != nil {
						t.Fatal(err)
					}
					break
				}
				poll(now)
			}
			if mode == "exhaustion" {
				poll(now.Add(time.Hour))
				raw := check("failed", "邮箱读取失败", now, 0)
				if !strings.Contains(raw, "lookup") || strings.Contains(raw, "keep.txt") {
					t.Fatal("expected preview without attachments")
				}
				return
			}
			poll(now)
			poll(now)
			check("sent", "", now, 1)
			var encoded string
			if err := a.db.QueryRow("SELECT mime_base64 FROM send_queue").Scan(&encoded); err != nil {
				t.Fatal(err)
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

func TestScheduledMailboxRetryClaim(t *testing.T) {
	for _, driver := range []string{databaseDriverSQLite, databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			var a *App
			userID, mailboxID := "u", "a"
			if driver == databaseDriverSQLite {
				a = newTestApp(t)
				stopTestWorkers(a)
				user, mb := defaultAdminUserAndMailbox(t, a)
				userID, mailboxID = user.ID, mb.ID
			} else {
				a = labelFixture(t, driver)
				a.log = slog.Default()
			}
			ctx := t.Context()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := a.db.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			at := a.now().UTC()
			a.setNow(func() time.Time { return at })
			stamp := queueTimestamp(at)
			exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,payload_json,send_at,created_at,updated_at)
 VALUES('retry',?,?,'{}',?,?,?)`, userID, mailboxID, stamp, stamp, stamp)
			exec("ALTER TABLE mailboxes RENAME COLUMN quota_mb TO unavailable_quota")
			a.processScheduledSendByID(ctx, "retry", stamp)
			exec("ALTER TABLE mailboxes RENAME COLUMN unavailable_quota TO quota_mb")
			next := at.Add(30 * time.Second)
			a.setNow(func() time.Time { return next })
			claim, err := a.claimScheduledSend(ctx, "retry", queueTimestamp(next))
			if err != nil || claim == nil || claim.mailboxRetries != 1 || claim.payloadJSON != "{}" {
				t.Fatalf("expected intact retry on second claim: %v", err)
			}
			// A delayed write from the first claim must not release the second claim.
			if err := a.postponeScheduledSend(ctx, "retry", stamp, time.Minute, "late", 2); err != nil {
				t.Fatal(err)
			}
			// Simulate draft removal during the second lookup.
			exec("UPDATE scheduled_sends SET payload_json='',error='removed' WHERE id='retry' AND status='sending'")
			if err := a.postponeScheduledSend(ctx, "retry", claim.claimedAt, time.Minute, "retry", 2); err != nil {
				t.Fatal(err)
			}
			var count int
			if err := a.db.QueryRow(`SELECT COUNT(*) FROM scheduled_sends WHERE id='retry' AND status='canceled'
 AND error='removed' AND payload_json='' AND send_at=?`, queueTimestamp(next)).Scan(&count); err != nil || count != 1 {
				t.Fatalf("expected cancellation without postponement: count=%d err=%v", count, err)
			}
		})
	}
}

func limitedScheduleFixture(t *testing.T, limits PermissionLimits) (*App, *testClient, *testClient, Mailbox) {
	t.Helper()
	a, admin, _ := draftConsistencyFixture(t)
	updateRegularPermissionGroupWithLimits(t, admin, regularUserDefaultPermissions(), limits)
	mb := createTestMailbox(t, admin, mustDefaultDomainID(t, a), "retry-draft", "Retry", newID("Test9!"), nil)
	cookie, err := a.insertSession(httptest.NewRequest("POST", "/", nil), a.db, mb.UserID)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{t: t, server: admin.server, cookie: cookie}
	return a, admin, client, mb
}

func TestScheduledDailyRecipientLimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
		used  int
	}{
		{"over daily limit", 2, 0},
		{"only remaining allowance exceeded", 3, 1},
		{"exact daily limit", 3, 0},
		{"unlimited", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, admin, client, mb := limitedScheduleFixture(t, PermissionLimits{SMTPDailyLimit: 3})
			at := a.now().UTC().Add(time.Hour)
			req := map[string]any{
				"mailboxId": mb.ID, "sendAt": at, "subject": "daily allowance", "text": "body",
				"to": []string{"one@example.test", "one@example.test"},
				"cc": []string{"two@example.test"}, "bcc": []string{"three@example.test"},
			}
			var item ScheduledSend
			if code := client.do("POST", "/api/mail/schedule-send", req, &item); code != http.StatusCreated {
				t.Fatalf("schedule HTTP=%d", code)
			}
			// The effective limit may change after the schedule was accepted.
			if tc.limit != 3 {
				updateRegularPermissionGroupWithLimits(t, admin, regularUserDefaultPermissions(), PermissionLimits{SMTPDailyLimit: tc.limit})
			}
			if tc.used > 0 {
				if _, err := a.db.Exec(`INSERT INTO smtp_send_events(id,user_id,mailbox_id,created_at,recipients) VALUES('used',?,?,?,?)`,
					mb.UserID, mb.ID, queueTimestamp(at.Add(-24*time.Hour+30*time.Second)), tc.used); err != nil {
					t.Fatal(err)
				}
			}
			check := func(now time.Time, wantStatus string, wantQueued, wantCharged int) {
				t.Helper()
				a.setNow(func() time.Time { return now })
				if err := a.processDueScheduledSends(t.Context()); err != nil {
					t.Fatal(err)
				}
				var status, reason, sendAt string
				var queued, charged int
				if err := a.db.QueryRow(`SELECT status,error,send_at,(SELECT COUNT(*) FROM send_queue),
 (SELECT COALESCE(SUM(recipients),0) FROM smtp_send_events WHERE user_id=?) FROM scheduled_sends WHERE id=?`,
					mb.UserID, item.ID).Scan(&status, &reason, &sendAt, &queued, &charged); err != nil {
					t.Fatal(err)
				}
				if status != wantStatus || queued != wantQueued || charged != wantCharged {
					t.Errorf("status=%s queued=%d charged=%d, want %s/%d/%d", status, queued, charged, wantStatus, wantQueued, wantCharged)
				}
				if wantStatus == "pending" && sendAt != queueTimestamp(now.Add(time.Minute)) {
					t.Errorf("retry time=%s, want one minute later", sendAt)
				}
				if wantStatus == "failed" && (!strings.Contains(reason, "每日") || !strings.Contains(reason, "收件人") || sendAt != queueTimestamp(at)) {
					t.Errorf("missing daily recipient failure or changed original send time: %s", sendAt)
				}
			}
			switch {
			case tc.limit == 2:
				check(at, "failed", 0, 0)
				check(at.Add(time.Minute), "failed", 0, 0)
			case tc.used > 0:
				check(at, "pending", 0, tc.used)
				check(at.Add(time.Minute), "sent", 1, tc.used+3)
			default:
				check(at, "sent", 1, min(3, tc.limit))
			}
		})
	}
}

// Exercise the real worker with a full per-minute allowance. Run change after
// the Sent copy has been published, before recordSMTPRate rejects the attempt.
func runLimitedDraftSend(t *testing.T, sibling bool, change func(*testClient, MailMessage)) (*App, ScheduledSend) {
	t.Helper()
	a, _, client, mb := limitedScheduleFixture(t, PermissionLimits{SMTPMinuteLimit: 1})
	draft := createBatchDraft(t, a, client, mb.ID)
	var item ScheduledSend
	if sibling {
		item = createScheduledBatch(t, a, client, mb.ID, draft.ID, []string{"first@example.test", "second@example.test"}, "retry-batch")[1]
	} else {
		item = createScheduledBatch(t, a, client, mb.ID, draft.ID, []string{"old@example.test"}, "")[0]
	}
	now := a.now()
	if _, err := a.db.Exec("INSERT INTO smtp_send_events(id,user_id,mailbox_id,created_at) VALUES('used',?,?,?)", mb.UserID, mb.ID, queueTimestamp(now)); err != nil {
		t.Fatal(err)
	}
	changed := false
	a.setNow(func() time.Time {
		// The test app has a single connection. Never query it inside a transaction.
		if a.db.Stats().InUse == 0 {
			var published bool
			if err := a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM messages m JOIN folders f ON m.folder_id=f.id WHERE m.mailbox_id=? AND f.name='Sent' AND m.raw_path<>'')", mb.ID).Scan(&published); err != nil {
				t.Fatal(err)
			}
			if published {
				a.setNow(func() time.Time { return now.Add(time.Second) })
				change(client, draft)
				changed = true
			}
		}
		return now
	})
	a.processScheduledSendByID(t.Context(), item.ID, queueTimestamp(item.SendAt))
	if !changed {
		t.Fatal("did not reach SMTP rate check")
	}
	return a, item
}

func TestScheduledRetryCannotReviveRemovedDraft(t *testing.T) {
	for _, action := range []string{"delete", "move-batch"} {
		t.Run(action, func(t *testing.T) {
			a, item := runLimitedDraftSend(t, action == "move-batch", func(client *testClient, draft MailMessage) {
				if action == "delete" {
					if code := client.do("DELETE", "/api/mail/drafts/"+draft.ID, nil, nil); code != http.StatusOK {
						t.Fatal(code)
					}
				} else if code := client.do("POST", "/api/mail/messages/"+draft.ID+"/move", map[string]any{"folder": "Trash"}, nil); code != http.StatusOK {
					t.Fatal(code)
				}
			})
			var status, reason string
			var bytes, queued int
			if err := a.db.QueryRow("SELECT status,error,length(payload_json),(SELECT COUNT(*) FROM send_queue) FROM scheduled_sends WHERE id=?", item.ID).Scan(&status, &reason, &bytes, &queued); err != nil {
				t.Fatal(err)
			}
			if status != "canceled" || reason == "" || bytes != 0 || queued != 0 {
				t.Fatalf("status=%s reason=%q payload bytes=%d queued=%d", status, reason, bytes, queued)
			}
		})
	}
}

func TestScheduledRetryUsesDraftEditedDuringClaim(t *testing.T) {
	for _, mode := range []string{"single", "batch"} {
		t.Run(mode, func(t *testing.T) {
			a, item := runLimitedDraftSend(t, mode == "batch", func(client *testClient, draft MailMessage) {
				save := map[string]any{"mailboxId": draft.MailboxID, "to": []string{"new@example.test"}, "subject": "edited during delivery", "text": "updated text", "attachments": []AttachmentInput{{Filename: "new.txt", ContentType: "text/plain", ContentBase64: "bmV3"}}}
				if code := client.do("POST", "/api/mail/drafts/"+draft.ID, save, nil); code != http.StatusOK {
					t.Fatal(code)
				}
			})
			var status, at string
			if err := a.db.QueryRow("SELECT status,send_at FROM scheduled_sends WHERE id=?", item.ID).Scan(&status, &at); err != nil || status != "pending" || at != queueTimestamp(a.now().Add(time.Minute)) {
				t.Fatalf("schedule=%s retry=%s err=%v", status, at, err)
			}
			// Let the rate window expire and check the actual queued envelope and Sent copy.
			retry := a.now().Add(time.Minute)
			a.setNow(func() time.Time { return retry })
			a.processScheduledSendByID(t.Context(), item.ID, at)
			var recipients, subject, body, file string
			if err := a.db.QueryRow(`SELECT q.recipients_json,m.subject,m.body_text,COALESCE(att.filename,'')
 FROM send_queue q JOIN messages m ON m.id=q.sent_message_id LEFT JOIN attachments att ON att.message_id=m.id`).Scan(&recipients, &subject, &body, &file); err != nil {
				t.Fatal(err)
			}
			want := `["new@example.test"]`
			if mode == "batch" {
				want = `["second@example.test"]`
			}
			if recipients != want || subject != "edited during delivery" || body != "updated text" || file != "new.txt" {
				t.Fatalf("delivered to=%s subject=%q body=%q attachment=%q", recipients, subject, body, file)
			}
		})
	}
}
