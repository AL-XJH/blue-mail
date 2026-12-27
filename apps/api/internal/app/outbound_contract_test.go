package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	smtpserver "github.com/emersion/go-smtp"
)

func TestOutboundSMTPSizeContract(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	for _, tc := range []struct {
		configured int
		want       int64
	}{{0, 35 << 20}, {1, 1 << 20}, {35, 35 << 20}, {100, 37748736}} {
		a.updateConfig(func(c *Config) { c.SubmissionMaxMessageMB = tc.configured })
		if got := outboundMessageSizeLimit(*a.config()); got != tc.want {
			t.Fatalf("limit(%d)=%d want%d", tc.configured, got, tc.want)
		}
		if err := validateOutboundMessageSize(*a.config(), tc.want); err != nil {
			t.Fatal(err)
		}
		if err := validateOutboundMessageSize(*a.config(), tc.want+1); !errors.Is(err, errMessageTooLarge) {
			t.Fatalf("over-boundary=%v", err)
		}
		s := a.newSubmissionServer(":0", nil)
		if s.MaxMessageBytes != tc.want {
			t.Fatalf("SMTP advertised limit=%d want%d", s.MaxMessageBytes, tc.want)
		}
		_ = s.Close()
	}
	a.updateConfig(func(c *Config) { c.SubmissionMaxMessageMB = 1 })
	var before int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM smtp_send_events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	err := a.submitSMTPMessage(t.Context(), user, mb, mb.Address, []string{"recipient@example.test"}, strings.NewReader(strings.Repeat("x", (1<<20)+1)))
	var smtpErr *smtpserver.SMTPError
	if !errors.As(err, &smtpErr) || smtpErr.Code != 552 {
		t.Fatalf("SMTP oversize=%v", err)
	}
	var after int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM smtp_send_events`).Scan(&after); err != nil || after != before {
		t.Fatalf("SMTP rejected message charged: %d->%d err=%v", before, after, err)
	}
}

func TestOutboundRejectedRegularUserDoesNotConsumeAllowance(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SubmissionMaxMessageMB = 1; c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1" })
	client := audit118Client(t, a)
	mb := createTestMailbox(t, client, mustDefaultDomainID(t, a), "size-limit", "Size Limit", "Password123!", nil)
	user, err := a.userByID(t.Context(), mb.UserID)
	if err != nil {
		t.Fatal(err)
	}
	user.Limits.SMTPDailyLimit = 10
	user.Limits.SMTPMinuteLimit = 10
	req := mailComposeInput{To: []string{"recipient@example.test"}, Text: strings.Repeat("x", 1<<20)}
	if _, err := a.sendMailNow(t.Context(), user, &mb, req); !errors.Is(err, errMessageTooLarge) {
		t.Fatalf("large=%v", err)
	}
	req.Text = "small"
	if _, err := a.sendMailNow(t.Context(), user, &mb, req); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM smtp_send_events WHERE user_id=?`, user.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("allowance count=%d want1 err=%v", count, err)
	}
}

func TestOutboundSizeRejectsBeforeStateAndPreservesDraft(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1"; c.MaildirRoot = t.TempDir() })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", map[string]any{"mailboxId": mb.ID, "subject": "keep draft", "text": "unchanged"}, &draft); code != 201 {
		t.Fatal(code)
	}
	count := func(table string) int {
		var n int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := []int{count("messages"), count("smtp_send_events"), count("send_queue"), count("scheduled_sends")}
	encoded := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("z"), 14<<20))
	input := map[string]any{"mailboxId": mb.ID, "to": []string{"recipient@example.test"}, "subject": "too big", "text": "body", "attachments": []map[string]string{{"filename": "one.bin", "contentBase64": encoded}, {"filename": "two.bin", "contentBase64": encoded}}}
	var failure map[string]any
	if code := client.do("POST", "/api/mail/send", input, &failure); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized send=%d want413 response=%v", code, failure)
	}
	input["sendAt"] = a.now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	input["draftId"] = draft.ID
	if code := client.do("POST", "/api/mail/schedule-send", input, &failure); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized schedule=%d want413 response=%v", code, failure)
	}
	for i, table := range []string{"messages", "smtp_send_events", "send_queue", "scheduled_sends"} {
		if got := count(table); got != before[i] {
			t.Errorf("%s changed %d ->%d on size rejection", table, before[i], got)
		}
	}
	var kept MailMessage
	if code := client.do("GET", "/api/mail/messages/"+draft.ID+"?markRead=0", nil, &kept); code != 200 || kept.BodyText != "unchanged" {
		t.Fatalf("draft not preserved code=%d body=%q", code, kept.BodyText)
	}
}

