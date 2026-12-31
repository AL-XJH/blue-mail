package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func createScheduledBatch(t *testing.T, a *App, client *testClient, mailboxID, draftID string, recipients []string, batchID string) []ScheduledSend {
	t.Helper()
	sendAt := a.now().Add(2 * time.Hour).UTC().Format(time.RFC3339Nano)
	items := make([]ScheduledSend, 0, len(recipients))
	for index, recipient := range recipients {
		body := map[string]any{
			"mailboxId": mailboxID,
			"to":        []string{recipient},
			"subject":   "batch cancel",
			"text":      "body",
			"sendAt":    sendAt,
			"batchId":   batchID,
		}
		if index == 0 && draftID != "" {
			body["draftId"] = draftID
		}
		var schedule ScheduledSend
		if code := client.do("POST", "/api/mail/schedule-send", body, &schedule); code != http.StatusCreated {
			t.Fatalf("schedule %s code=%d schedule=%+v", recipient, code, schedule)
		}
		items = append(items, schedule)
	}
	return items
}

func createBatchDraft(t *testing.T, a *App, client *testClient, mailboxID string) MailMessage {
	t.Helper()
	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", map[string]any{"mailboxId": mailboxID, "subject": "batch cancel", "text": "body"}, &draft); code != http.StatusCreated {
		t.Fatalf("create draft code=%d", code)
	}
	if draft.ID == "" {
		t.Fatal("draft id is empty")
	}
	return draft
}

// 分别发送 + 定时：只有第一条排期挂 draftId，其余收件人的行靠 batchId 关联。
// 删草稿必须把整批取消；旧代码只取消 draft_id 命中的第一条，其余照常发出。
func TestDeletingDraftCancelsAllSchedulesInBatch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	draft := createBatchDraft(t, a, client, mailboxID)
	schedules := createScheduledBatch(t, a, client, mailboxID, draft.ID, []string{"first@example.test", "second@example.test"}, "batch-cancel-1")
	if len(schedules) != 2 {
		t.Fatalf("schedules=%d", len(schedules))
	}
	for _, schedule := range schedules {
		var batchID, payload string
		if err := a.db.QueryRow(`SELECT batch_id,payload_json FROM scheduled_sends WHERE id=?`, schedule.ID).Scan(&batchID, &payload); err != nil {
			t.Fatal(err)
		}
		if batchID != "batch-cancel-1" {
			t.Fatalf("schedule %s batch_id=%q", schedule.ID, batchID)
		}
		if !strings.Contains(payload, `"batchId":"batch-cancel-1"`) {
			t.Fatalf("schedule %s payload lost batch id: %s", schedule.ID, payload)
		}
	}
	if code := client.do("DELETE", "/api/mail/drafts/"+draft.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete draft code=%d", code)
	}
	for _, schedule := range schedules {
		var status, payload, message string
		if err := a.db.QueryRow(`SELECT status,payload_json,error FROM scheduled_sends WHERE id=?`, schedule.ID).Scan(&status, &payload, &message); err != nil {
			t.Fatal(err)
		}
		if status != "canceled" || payload != "" || !strings.Contains(message, "草稿已删除") {
			t.Fatalf("schedule %s after deleting draft status=%q payload=%d bytes error=%q", schedule.ID, status, len(payload), message)
		}
	}
}

