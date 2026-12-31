package app

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExternalMessageColumns(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			ctx := t.Context()
			checkMessage := func(app *App, id, reply, parent, refs, body string) {
				t.Helper()
				msg, err := app.queryMailMessage(ctx, true, "WHERE m.id=?", id)
				if err != nil {
					t.Fatal("read message headers:", err)
				}
				if msg.ReplyTo != reply || msg.InReplyTo != parent || msg.References != refs || msg.BodyText != body {
					t.Fatal("incorrect message headers or body")
				}
			}
			insert := func(app *App, mailbox, token string) (string, error) {
				now := time.Now().UTC()
				return app.insertMessage(ctx, storedMessage{
					MailboxID: mailbox, MessageUID: newID("test"), MessageID: "<message@example.test>", ThreadID: "thread",
					ReplyTo: "reply@example.test", InReplyTo: "<parent@example.test>",
					References: "<first@example.test> <parent@example.test>", BodyText: "fixture body",
					ReceivedAt: now, SentAt: now, DraftToken: token,
				}, nil)
			}
			checkInsert := func(app *App, mailbox, token string) string {
				t.Helper()
				id, err := insert(app, mailbox, token)
				if err != nil {
					t.Fatal("insert message:", err)
				}
				checkMessage(app, id, "reply@example.test", "<parent@example.test>", "<first@example.test> <parent@example.test>", "fixture body")
				return id
			}
			// Omit the folder and attachments to exercise the message columns
			// independently of the IMAP UID and attachment dialects. Use a
			// known thread ID to skip the separate thread lookup.
			ordinary := checkInsert(a, "a", "")
			checkInsert(a, "a", "")
			token := strings.Repeat("Token\\é", 450)
			draft := checkInsert(a, "a", token)
			query, args := draftTokenLookup(driver, "a", token)
			var found string
			if err := a.db.QueryRow(query, args...).Scan(&found); err != nil || found != draft {
				t.Fatal("draft lookup did not resolve the existing token", err)
			}
			if _, err := insert(a, "a", token); !isUniqueViolation(err) {
				t.Fatalf("duplicate token in the same mailbox: %v", err)
			}
			checkInsert(a, "b", token)
			checkInsert(a, "a", strings.ToLower(token))
			checkInsert(a, "", token)
			checkInsert(a, "", token)

			restore := func() *App {
				t.Helper()
				path := filepath.Join(t.TempDir(), "messages.jsonl")
				const limit = 1 << 25
				cut, err := prepareNativeDatabaseCut(ctx, *a.config(), path, limit)
				if err != nil {
					t.Fatal("export:", err)
				}
				cut.Close()
				dst := labelTestDatabase(t, driver)
				if _, _, err := restoreNativeDatabaseRows(ctx, *dst.config(), path, limit); err != nil {
					t.Fatal("restore:", err)
				}
				return dst
			}
			for _, query := range []string{
				`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at,content_id) VALUES('att','m','a.png','image/png',1,'a.png','','logo')`,
				`INSERT INTO scheduled_sends(id,user_id,mailbox_id,payload_json,send_at,created_at,updated_at,batch_id) VALUES('sched','u','a','{}','','','','group')`,
				`INSERT INTO send_queue(id,user_id,mailbox_id,source,mail_from,header_from,recipients_json,mime_base64,next_attempt_at,created_at,updated_at,marker_valid_after)
				 VALUES('send','u','a','submission','a@example.test','a@example.test','[]','eA==','','','','2026-01-01T00:00:00.000000001Z')`,
			} {
				if _, err := a.db.Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			checkDraftColumns := func(app *App, content, batch string, revoked, retries int) {
				t.Helper()
				var cid, group string
				var flag, attempts int
				err := app.db.QueryRow(`SELECT content_id,batch_id,batch_revoked,mailbox_retries FROM attachments CROSS JOIN scheduled_sends WHERE attachments.id='att' AND scheduled_sends.id='sched'`).Scan(&cid, &group, &flag, &attempts)
				if err != nil || cid != content || group != batch || flag != revoked || attempts != retries {
					t.Fatalf("draft columns %q/%q/%d/%d: %v", cid, group, flag, attempts, err)
				}
			}
			if _, err := a.db.Exec("UPDATE scheduled_sends SET batch_revoked=1,mailbox_retries=2 WHERE id='sched'"); err != nil {
				t.Fatal(err)
			}
			dst := restore()
			checkQueueMarker := func(app *App, want string) {
				t.Helper()
				var got string
				if err := app.db.QueryRow("SELECT marker_valid_after FROM send_queue WHERE id='send'").Scan(&got); err != nil || got != want {
					t.Fatalf("queue marker cutoff = %q, want %q: %v", got, want, err)
				}
			}
			checkQueueMarker(dst, "2026-01-01T00:00:00.000000001Z")
			checkDraftColumns(dst, "logo", "group", 1, 2)
			checkMessage(dst, ordinary, "reply@example.test", "<parent@example.test>", "<first@example.test> <parent@example.test>", "fixture body")
			var restoredToken string
			if err := dst.db.QueryRow("SELECT draft_token FROM messages WHERE id=?", draft).Scan(&restoredToken); err != nil || restoredToken != token {
				t.Fatal("incorrect restored token", err)
			}

			dropIndex := "DROP INDEX idx_messages_draft_token"
			if driver == databaseDriverMySQL {
				dropIndex += " ON messages"
			}
			exec := func(query string) {
				t.Helper()
				if _, err := a.db.Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			exec(dropIndex)
			if driver == databaseDriverMySQL {
				exec("ALTER TABLE messages DROP COLUMN draft_token_key")
			}
			for _, column := range []string{"reply_to", "in_reply_to", "msg_references", "draft_token"} {
				exec("ALTER TABLE messages DROP COLUMN " + column)
			}
			exec("ALTER TABLE mail_labels DROP COLUMN sort_order")
			exec("ALTER TABLE attachments DROP COLUMN content_id")
			exec("ALTER TABLE scheduled_sends DROP COLUMN batch_id")
			exec("ALTER TABLE scheduled_sends DROP COLUMN batch_revoked")
			exec("ALTER TABLE scheduled_sends DROP COLUMN mailbox_retries")
			exec("ALTER TABLE send_queue DROP COLUMN marker_valid_after")
			exec("INSERT INTO mail_labels(id,mailbox_id,name,created_at,updated_at) VALUES('l','a','Legacy','','')")
			dst = restore()
			checkQueueMarker(dst, "")
			checkDraftColumns(dst, "", "", 0, 0)
			checkMessage(dst, ordinary, "", "", "", "fixture body")
			var order int
			if err := dst.db.QueryRow("SELECT sort_order FROM mail_labels WHERE id='l'").Scan(&order); err != nil || order != 1 {
				t.Fatal("legacy label order was not restored", err)
			}
			for range 2 {
				if err := initializeExternalSchema(ctx, a.db, driver); err != nil {
					t.Fatal("upgrade:", err)
				}
				checkMessage(a, ordinary, "", "", "", "fixture body")
				checkDraftColumns(a, "", "", 0, 0)
				checkQueueMarker(a, "")
				index := "DROP INDEX idx_scheduled_sends_batch"
				if driver == databaseDriverMySQL {
					index += " ON scheduled_sends"
				}
				exec(index)
			}
			checkInsert(a, "a", token)
			if _, err := insert(a, "a", token); !isUniqueViolation(err) {
				t.Fatalf("upgraded database allows duplicate draft tokens: %v", err)
			}
		})
	}
}