func TestOutboundTwoTwelveMiBAttachmentsAndSchedule(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	host, port, received := startCapturingSMTP(t, 2)
	a.updateConfig(func(c *Config) {
		c.SMTPHost = host
		c.SMTPPort = port
		c.SMTPRequireTLS = false
		c.MaildirRoot = t.TempDir()
	})
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	encoded := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("z"), 12<<20))
	input := map[string]any{"mailboxId": mb.ID, "to": []string{"recipient@example.test"}, "subject": "fits", "text": "body", "attachments": []map[string]string{{"filename": "one.bin", "contentBase64": encoded}, {"filename": "two.bin", "contentBase64": encoded}}}
	var sent MailMessage
	if code := client.do("POST", "/api/mail/send", input, &sent); code != 201 {
		t.Fatal(code)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case wire := <-received:
		if len(wire) > 37748736 {
			t.Fatal("oversized wire")
		}
		t.Logf("12+12MiB accepted and relayed: MIME bytes=%d", len(wire))
	case <-time.After(3 * time.Second):
		t.Fatal("no SMTP")
	}
	due := a.now().Add(time.Hour)
	input["sendAt"] = due.UTC().Format(time.RFC3339Nano)
	var scheduled ScheduledSend
	if code := client.do("POST", "/api/mail/schedule-send", input, &scheduled); code != 201 {
		t.Fatal(code)
	}
	a.setNow(func() time.Time { return due.Add(time.Second) })
	if err := a.processDueScheduledSends(t.Context()); err != nil {
		t.Fatal(err)
	}
	var status, payload string
	if err := a.db.QueryRow(`SELECT status,payload_json FROM scheduled_sends WHERE id=?`, scheduled.ID).Scan(&status, &payload); err != nil || status != "sent" {
		t.Fatalf("scheduled status=%s err=%v", status, err)
	}
	if payload != "" {
		t.Fatalf("sent schedule kept %d bytes of payload with attachment base64", len(payload))
	}
}

