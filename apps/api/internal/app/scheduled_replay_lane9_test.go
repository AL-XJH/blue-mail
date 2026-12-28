package app

import (
	"net/http"
	"slices"
	"testing"
)

func TestLane9ScheduledBatchReplayAfterFirstCancellation(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	recipients := []string{"one@example.test", "two@example.test"}
	const batchID = "replay-after-cancellation"
	rows := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, recipients, batchID)
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{
		"mailboxId": draft.MailboxID, "baseModseq": draft.IMAPModSeq, "to": recipients, "subject": "new subject", "text": "current\n  preview",
	}, nil); code != http.StatusOK {
		t.Fatalf("edit = %d", code)
	}
	if code := client.do("DELETE", "/api/mail/schedule-send/"+rows[0].ID, nil, nil); code != http.StatusOK {
		t.Fatalf("cancel first = %d", code)
	}
	list := func() ScheduledSend {
		t.Helper()
		var page struct{ Items []ScheduledSend }
		if code := client.do("GET", "/api/mail/scheduled-sends?mailboxId="+draft.MailboxID, nil, &page); code != http.StatusOK || len(page.Items) != 1 {
			t.Fatalf("list status=%d rows=%d", code, len(page.Items))
		}
		item := page.Items[0]
		if item.ID != rows[1].ID || item.Status != "pending" || !slices.Equal(item.To, recipients[1:]) {
			t.Fatalf("unexpected survivor: %q %v", item.Status, item.To)
		}
		return item
	}
	before := list()
	if before.Subject != "new subject" || before.Snippet != "current preview" {
		t.Fatalf("stale list preview: %q (%q)", before.Subject, before.Snippet)
	}
	// 刷新后重放旧请求，已撤销的行不能复活，仍在等待的行必须回显当前预览。
	for i, row := range rows {
		input := map[string]any{"mailboxId": draft.MailboxID, "batchId": batchID, "sendAt": row.SendAt, "subject": row.Subject, "text": "body", "to": row.To}
		if i == 0 {
			input["draftId"] = draft.ID
		}
		var replay ScheduledSend
		code := client.do("POST", "/api/mail/schedule-send", input, &replay)
		if i == 0 {
			if code != http.StatusConflict {
				t.Fatalf("replayed canceled schedule = %d", code)
			}
			continue
		}
		if code != http.StatusOK || replay.ID != row.ID || replay.Status != "pending" || !replay.SendAt.Equal(row.SendAt) || !slices.Equal(replay.To, row.To) {
			t.Fatalf("replay status=%d row=%q recipients=%v", code, replay.Status, replay.To)
		}
		after := list()
		if before.Subject != after.Subject || before.Snippet != after.Snippet || replay.Subject != after.Subject || replay.Snippet != after.Snippet {
			t.Fatalf("preview changed from %q to %q (%q), replayed %q (%q)", before.Subject, after.Subject, after.Snippet, replay.Subject, replay.Snippet)
		}
	}
}