func TestEditedDraftRejectsStaleBatchRecipient(t *testing.T) {
	for _, change := range []string{"body", "attachment", "canceled head"} {
		t.Run(change, func(t *testing.T) {
			a, client, draft := draftConsistencyFixture(t)
			const batch = "edited-draft"
			first := []string{"first@example.test"}
			if change == "canceled head" {
				first = append(first, "second@example.test")
			}
			head := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, first, batch)[0]
			if change == "canceled head" {
				if code := client.do("DELETE", "/api/mail/schedule-send/"+head.ID, nil, nil); code != http.StatusOK {
					t.Fatal(code)
				}
			}
			text := "edited body"
			if change == "attachment" {
				text = "body"
			}
			file := AttachmentInput{Filename: "version.txt", ContentType: "text/plain", ContentBase64: "bmV3"}
			edit := map[string]any{"mailboxId": draft.MailboxID, "subject": head.Subject, "text": text, "attachments": []AttachmentInput{file}}
			if code := client.do("POST", "/api/mail/drafts/"+draft.ID, edit, nil); code != http.StatusOK {
				t.Fatal(code)
			}
			if change != "canceled head" {
				original := map[string]any{"mailboxId": draft.MailboxID, "draftId": draft.ID, "batchId": batch,
					"sendAt": head.SendAt, "to": first, "subject": head.Subject, "text": "body"}
				var replay ScheduledSend
				if code := client.do("POST", "/api/mail/schedule-send", original, &replay); code != http.StatusOK || replay.ID != head.ID || replay.Snippet != text {
					t.Fatalf("replay HTTP=%d id=%q snippet=%q", code, replay.ID, replay.Snippet)
				}
			}
			late := map[string]any{"mailboxId": draft.MailboxID, "batchId": batch, "sendAt": head.SendAt,
				"to": []string{"late@example.test"}, "subject": head.Subject, "text": "body", "attachments": []AttachmentInput{file}}
			if change == "attachment" {
				file.ContentBase64 = "b2xk"
				late["attachments"] = []AttachmentInput{file}
			}
			if code := client.do("POST", "/api/mail/schedule-send", late, nil); code != http.StatusConflict {
				t.Errorf("stale recipient HTTP=%d, want 409", code)
			}
			late["text"], late["attachments"] = text, edit["attachments"]
			var added ScheduledSend
			if code := client.do("POST", "/api/mail/schedule-send", late, &added); code != http.StatusCreated || len(added.To) != 1 || added.To[0] != "late@example.test" {
				t.Fatalf("current recipient HTTP=%d to=%v", code, added.To)
			}
			a.setNow(func() time.Time { return head.SendAt.Add(time.Minute) })
			if err := a.processDueScheduledSends(t.Context()); err != nil {
				t.Fatal(err)
			}
			rows, err := a.db.Query("SELECT mime_base64 FROM send_queue")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			queued := 0
			for rows.Next() {
				queued++
				var encoded string
				if err := rows.Scan(&encoded); err != nil {
					t.Fatal(err)
				}
				wire, err := base64.StdEncoding.DecodeString(encoded)
				if err != nil {
					t.Fatal(err)
				}
				msg, files, err := a.parseMaildirMessage(wire, "")
				if err != nil || msg.BodyText != text || len(files) != 1 {
					t.Errorf("queued body=%q files=%d err=%v", msg.BodyText, len(files), err)
					continue
				}
				if data, err := files[0].contentBytes(); err != nil || string(data) != "new" {
					t.Errorf("queued stale attachment, err=%v", err)
				}
			}
			if err := rows.Err(); err != nil || queued != 2 {
				t.Fatalf("queued=%d want 2, err=%v", queued, err)
			}
		})
	}
}

func TestEditedDraftAcceptsEquivalentBatchContent(t *testing.T) {
	for _, subject := range []string{"", "  spaced subject  "} {
		t.Run(subject, func(t *testing.T) {
			a, client, draft := draftConsistencyFixture(t)
			file := AttachmentInput{Filename: "version.txt", ContentType: "text/plain", ContentBase64: "bmV3"}
			body := map[string]any{"mailboxId": draft.MailboxID, "subject": subject, "attachments": []AttachmentInput{file}}
			first := map[string]any{"mailboxId": draft.MailboxID, "draftId": draft.ID, "batchId": "equivalent-draft",
				"sendAt": a.now().Add(time.Hour).UTC(), "to": []string{"first@example.test"},
				"subject": subject, "attachments": []AttachmentInput{file}}
			if code := client.do("POST", "/api/mail/schedule-send", first, nil); code != http.StatusCreated {
				t.Fatalf("first schedule HTTP=%d", code)
			}
			if code := client.do("POST", "/api/mail/drafts/"+draft.ID, body, nil); code != http.StatusOK {
				t.Fatalf("save HTTP=%d", code)
			}
			delete(first, "draftId")
			first["to"] = []string{"second@example.test"}
			file.ContentBase64 = "bm\r\nV3"
			first["attachments"] = []AttachmentInput{file}
			if code := client.do("POST", "/api/mail/schedule-send", first, nil); code != http.StatusCreated {
				t.Fatalf("equivalent recipient HTTP=%d, want 201", code)
			}
		})
	}
}