func TestPrivateBCCDraftCreateUpdateSentAndBackfill(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	host, port, received := startCapturingSMTP(t, 2)
	a.updateConfig(func(c *Config) {
		c.SMTPHost = host
		c.SMTPPort = port
		c.SMTPRequireTLS = false
		c.MaildirRoot = t.TempDir()
	})
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	input := map[string]any{"mailboxId": mb.ID, "to": []string{"visible@example.test"}, "bcc": []string{"hidden@example.test"}, "subject": "private", "text": "body"}
	check := func(id, want string) {
		t.Helper()
		raw, err := os.ReadFile(maildirRawPathForTest(t, a, id))
		if err != nil {
			t.Fatal(err)
		}
		m, err := mail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if got := m.Header.Get("Bcc"); got != want {
			t.Errorf("private Bcc=%q want%q", got, want)
		}
	}
	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", input, &draft); code != 201 {
		t.Fatal(code)
	}
	check(draft.ID, "hidden@example.test")
	input["bcc"] = []string{"updated@example.test"}
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, input, &draft); code != 200 {
		t.Fatal(code)
	}
	check(draft.ID, "updated@example.test")
	var sent MailMessage
	if code := client.do("POST", "/api/mail/send", input, &sent); code != 201 {
		t.Fatal(code)
	}
	check(sent.ID, "updated@example.test")
	path := maildirRawPathForTest(t, a, sent.ID)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET raw_path='' WHERE id=?`, sent.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.backfillSQLiteMessagesToMaildir(context.Background()); err != nil {
		t.Fatal(err)
	}
	check(sent.ID, "updated@example.test")
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case wire := <-received:
		m, err := mail.ReadMessage(strings.NewReader(wire))
		if err != nil {
			t.Fatal(err)
		}
		if m.Header.Get("Bcc") != "" {
			t.Fatal("wire leaks Bcc")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no SMTP")
	}
	// Reusing the stored writer for a recipient copy must never emit Bcc.
	inbox, err := a.ensureFolder(t.Context(), mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	msg := storedMessage{MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<recipient-bcc@example.test>", From: mb.Address, To: []string{mb.Address}, BCC: []string{"hidden@example.test"}, Subject: "recipient copy", BodyText: "body", SentAt: a.now(), ReceivedAt: a.now()}
	id, err := a.insertMessage(t.Context(), msg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.writeStoredMessageToMaildir(t.Context(), id, msg, nil); err != nil {
		t.Fatal(err)
	}
	check(id, "")
}

func TestOutboundConfiguredLimitBoundary(t *testing.T) {
	// Fill with complete MIME base64 lines first. A very long ASCII subject
	// becomes encoded words and no longer adds one wire byte per character.
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SubmissionMaxMessageMB = 1; c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1" })
	user, mb := defaultAdminUserAndMailbox(t, a)
	req := mailComposeInput{To: []string{"recipient@example.test"}, Subject: "boundary", Text: strings.Repeat("x", 700000), HTML: "<p>x</p>"}
	raw, err := BuildMIME(MIMEMessage{From: mb.Address, FromName: mb.DisplayName, To: req.To, Subject: req.Subject, Text: req.Text, HTML: req.HTML, MessageID: "<" + "msg_" + strings.Repeat("x", 22) + "@blue-mail.local>", Date: a.now()})
	if err != nil {
		t.Fatal(err)
	}
	gap := (1 << 20) - len(raw)
	if gap < 1 {
		t.Fatal(gap)
	}
	lines := (gap - 1) / 78
	req.Text += strings.Repeat("x", lines*57)
	gap -= lines * 78
	req.Subject += strings.Repeat("s", gap)
	if _, err := a.sendMailNow(t.Context(), user, mb, req); err != nil {
		t.Fatalf("exact configured limit rejected: %v (gap=%s)", err, strconv.Itoa(gap))
	}
	req.Subject += "s"
	if _, err := a.sendMailNow(t.Context(), user, mb, req); err == nil {
		t.Fatal("one byte over configured limit accepted")
	}
}

func TestBase64WrappedLengthMatchesWriter(t *testing.T) {
	for _, n := range []int{0, 1, 2, 3, 56, 57, 58, 113, 114, 115, 1000} {
		var buf bytes.Buffer
		if err := writeBase64(&buf, bytes.NewReader(bytes.Repeat([]byte("a"), n))); err != nil {
			t.Fatal(err)
		}
		want := base64WrappedLength(int64(n))
		if n == 0 {
			// writeBase64 always terminates the part; an empty body is just CRLF.
			want = 2
		}
		if got := int64(buf.Len()); got != want {
			t.Fatalf("raw=%d wrappedLength=%d writer=%d", n, want, got)
		}
	}
}

func TestDraftMIMESizeEstimateBoundsRealMessage(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	attachment := bytes.Repeat([]byte("q"), 5000)
	raw, err := BuildMIME(MIMEMessage{From: "a@example.test", To: []string{"b@example.test"}, Subject: "hello",
		Text: "plain", HTML: "<p>html</p>", MessageID: "<x@example.test>", Date: a.now(),
		Attachments: []AttachmentInput{{Filename: "a.bin", ContentType: "application/octet-stream", ContentBase64: base64.StdEncoding.EncodeToString(attachment)}}})
	if err != nil {
		t.Fatal(err)
	}
	estimate := draftMIMESizeEstimate("hello", []string{"b@example.test"}, nil, nil, "plain", "<p>html</p>", int64(len(attachment)), 1)
	if estimate < int64(len(raw)) {
		t.Fatalf("estimate %d is smaller than the real MIME %d", estimate, len(raw))
	}
	if estimate > int64(len(raw))+16<<10 {
		t.Fatalf("estimate %d overshoots the real MIME %d by more than 16KiB", estimate, len(raw))
	}
}

func TestDraftSaveRejectsUnsendableAttachments(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SubmissionMaxMessageMB = 1; c.MaildirRoot = t.TempDir() })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	countDrafts := func() int {
		var n int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE folder_id IN (SELECT id FROM folders WHERE name='Drafts')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := countDrafts()
	oversized := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("z"), 900<<10))
	oversizedInput := map[string]any{"mailboxId": mb.ID, "subject": "draft too big", "text": "body",
		"attachments": []map[string]string{{"filename": "big.bin", "contentBase64": oversized}}}
	var failure map[string]any
	if code := client.do("POST", "/api/mail/drafts", oversizedInput, &failure); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized draft=%d want413 response=%v", code, failure)
	}
	if got := countDrafts(); got != before {
		t.Fatalf("rejected draft still stored: drafts %d -> %d", before, got)
	}
	smallInput := map[string]any{"mailboxId": mb.ID, "subject": "draft small", "text": "body",
		"attachments": []map[string]string{{"filename": "small.bin", "contentBase64": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("y"), 100<<10))}}}
	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", smallInput, &draft); code != http.StatusCreated {
		t.Fatalf("small draft=%d", code)
	}
	// 同一封草稿换回超限附件：拒绝，正文与附件保持原样。
	smallInput["text"] = "changed"
	smallInput["attachments"] = oversizedInput["attachments"]
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, smallInput, &failure); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized draft update=%d want413 response=%v", code, failure)
	}
	var kept MailMessage
	if code := client.do("GET", "/api/mail/messages/"+draft.ID+"?markRead=0", nil, &kept); code != 200 || kept.BodyText != "body" {
		t.Fatalf("draft changed after rejection: code=%d body=%q", code, kept.BodyText)
	}
	var attachments int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM attachments WHERE message_id=?`, draft.ID).Scan(&attachments); err != nil || attachments != 1 {
		t.Fatalf("draft attachments=%d want1 err=%v", attachments, err)
	}
}

