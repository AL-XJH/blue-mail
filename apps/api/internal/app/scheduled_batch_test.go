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
}

func TestScheduledSendBatchColumnAddedToLegacyDatabase(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	if _, err := a.db.Exec(`DROP INDEX IF EXISTS idx_scheduled_sends_batch`); err != nil {
		t.Fatalf("drop index: %v", err)
	}
	if _, err := a.db.Exec(`ALTER TABLE scheduled_sends DROP COLUMN batch_id`); err != nil {
		t.Fatalf("drop column: %v", err)
	}
	if err := a.migrate(ctx); err != nil {
		t.Fatalf("migrate legacy database: %v", err)
	}
	var columns, indexes int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('scheduled_sends') WHERE name='batch_id'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_scheduled_sends_batch'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if columns != 1 || indexes != 1 {
		t.Fatalf("batch_id columns=%d index=%d after migrate", columns, indexes)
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
