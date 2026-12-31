package app

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"
)

func TestScheduleRetryAfterSingleDraftEdit(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	to := []string{"one@example.test"}
	first := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, to, "")[0]
	edit := map[string]any{"mailboxId": draft.MailboxID, "to": to, "subject": first.Subject, "text": "edited body"}
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, edit, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	// 重提当前内容和重放原始请求都应指向同一条排期，且读取最新预览。
	edit["draftId"], edit["sendAt"] = draft.ID, first.SendAt
	for _, text := range []string{"edited body", "body"} {
		edit["text"] = text
		var replay ScheduledSend
		if code := client.do("POST", "/api/mail/schedule-send", edit, &replay); code != http.StatusOK || replay.ID != first.ID ||
			replay.Snippet != "edited body" || !replay.CreatedAt.Equal(first.CreatedAt) {
			t.Errorf("retry %q HTTP=%d same ID=%t snippet=%q", text, code, replay.ID == first.ID, replay.Snippet)
		}
	}
	a.setNow(func() time.Time { return first.SendAt.Add(time.Minute) })
	if err := a.processDueScheduledSends(t.Context()); err != nil {
		t.Fatal(err)
	}
	var sent, queued int
	if err := a.db.QueryRow(`SELECT COUNT(*),(SELECT COUNT(*) FROM send_queue) FROM scheduled_sends WHERE status='sent'`).Scan(&sent, &queued); err != nil || sent != 1 || queued != 1 {
		t.Fatalf("sent=%d queued=%d want 1 each, err=%v", sent, queued, err)
	}
}

func TestSingleDraftScheduleMatchScope(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	to := []string{"one@example.test"}
	first := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, to, "")[0]
	file := AttachmentInput{Filename: "note.txt", ContentType: "text/plain", ContentBase64: "bmV3"}
	req := map[string]any{"mailboxId": draft.MailboxID, "to": to, "attachments": []AttachmentInput{file}}
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, req, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	req["draftId"], req["sendAt"] = draft.ID, first.SendAt
	other := file
	other.ContentBase64 = "b2xk"
	for field, value := range map[string]any{
		"sendAt":      first.SendAt.Add(time.Minute),
		"batchId":     "separate",
		"text":        "different",
		"fromName":    "Another sender",
		"to":          []string{"other@example.test"},
		"cc":          []string{"cc@example.test"},
		"bcc":         []string{"bcc@example.test"},
		"attachments": []AttachmentInput{other},
		"references":  "<thread@example.test>",
	} {
		changed := maps.Clone(req)
		changed[field] = value
		if code := client.do("POST", "/api/mail/schedule-send", changed, nil); code != http.StatusCreated {
			t.Errorf("changed %s HTTP=%d, want 201", field, code)
		}
	}
	// 空主题和附件编码在保存时可能与排期请求不同。取消后不能再复用旧行。
	file.ContentBase64 = "bm\r\nV3"
	req["attachments"] = []AttachmentInput{file}
	var retry ScheduledSend
	if code := client.do("POST", "/api/mail/schedule-send", req, &retry); code != http.StatusOK || retry.ID != first.ID {
		t.Fatalf("retry HTTP=%d same ID=%t", code, retry.ID == first.ID)
	}
	if code := client.do("DELETE", "/api/mail/schedule-send/"+first.ID, nil, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	if code := client.do("POST", "/api/mail/schedule-send", req, nil); code != http.StatusCreated {
		t.Fatalf("after cancellation HTTP=%d, want 201", code)
	}
}

// 「发最新草稿」：保存草稿时刷新 pending 排期的正文/主题/附件；分别发送
// 的批次保留每条自己的收件人，不能把当前草稿的全部 To 写进每一条。
func TestSaveDraftRefreshesPendingScheduledContent(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	draftsID, err := a.ensureFolder(ctx, mailboxID, "Drafts")
	if err != nil {
		t.Fatal(err)
	}
	draftID, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mailboxID, FolderID: draftsID, MessageUID: newID("uid"),
		MessageID: "<refresh-draft@example.test>", Subject: "old",
		From: mb.Address, To: []string{"old@example.test"},
		SentAt: a.now(), ReceivedAt: a.now(), Snippet: "old", BodyText: "old",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	insertSchedule := func(id, draft, batch, subject string, to []string) {
		payload := scheduledSendPayload{
			MailboxID: mailboxID, From: mb.Address, FromName: mb.DisplayName,
			To: to, Subject: subject, Text: "old", HTML: "<p>old</p>",
			Attachments: []AttachmentInput{{Filename: "old.txt", ContentBase64: "b2xk"}},
			DraftID:     draft, BatchID: batch,
		}
		if _, err := a.db.ExecContext(ctx, `INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,batch_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,'pending',?,?)`,
			id, mb.UserID, mailboxID, nullableString(draft), batch, jsonEncode(payload), now, now, now); err != nil {
			t.Fatal(err)
		}
	}
	insertSchedule("sched-single", draftID, "", "old single", []string{"old@example.test"})
	insertSchedule("sched-batch", "", "batch-1", "old batch", []string{"batch@example.test"})
	// 同一批次的第一条挂 draft_id，用来证明能按 batch 找到兄弟行。
	insertSchedule("sched-batch-owner", draftID, "batch-1", "old batch owner", []string{"owner@example.test"})
	if _, err := a.db.ExecContext(ctx, `INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,batch_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,'sent',?,?)`,
		"sched-sent", mb.UserID, mailboxID, draftID, "", `{"subject":"sent old"}`, now, now, now); err != nil {
		t.Fatal(err)
	}

	compose := mailComposeInput{MailboxID: mailboxID, To: []string{"new@example.test"}, CC: []string{"cc@example.test"}, Subject: "new subject", Text: "new body", HTML: "<p>new body</p>"}
	if err := a.refreshPendingScheduledSendContent(ctx, mb.UserID, draftID, compose, "new subject", nil); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	read := func(id string) scheduledSendPayload {
		var raw string
		if err := a.db.QueryRowContext(ctx, `SELECT payload_json FROM scheduled_sends WHERE id=?`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var payload scheduledSendPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	single := read("sched-single")
	if single.Subject != "new subject" || single.Text != "new body" || len(single.To) != 1 || single.To[0] != "new@example.test" {
		t.Fatalf("single schedule not refreshed: %+v", single)
	}
	if len(single.Attachments) != 1 || single.Attachments[0].Filename != "old.txt" {
		t.Fatalf("omitted attachments should be preserved: %+v", single.Attachments)
	}
	for _, id := range []string{"sched-batch", "sched-batch-owner"} {
		batch := read(id)
		if batch.Subject != "new subject" || batch.Text != "new body" {
			t.Fatalf("%s batch content not refreshed: %+v", id, batch)
		}
		if len(batch.To) != 1 || batch.To[0] == "new@example.test" {
			t.Fatalf("%s batch recipients must stay per-row: %v", id, batch.To)
		}
	}
	sent := read("sched-sent")
	if sent.Subject != "sent old" {
		t.Fatalf("sent row was modified: %+v", sent)
	}
}