func TestDeletedDraftRejectsLateBatchRecipient(t *testing.T) {
	for _, state := range []string{"pending", "canceled"} {
		t.Run(state, func(t *testing.T) {
			a, client, draft := draftConsistencyFixture(t)
			const batch = "deleted-draft"
			head := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"first@example.test"}, batch)[0]
			if state == "canceled" {
				if code := client.do("DELETE", "/api/mail/schedule-send/"+head.ID, nil, nil); code != http.StatusOK {
					t.Fatal(code)
				}
			}
			if code := client.do("DELETE", "/api/mail/drafts/"+draft.ID, nil, nil); code != http.StatusOK {
				t.Fatal(code)
			}
			body := map[string]any{"mailboxId": draft.MailboxID, "batchId": batch, "sendAt": head.SendAt,
				"to": []string{"late@example.test"}, "subject": "batch cancel", "text": "body"}
			code := client.do("POST", "/api/mail/schedule-send", body, nil)
			var pending, queued int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM scheduled_sends WHERE status='pending'").Scan(&pending); err != nil {
				t.Fatal(err)
			}
			a.setNow(func() time.Time { return head.SendAt.Add(time.Minute) })
			if err := a.processDueScheduledSends(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue").Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if code != http.StatusConflict || pending != 0 || queued != 0 {
				t.Fatalf("late recipient HTTP=%d pending=%d queued=%d", code, pending, queued)
			}
		})
	}
}

