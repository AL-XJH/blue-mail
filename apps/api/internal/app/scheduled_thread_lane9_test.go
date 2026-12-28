package app

import (
	"bytes"
	"net/http"
	"net/mail"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

// 第一位收件人撤销后，后续排期仍跟随草稿变更。嵌套注释中的本地邮件 ID
// 不能成为新会话的父邮件，也不能被带到已发送副本或中继收到的 MIME 中。
func TestLane9ScheduledReplyThreadAfterHeadCancellation(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	ctx := t.Context()
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false })
	parent, _, _ := insertInboxMessage(t, a, ctx, draft.MailboxID, "<parent@example.test>", false)
	other, _, _ := insertInboxMessage(t, a, ctx, draft.MailboxID, "<other@example.test>", false)
	recipients := []string{"removed@example.test", "remaining@example.test"}
	rows := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, recipients, "reply-thread-batch")
	if code := client.do("DELETE", "/api/mail/schedule-send/"+rows[0].ID, nil, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	list := func() ScheduledSend {
		t.Helper()
		var page struct{ Items []ScheduledSend }
		if code := client.do("GET", "/api/mail/scheduled-sends?mailboxId="+draft.MailboxID, nil, &page); code != 200 || len(page.Items) != 1 || page.Items[0].ID != rows[1].ID {
			t.Fatalf("list status=%d rows=%d", code, len(page.Items))
		}
		return page.Items[0]
	}
	if got := list(); got.Status != "pending" || got.Subject != rows[1].Subject || !slices.Equal(got.To, recipients[1:]) {
		t.Fatalf("remaining schedule status=%q subject=%q to=%v", got.Status, got.Subject, got.To)
	}
	const refs = "<root@example.test> <parent@example.test>"
	edit := func(subject, reference string, want int) {
		t.Helper()
		code := client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{
			"mailboxId": draft.MailboxID, "baseModseq": draft.IMAPModSeq, "subject": subject,
			"to": recipients, "text": "reply body", "references": reference,
		}, nil)
		if code != want {
			t.Fatalf("edit %q status=%d", subject, code)
		}
	}
	edit("new reply", "<root@example.test><PARENT@example.test> (note (copied) <other@example.test> )", http.StatusOK)
	edit("stale reply", "<other@example.test>", http.StatusConflict)
	if row := list(); row.Subject != "new reply" || row.Snippet != "reply body" || !slices.Equal(row.To, recipients[1:]) {
		t.Fatalf("stale schedule subject=%q to=%v", row.Subject, row.To)
	}
	verifyHeader := func(raw []byte) {
		t.Helper()
		msg, err := mail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(strings.Fields(msg.Header.Get("References")), " "); got != refs || msg.Header.Get("In-Reply-To") != "" {
			t.Fatalf("references=%q parent=%q", got, msg.Header.Get("In-Reply-To"))
		}
	}
	checkCopy := func(id, folder string) {
		t.Helper()
		var msg MailMessage
		code := client.do("GET", "/api/mail/messages/"+id+"?markRead=0", nil, &msg)
		if code != 200 || msg.Folder != folder || msg.Subject != "new reply" || msg.References != refs || msg.ThreadID != "parent@example.test" {
			t.Fatalf("copy status=%d folder=%q thread=%q refs=%q", code, msg.Folder, msg.ThreadID, msg.References)
		}
		raw, err := os.ReadFile(trackedRawPath(t, a, id))
		if err != nil {
			t.Fatal(err)
		}
		verifyHeader(raw)
	}
	checkCopy(draft.ID, "Drafts")
	// 同一截止时间被两个扫描者读到。只有一份已发送副本和一封 SMTP 邮件可以产生。
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			<-start
			for _, row := range rows {
				a.processScheduledSendByID(ctx, row.ID, queueTimestamp(row.SendAt))
			}
		})
	}
	close(start)
	wg.Wait()
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	var sent string
	if err := a.db.QueryRow("SELECT COUNT(*),COALESCE(MAX(sent_message_id),'') FROM send_queue").Scan(&count, &sent); err != nil || count != 1 || sent == "" {
		t.Fatalf("queued=%d err=%v", count, err)
	}
	attempts, accepted := smtp.snapshot()
	if len(attempts) != 1 || accepted != 1 || !slices.Equal(attempts[0].Rcpts, recipients[1:]) {
		t.Fatalf("attempts=%v accepted=%d", attempts, accepted)
	}
	smtp.mu.Lock()
	raw := bytes.Clone(smtp.accepted[0])
	smtp.mu.Unlock()
	verifyHeader(raw)
	msg, _, err := a.parseMaildirMessage(raw, "")
	if err != nil || msg.Subject != "new reply" || !slices.Equal(msg.To, recipients[1:]) {
		t.Fatalf("SMTP subject=%q to=%v err=%v", msg.Subject, msg.To, err)
	}
	if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
		t.Fatal(err)
	}
	checkCopy(sent, "Sent")
	page := getMailMessagePage(t, client, "/api/mail/messages/"+parent+"/thread")
	if len(page.Items) != 3 {
		t.Fatalf("thread has %d members", len(page.Items))
	}
	for _, id := range []string{parent, draft.ID, sent} {
		if !mailPageContains(page.Items, id) {
			t.Fatalf("thread missing %s", id)
		}
	}
	for _, msg := range page.Items {
		if msg.ThreadCount != 3 {
			t.Fatalf("thread count=%d", msg.ThreadCount)
		}
	}
	unrelated := getMailMessagePage(t, client, "/api/mail/messages/"+other+"/thread")
	if len(unrelated.Items) != 1 || unrelated.Items[0].ID != other {
		t.Fatal("comment merged unrelated conversations")
	}
}
