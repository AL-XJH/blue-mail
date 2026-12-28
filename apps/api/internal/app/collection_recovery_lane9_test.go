package app

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"
)

// A queued copy belongs to the target selected at send time. Neither the Sent
// folder nor the current domain configuration is a source of truth on retry.
func TestLane9CollectionRetryAfterSentPurgeAndRetarget(t *testing.T) {
	a, admin, original, replacement, sender := collectionFixture(t)
	_, archive := defaultAdminUserAndMailbox(t, a)
	writer := loginAs(t, admin.server, sender.Address, "Password123!")
	reader := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "archive-reader", []string{"messages:read", "domains:read"})}
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	setCollection(t, admin, original.DomainID, archive.ID)
	quota := func(mb int) {
		t.Helper()
		var box Mailbox
		if code := admin.do("POST", "/api/admin/mailboxes/"+archive.ID, map[string]any{"quotaMb": mb}, &box); code != 200 || box.QuotaMB != mb {
			t.Fatalf("set quota to %d: status=%d got=%d", mb, code, box.QuotaMB)
		}
	}
	quota(1)
	const filename = "quarterly-recovery.bin"
	data := bytes.Repeat([]byte{0, 1, 2, 3, 244, 255, 6, 7}, 1<<17)
	to := []string{original.Address, "archive+sales@a.test"}
	var sent MailMessage
	if code := writer.do("POST", "/api/mail/send", map[string]any{
		"to": to, "subject": "first dispatch", "text": "before the switch",
		"attachments": []AttachmentInput{{Filename: filename, ContentType: "application/octet-stream", ContentBase64: base64.StdEncoding.EncodeToString(data)}},
	}, &sent); code != 201 || len(sent.Attachments) != 1 || sent.MessageID == "" {
		t.Fatalf("initial send: status=%d attachments=%d", code, len(sent.Attachments))
	}
	jobs := func(filters string) []localDeliveryJobInfo {
		t.Helper()
		var page struct {
			Items   []localDeliveryJobInfo
			HasMore bool
		}
		if code := reader.do("GET", "/api/open/v1/local-delivery-jobs?"+filters, nil, &page); code != 200 || page.HasMore {
			t.Fatalf("diagnostics: status=%d more=%t", code, page.HasMore)
		}
		return page.Items
	}
	pending := jobs("targetMailboxId=" + archive.ID + "&status=pending&errorCode=mailbox_quota_exceeded")
	if len(pending) != 1 || pending[0].DeliveryState != "backoff" || pending[0].Attempts != 1 {
		t.Fatalf("expected one deferred copy: %+v", pending)
	}
	job := pending[0].ID
	if ready := jobs("relatedJobId=" + job + "&status=delivered"); len(ready) != 1 || ready[0].TargetMailboxID != original.ID {
		t.Fatalf("original delivery: %+v", ready)
	}
	search := "/api/open/v1/mailboxes/" + archive.ID + "/messages?folder=Inbox&q=" + filename
	assertMailMessageIDs(t, getMailMessagePage(t, reader, search).Items, nil)

	var bulk struct{ Updated int }
	if code := writer.do("POST", "/api/mail/messages/bulk", map[string]any{"action": "trash", "ids": []string{sent.ID}}, &bulk); code != 200 || bulk.Updated != 1 {
		t.Fatalf("trash sent: status=%d updated=%d", code, bulk.Updated)
	}
	trash, err := a.ensureFolder(t.Context(), sender.ID, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	var clear struct{ Cleared, Remaining int }
	if code := writer.do("POST", "/api/mail/clear-folder", map[string]string{"mailboxId": sender.ID, "folderId": trash}, &clear); code != 200 || clear.Cleared != 1 || clear.Remaining != 0 {
		t.Fatalf("purge sent: status=%d result=%+v", code, clear)
	}
	if code := writer.do("GET", "/api/mail/attachments/"+sent.Attachments[0].ID, nil, nil); code != 404 {
		t.Fatalf("purged attachment status=%d", code)
	}
	setCollection(t, admin, original.DomainID, replacement.ID)
	quota(4)
	a.processLocalDelivery(t.Context(), job)
	if waiting := jobs("jobId=" + job + "&deliveryState=backoff"); len(waiting) != 1 || waiting[0].Attempts != 1 {
		t.Fatalf("early poll consumed retry: %+v", waiting)
	}
	a.setNow(func() time.Time { return now.Add(2 * time.Minute) })
	a.processLocalDelivery(t.Context(), job)
	a.processLocalDelivery(t.Context(), job)
	if done := jobs("jobId=" + job); len(done) != 1 || done[0].TargetMailboxID != archive.ID || done[0].Status != "delivered" || done[0].Attempts != 2 || done[0].LastError != "" {
		t.Fatalf("retry: %+v", done)
	}
	if code := writer.do("POST", "/api/mail/send", map[string]any{"to": to, "subject": "second dispatch", "text": "after the switch"}, nil); code != 201 {
		t.Fatalf("follow-up send: %d", code)
	}
	if _, err := a.syncMaildirOnceDetailed(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		box  Mailbox
		want []string
	}{
		{original, []string{"second dispatch", "first dispatch"}},
		{replacement, []string{"second dispatch"}},
		{sender, []string{"second dispatch"}},
		{*archive, []string{"first dispatch"}},
	} {
		page := getAdminMessagePage(t, admin, "/api/admin/messages?mailboxId="+tc.box.ID+"&q=dispatch")
		var subjects []string
		for _, m := range page.Items {
			subjects = append(subjects, m.Subject)
		}
		if !slices.Equal(subjects, tc.want) {
			t.Fatalf("%s: subjects=%v want=%v", tc.box.Address, subjects, tc.want)
		}
	}
	page := getMailMessagePage(t, reader, search)
	if len(page.Items) != 1 || page.Items[0].MessageID != sent.MessageID || page.Items[0].IsRead {
		t.Fatalf("archive search: matches=%d, expected one unread original", len(page.Items))
	}
	id := page.Items[0].ID
	var msg MailMessage
	if code := reader.do("GET", "/api/open/v1/messages/"+id, nil, &msg); code != 200 || msg.BodyText != "before the switch" || !slices.Equal(msg.To, to) || len(msg.BCC) != 0 || len(msg.Attachments) != 1 {
		t.Fatalf("archive detail: status=%d to=%v bcc=%d attachments=%d", code, msg.To, len(msg.BCC), len(msg.Attachments))
	}
	att := msg.Attachments[0]
	if att.Filename != filename || att.MessageID != id || att.SizeBytes != int64(len(data)) || att.ID == sent.Attachments[0].ID {
		t.Fatalf("wrong recovered attachment: %+v", att)
	}
	req, err := http.NewRequestWithContext(t.Context(), "GET", reader.server.URL+"/api/open/v1/attachments/"+att.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+reader.bearer)
	resp, err := reader.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || err != nil || !bytes.Equal(got, data) {
		t.Fatalf("download: status=%d size=%d err=%v", resp.StatusCode, len(got), err)
	}
	state, err := a.maildirMessageState(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(state.RawPath)
	if err != nil {
		t.Fatal(err)
	}
	parsed, files, err := a.parseMaildirMessage(raw, archive.Address)
	if err != nil || parsed.MessageID != sent.MessageID || len(files) != 1 || files[0].Filename != filename {
		t.Fatalf("Maildir copy: message=%s files=%d err=%v", parsed.MessageID, len(files), err)
	}
	content, err := files[0].contentBytes()
	if err != nil || !bytes.Equal(content, data) {
		t.Fatalf("Maildir attachment: size=%d err=%v", len(content), err)
	}
}
