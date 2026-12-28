package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Exercise the real worker with a full per-minute allowance. Run change after
// the Sent copy has been published, before recordSMTPRate rejects the attempt.
func runLimitedDraftSend(t *testing.T, sibling bool, change func(*testClient, MailMessage)) (*App, ScheduledSend) {
	t.Helper()
	a, admin, _ := draftConsistencyFixture(t)
	updateRegularPermissionGroupWithLimits(t, admin, regularUserDefaultPermissions(), PermissionLimits{SMTPMinuteLimit: 1})
	mb := createTestMailbox(t, admin, mustDefaultDomainID(t, a), "retry-draft", "Retry", newID("Test9!"), nil)
	cookie, err := a.insertSession(httptest.NewRequest("POST", "/", nil), a.db, mb.UserID)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{t: t, server: admin.server, cookie: cookie}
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