// Content-Type 会原样进入附件部件头部，客户端可以把它写得比附件本身还长。
// 草稿预检必须把这部分计入，否则会先存下一封发送时才 413 的草稿。
func TestDraftSaveCountsAttachmentContentTypeInSizeEstimate(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SubmissionMaxMessageMB = 1; c.MaildirRoot = t.TempDir() })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	before := 0
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE folder_id IN (SELECT id FROM folders WHERE name='Drafts')`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"mailboxId": mb.ID, "subject": "draft with long content type", "text": "body",
		"attachments": []map[string]string{{
			"filename":      "small.bin",
			"contentType":   strings.Repeat("a", 1<<20) + "/plain",
			"contentBase64": base64.StdEncoding.EncodeToString(make([]byte, 1024)),
		}}}
	var failure map[string]any
	if code := client.do("POST", "/api/mail/drafts", input, &failure); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("long content type draft=%d want413 response=%v", code, failure)
	}
	after := 0
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE folder_id IN (SELECT id FROM folders WHERE name='Drafts')`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("rejected draft still stored: drafts %d -> %d", before, after)
	}
}

func TestDraftUpdateAllowsNonGrowingSaveOfLegacyOversizedDraft(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SubmissionMaxMessageMB = 1; c.MaildirRoot = t.TempDir() })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	draftsFolderID, err := a.ensureFolder(t.Context(), mb.ID, "Drafts")
	if err != nil {
		t.Fatal(err)
	}
	legacyBody := strings.Repeat("x", 1200<<10)
	stored := storedMessage{MailboxID: mb.ID, FolderID: draftsFolderID, MessageUID: newID("uid"), MessageID: "<legacy-draft@example.test>",
		From: mb.Address, Subject: "legacy", BodyText: legacyBody, BodyHTML: "<p>x</p>", IsRead: true, SentAt: a.now(), ReceivedAt: a.now()}
	id, err := a.insertMessage(t.Context(), stored, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := map[string]any{"mailboxId": mb.ID, "subject": "legacy", "text": legacyBody, "html": "<p>x</p>"}
	var saved MailMessage
	if code := client.do("POST", "/api/mail/drafts/"+id, base, &saved); code != http.StatusOK {
		t.Fatalf("non-growing save of legacy oversized draft=%d want200", code)
	}
	base["text"] = strings.Repeat("x", 1300<<10)
	var failure map[string]any
	if code := client.do("POST", "/api/mail/drafts/"+id, base, &failure); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("growing save=%d want413 response=%v", code, failure)
	}
}

