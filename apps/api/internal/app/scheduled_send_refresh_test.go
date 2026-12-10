package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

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