func TestDeletedDraftStopsLateBatchRowAtDispatch(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	const batch = "revoked-batch"
	items := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"first@example.test", "late@example.test"}, batch)
	var raw string
	if err := a.db.QueryRow("SELECT payload_json FROM scheduled_sends WHERE id=?", items[1].ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if code := client.do("DELETE", "/api/mail/drafts/"+draft.ID, nil, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	// 模拟旧实例在删除事务提交后才写入第二行，发送日期晚于终态记录的清理期限。
	if _, err := a.db.Exec("UPDATE scheduled_sends SET status='pending',payload_json=?,error='',batch_revoked=0 WHERE id=?", raw, items[1].ID); err != nil {
		t.Fatal(err)
	}
	a.setNow(func() time.Time { return items[0].SendAt.Add(31 * 24 * time.Hour) })
	a.cleanupStaleEvents(t.Context())
	if err := a.processDueScheduledSends(t.Context()); err != nil {
		t.Fatal(err)
	}
	var status string
	var queued int
	if err := a.db.QueryRow("SELECT status,(SELECT COUNT(*) FROM send_queue) FROM scheduled_sends WHERE id=?", items[1].ID).Scan(&status, &queued); err != nil || status != "canceled" || queued != 0 {
		t.Fatalf("late row status=%q queued=%d err=%v", status, queued, err)
	}
}

// 列表里删除草稿是移进回收站，草稿行还在、draft_id 还在。到点的兄弟排期
// 没有 draft_id，必须通过 batch_id 看到「草稿已不在草稿箱」并取消，而不是照发。
func TestScheduledSiblingCanceledWhenBatchDraftMovedOutOfDrafts(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	draft := createBatchDraft(t, a, client, mailboxID)
	schedules := createScheduledBatch(t, a, client, mailboxID, draft.ID, []string{"first@example.test", "second@example.test"}, "batch-cancel-2")
	if code := client.do("POST", "/api/mail/messages/"+draft.ID+"/move", map[string]any{"folder": "Trash"}, nil); code != http.StatusOK {
		t.Fatalf("move draft code=%d", code)
	}
	// 第二条没有 draft_id，模拟它到点。
	var payload string
	if err := a.db.QueryRow(`SELECT payload_json FROM scheduled_sends WHERE id=?`, schedules[1].ID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var queuedBefore int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_queue`).Scan(&queuedBefore); err != nil {
		t.Fatal(err)
	}
	a.processScheduledSend(context.Background(), schedules[1].ID, mailboxID, "", payload)
	var status, message string
	if err := a.db.QueryRow(`SELECT status,error FROM scheduled_sends WHERE id=?`, schedules[1].ID).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != "canceled" || !strings.Contains(message, "草稿已删除或移出草稿箱") {
		t.Fatalf("sibling schedule status=%q error=%q", status, message)
	}
	var queuedAfter int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_queue`).Scan(&queuedAfter); err != nil {
		t.Fatal(err)
	}
	if queuedAfter != queuedBefore {
		t.Fatalf("canceled sibling still enqueued mail: %d -> %d", queuedBefore, queuedAfter)
	}
}

// 第一封定时发出后 worker 会删掉草稿；这一步不能回头取消同批次其它收件人的
// 排期，否则「分别定时发送」只有第一个人能收到。
func TestScheduledBatchSurvivesDraftCleanupAfterFirstSend(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	draft := createBatchDraft(t, a, client, mailboxID)
	schedules := createScheduledBatch(t, a, client, mailboxID, draft.ID, []string{"first@example.test", "second@example.test"}, "batch-cancel-3")
	if _, err := a.db.Exec(`UPDATE scheduled_sends SET status='sent' WHERE id=?`, schedules[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := a.deleteMessageAfterScheduledSend(context.Background(), draft.ID); err != nil {
		t.Fatal(err)
	}
	var status, payload string
	if err := a.db.QueryRow(`SELECT status,payload_json FROM scheduled_sends WHERE id=?`, schedules[1].ID).Scan(&status, &payload); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || payload == "" {
		t.Fatalf("sibling schedule after draft cleanup status=%q payload=%d bytes", status, len(payload))
	}
	a.processScheduledSend(t.Context(), schedules[1].ID, "", "", "")
	if err := a.db.QueryRow("SELECT status FROM scheduled_sends WHERE id=?", schedules[1].ID).Scan(&status); err != nil || status != "sent" {
		t.Fatalf("sibling dispatch after draft cleanup status=%q err=%v", status, err)
	}
}

func TestScheduledSendBatchColumnAddedToLegacyDatabase(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()
	if _, err := a.db.Exec(`DROP INDEX IF EXISTS idx_scheduled_sends_batch`); err != nil {
		t.Fatalf("drop index: %v", err)
	}
	if _, err := a.db.Exec(`ALTER TABLE scheduled_sends DROP COLUMN batch_id`); err != nil {
		t.Fatalf("drop column: %v", err)
	}
	if _, err := a.db.Exec("ALTER TABLE scheduled_sends DROP COLUMN batch_revoked"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("ALTER TABLE scheduled_sends DROP COLUMN mailbox_retries"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrate(ctx); err != nil {
			t.Fatalf("migrate legacy database: %v", err)
		}
	}
	var columns, indexes int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('scheduled_sends') WHERE name IN ('batch_id','batch_revoked','mailbox_retries')`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_scheduled_sends_batch'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if columns != 3 || indexes != 1 {
		t.Fatalf("batch columns=%d index=%d after migrate", columns, indexes)
	}
}

// 定时发送失败曾把整份 payload 清空，列表只剩「(no subject)」——用户看不出
// 是哪封失败。失败时保留主题/收件人/摘要，只剥掉附件 base64。
func TestFailedScheduledSendKeepsPreviewWithoutAttachments(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(context.Background(), mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	payload := scheduledSendPayload{
		MailboxID: mailboxID,
		To:        []string{"recipient@example.test"},
		Subject:   "payment reminder",
		Text:      "please pay the invoice",
		Attachments: []AttachmentInput{{
			Filename:      "invoice.pdf",
			ContentType:   "application/pdf",
			ContentBase64: base64.StdEncoding.EncodeToString(make([]byte, 64*1024)),
		}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	id := newID("sched")
	if _, err := a.db.ExecContext(context.Background(), `INSERT INTO scheduled_sends (id,user_id,mailbox_id,draft_id,payload_json,send_at,status,created_at,updated_at) VALUES (?,?,?,NULL,?,?,'pending',?,?)`, id, mb.UserID, mailboxID, string(raw), now, now, now); err != nil {
		t.Fatal(err)
	}
	a.markScheduledSendFailed(context.Background(), id, "550 5.1.1 no such user")
	var stored string
	if err := a.db.QueryRow(`SELECT payload_json FROM scheduled_sends WHERE id=?`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored, "payment reminder") || !strings.Contains(stored, "recipient@example.test") {
		t.Fatalf("failed schedule lost preview fields: %s", stored)
	}
	if strings.Contains(stored, "contentBase64") || len(stored) > 8192 {
		t.Fatalf("failed schedule kept attachment payload: %d bytes", len(stored))
	}
	var listed struct {
		Items []ScheduledSend `json:"items"`
	}
	if code := client.do("GET", "/api/mail/scheduled-sends", nil, &listed); code != http.StatusOK {
		t.Fatalf("list scheduled sends code=%d", code)
	}
	if len(listed.Items) != 1 || listed.Items[0].Subject != "payment reminder" || len(listed.Items[0].To) != 1 {
		t.Fatalf("listed failed schedule=%+v", listed.Items)
	}
	if !strings.Contains(listed.Items[0].Error, "550") {
		t.Fatalf("listed failed schedule error=%q", listed.Items[0].Error)
	}
}