// 草稿预算必须和发送预算同口径：12+12 MiB 附件编码后约 33.7 MiB，两边都接受；
// 14+14 MiB 编码后约 39 MiB，草稿与发送都必须 413。以前前者两边都过、后者草稿 201
// 而发送 413，草稿会永远发不出去。
func TestDraftAndSendAgreeOnAttachmentBudget(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1"; c.MaildirRoot = t.TempDir() })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	input := func(mib int) map[string]any {
		encoded := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), mib<<20))
		return map[string]any{"mailboxId": mb.ID, "to": []string{"recipient@example.test"}, "subject": "budget", "text": "body",
			"attachments": []map[string]string{{"filename": "one.bin", "contentBase64": encoded}, {"filename": "two.bin", "contentBase64": encoded}}}
	}
	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", input(12), &draft); code != http.StatusCreated {
		t.Fatalf("12+12 MiB draft=%d want201", code)
	}
	var sent MailMessage
	if code := client.do("POST", "/api/mail/send", input(12), &sent); code != http.StatusCreated {
		t.Fatalf("12+12 MiB send=%d want201", code)
	}
	var failure map[string]any
	if code := client.do("POST", "/api/mail/drafts", input(14), &failure); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("14+14 MiB draft=%d want413 response=%v", code, failure)
	}
	if code := client.do("POST", "/api/mail/send", input(14), &failure); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("14+14 MiB send=%d want413 response=%v", code, failure)
	}
}

// 草稿更新时旧附件行会先删；如果随后 maildir 重写失败，旧文件就没有任何行引用。
// 不清掉它们，每次失败的保存都会在 DataDir/attachments 下留一份永久孤儿。
func TestDraftRewriteFailureRemovesReplacedAttachmentFiles(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	old := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("o"), 32<<10))
	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", map[string]any{"mailboxId": mb.ID, "subject": "old", "text": "body",
		"attachments": []map[string]string{{"filename": "old.bin", "contentBase64": old}}}, &draft); code != http.StatusCreated {
		t.Fatalf("create draft=%d", code)
	}
	var oldPath string
	if err := a.db.QueryRow(`SELECT storage_path FROM attachments WHERE message_id=?`, draft.ID).Scan(&oldPath); err != nil {
		t.Fatal(err)
	}
	if oldPath == "" {
		t.Fatal("draft attachment was not stored on disk")
	}
	// 让 maildir 重写必然失败：把 MaildirRoot 指到一个普通文件下面（ENOTDIR）。
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(c *Config) { c.MaildirRoot = filepath.Join(blocker, "maildir") })
	replacement := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("n"), 16<<10))
	var failure map[string]any
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{"mailboxId": mb.ID, "subject": "new", "text": "body2",
		"attachments": []map[string]string{{"filename": "new.bin", "contentBase64": replacement}}}, &failure); code != http.StatusInternalServerError {
		t.Fatalf("update with broken maildir=%d want500 response=%v", code, failure)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("replaced attachment file left on disk with no row: %v", err)
	}
	var rows int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM attachments WHERE message_id=?`, draft.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("attachments rows=%d want1 err=%v", rows, err)
	}
}
