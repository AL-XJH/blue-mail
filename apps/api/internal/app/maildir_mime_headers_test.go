package app

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// rewriteMessageMaildir / 草稿保存走 buildStoredMessageMIME 重建 raw 邮件。
// .177 把 In-Reply-To/References 写进了出站 MIME 和数据库，但这条重建路径
// 没有带上它们，Reply-To 更是完全没进 MIMEMessage —— IMAP 客户端看到的
// 草稿/已发送副本会丢线程头，备份恢复后 Reply-To 也会消失。
func TestStoredMaildirMIMEPreservesReplyAndThreadHeaders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	folderID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.insertMessage(ctx, storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  "<mime-headers@example.test>",
		Subject:    "hello",
		From:       "sender@example.test",
		ReplyTo:    `"Support" <support@example.test>`,
		InReplyTo:  "<parent@example.test>",
		References: "<root@example.test> <parent@example.test>",
		To:         []string{mailbox.Address},
		SentAt:     a.now(),
		ReceivedAt: a.now(),
		Snippet:    "hello",
		BodyText:   "hello",
		BodyHTML:   "<p>hello</p>",
		IsRead:     true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	queries := countMailQueries(t, a)
	if err := a.rewriteMessageMaildir(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := queries.Load(); got > 3 {
		t.Fatalf("rewrite issued %d queries, want <= 3", got)
	}
	var rawPath string
	if err := a.db.QueryRow(`SELECT raw_path FROM messages WHERE id=?`, id).Scan(&rawPath); err != nil {
		t.Fatal(err)
	}
	if rawPath == "" {
		t.Fatal("rewriteMessageMaildir did not write a raw file")
	}
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, header := range []string{
		`Reply-To: "Support" <support@example.test>`,
		"In-Reply-To: <parent@example.test>",
		"References: <root@example.test> <parent@example.test>",
	} {
		if !bytes.Contains(raw, []byte(header)) {
			t.Fatalf("raw maildir file is missing %q:\n%s", header, raw)
		}
	}
}

func BenchmarkRewriteMaildirMessage(b *testing.B) {
	a, ctx, _ := benchSeed(b, 1)
	stopTestWorkers(a)
	root := b.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	queries := countMailQueries(b, a)
	for b.Loop() {
		if err := a.rewriteMessageMaildir(ctx, "bench-msg-0"); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestMaildirWriteTargetRequiresOwnedFolder(t *testing.T) {
	a, box, inbox, base, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	id, _ := insertCrashFixtureMessage(t, a, box, inbox, "<target@example.test>")
	before := trackedRawPath(t, a, id)
	if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT 'other',user_id,domain_id,'other','other@example.test',display_name,password_hash,created_at,updated_at FROM mailboxes WHERE id=?`, box); err != nil {
		t.Fatal(err)
	}
	foreign, err := a.ensureFolder(t.Context(), "other", "Elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.moveMessageMaildir(t.Context(), id, foreign); err == nil {
		t.Fatal("accepted foreign folder")
	}
	if trackedRawPath(t, a, id) != before {
		t.Fatal("move changed source path")
	}
	if _, err := os.Stat(before); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(maildirFolderPath(base, "Elsewhere")); !os.IsNotExist(err) {
		t.Fatalf("unexpected foreign directory: %v", err)
	}
}

func TestMaildirRebuildLegacyThreadColumnsKeepsAttachments(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	stopTestWorkers(a)
	id, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<legacy-rebuild@example.test>", false)
	if _, err := a.storeAttachmentBytesWithDB(ctx, a.db, id, AttachmentInput{Filename: "legacy.txt", ContentType: "text/plain"}, []byte("legacy data")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("ALTER TABLE messages RENAME COLUMN msg_references TO legacy_references"); err != nil {
		t.Fatal(err)
	}
	if err := a.rewriteMessageMaildir(ctx, id); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(maildirRawPathForTest(t, a, id))
	if err != nil {
		t.Fatal(err)
	}
	msg, parts, err := a.parseMaildirMessage(raw, "")
	if err != nil || msg.Subject != "invariant" || len(parts) != 1 || parts[0].Filename != "legacy.txt" || string(parts[0].decodedContent) != "legacy data" {
		t.Fatalf("subject=%q parts=%d err=%v", msg.Subject, len(parts), err)
	}
}

func TestMaildirMIMERebuildRejectsStaleBody(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	ctx := t.Context()
	stale, err := a.maildirMIMEMessage(ctx, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{"mailboxId": draft.MailboxID, "text": "current body", "subject": "current subject"}, nil); code != 200 {
		t.Fatal(code)
	}
	before, err := a.maildirMessageState(ctx, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(before.RawPath)
	if err != nil || !bytes.Contains(raw, []byte("current subject")) {
		t.Fatalf("new MIME missing: %v", err)
	}
	// 另一个写者已提交，重建不能把旧正文与新文件路径、版本号拼在一起。
	defer a.lockMaildirMessage(draft.ID)()
	if err := a.rebuildMaildirMIMELocked(ctx, draft.ID, stale, ""); err != errMessageSourceChanged {
		t.Fatalf("stale rebuild err=%v", err)
	}
	if after, err := a.maildirMessageState(ctx, draft.ID); err != nil || after != before {
		t.Fatalf("before=%+v after=%+v err=%v", before, after, err)
	}
	if got, err := os.ReadFile(before.RawPath); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("new MIME replaced: %v", err)
	}
}

func TestMaildirReportPreservesDiagnosticsAndOriginalHeaders(t *testing.T) {
	a := newTestApp(t)
	user, box := defaultAdminUserAndMailbox(t, a)
	ctx, mb := context.WithValue(t.Context(), userContextKey, user), box.ID
	stopTestWorkers(a)
	inbox := reconcileTestFolder(t, a, mb, "Inbox", "inbox")
	const diagnostics = "Reporting-MTA: dns; mx.example.test\r\n\r\nAction: failed\r\nStatus: 5.1.1"
	const headers = "From: sender@example.test\r\nSubject: Original subject"
	raw := strings.Join([]string{
		"From: postmaster@example.test", "Content-Type: multipart/report; report-type=delivery-status; boundary=report", "",
		"--report", "Content-Type: text/plain", "", "Cannot deliver",
		"--report", "Content-Type: message/delivery-status", "", diagnostics,
		"--report", "Content-Type: text/rfc822-headers", "Content-Transfer-Encoding: quoted-printable", "", strings.ReplaceAll(headers, ":", "=3A"), "--report--", ""}, "\r\n")
	msg, files, err := a.parseMaildirMessage([]byte(raw), "owner@example.test")
	if err != nil || msg.BodyText != "Cannot deliver" || msg.Snippet != "Cannot deliver" || len(files) != 2 {
		t.Fatalf("text=%q snippet=%q files=%d err=%v", msg.BodyText, msg.Snippet, len(files), err)
	}
	msg.MailboxID, msg.FolderID = mb, inbox
	id, err := a.insertMessage(ctx, msg, files)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"delivery-status.txt": diagnostics, "original-headers.txt": headers} {
		var attID string
		if err := a.db.QueryRow("SELECT id FROM attachments WHERE message_id=? AND filename=?", id, name).Scan(&attID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/mail/attachments/"+attID, nil)
		rec := httptest.NewRecorder()
		a.handleAttachment(rec, withChiParam(req, "id", attID))
		if rec.Code != http.StatusOK || rec.Body.String() != content || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") {
			t.Errorf("%s status=%d size=%d", name, rec.Code, rec.Body.Len())
		}
	}
}

func TestMaildirReportOnlyUsesFirstPartForDisplay(t *testing.T) {
	for _, tc := range []struct{ media, name string }{
		{"message/global-delivery-status", "delivery-status.txt"}, {"message/disposition-notification", "disposition-notification.txt"}, {"message/global-disposition-notification", "disposition-notification.txt"}, {"message/feedback-report", "feedback-report.txt"}, {"message/global-headers", "original-headers.txt"},
	} {
		raw := strings.Join([]string{"Content-Type: multipart/report; boundary=r", "",
			"--r", "Content-Type: multipart/alternative; boundary=a", "", "--a", "Content-Type: text/html", "", "<p>Receipt</p>", "--a--",
			"--r", "Content-Type: " + tc.media, "", "Report bytes",
			"--r", "Content-Type: text/plain", "", "Original text", "--r--", ""}, "\r\n")
		msg, files, err := parseExternalIMAPRawForSnippet([]byte(raw))
		if err != nil || msg.BodyText != "Receipt" || msg.Snippet != "Receipt" || len(files) != 2 || files[0].Filename != tc.name || files[0].ContentType != tc.media || string(files[1].decodedContent) != "Original text" {
			t.Errorf("%s text=%q snippet=%q files=%d err=%v", tc.media, msg.BodyText, msg.Snippet, len(files), err)
		}
	}
}

func BenchmarkRewriteMaildirPrivateDraft(b *testing.B) {
	a, ctx, mb := benchSeed(b, 1)
	stopTestWorkers(a)
	root := b.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	drafts, err := a.ensureFolder(ctx, mb, "Drafts")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET folder_id=?, bcc_addrs='["hidden@example.test"]' WHERE id='bench-msg-0'`, drafts); err != nil {
		b.Fatal(err)
	}
	queries := countMailQueries(b, a)
	for b.Loop() {
		if err := a.rewriteMessageMaildir(ctx, "bench-msg-0"); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestMaildirRebuildBccUsesWriteTarget(t *testing.T) {
	a, ctx, mb := benchSeed(t, 3)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	inbox, err := a.ensureFolder(ctx, mb, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	drafts, err := a.ensureFolder(ctx, mb, "Drafts")
	if err != nil {
		t.Fatal(err)
	}
	sent, err := a.ensureFolder(ctx, mb, "Sent")
	if err != nil {
		t.Fatal(err)
	}
	queries := countMailQueries(t, a)
	for _, tc := range []struct {
		id, source, target string
		private            bool
	}{
		{"bench-msg-0", drafts, "", true},
		{"bench-msg-1", drafts, inbox, false},
		{"bench-msg-2", inbox, sent, true},
	} {
		if _, err := a.db.Exec(`UPDATE messages SET folder_id=?, bcc_addrs='["hidden@example.test"]' WHERE id=?`, tc.source, tc.id); err != nil {
			t.Fatal(err)
		}
		queries.Store(0)
		if tc.target == "" {
			if err := a.rewriteMessageMaildir(ctx, tc.id); err != nil {
				t.Fatal(err)
			}
			if got := queries.Load(); got > 3 {
				t.Fatalf("draft rewrite issued %d queries, want <=3", got)
			}
		} else if err := a.moveMessageMaildir(ctx, tc.id, tc.target); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(trackedRawPath(t, a, tc.id))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte("hidden@example.test")) != tc.private {
			t.Errorf("%s unexpected Bcc visibility", tc.id)
		}
	}
}

func TestMaildirTabularExportsSurviveStorageAndSearch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	const csv = "name,amount\r\nCaf\xe9,99"
	const tsv = "item\tcount\r\n茶\t5"
	raw := strings.Join([]string{
		"From: exports@example.test", "Subject: Daily export", "Content-Type: multipart/mixed; boundary=parts", "",
		"--parts", "Content-Type: text/csv; charset=iso-8859-1", "Content-Transfer-Encoding: quoted-printable", "", "name,amount", "Caf=E9,99",
		"--parts", "Content-Type: text/tab-separated-values", "Content-Disposition: inline", "", tsv,
		"--parts", "Content-Type: text/csv; name=detail.csv", "", "a,b",
		"--parts", "Content-Type: text/csv", "", "",
		"--parts", "Content-Type: text/plain", "", "Totals attached", "--parts--", ""}, "\r\n")
	msg, parts, err := a.parseMaildirMessage([]byte(raw), mb.Address)
	if err != nil || msg.BodyText != "Totals attached" || msg.Snippet != msg.BodyText || len(parts) != 3 {
		t.Fatalf("body=%q snippet=%q parts=%d err=%v", msg.BodyText, msg.Snippet, len(parts), err)
	}
	msg.MailboxID = mb.ID
	msg.FolderID = reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	id, err := a.insertMessage(t.Context(), msg, parts)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := a.attachmentInputsForMessageRaw(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := a.buildStoredMessageMIME(t.Context(), msg, stored)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, files, err := parseExternalIMAPRawForSnippet(wire)
	if err != nil || rebuilt.BodyText != msg.BodyText || len(files) != 3 {
		t.Fatalf("body=%q files=%d err=%v", rebuilt.BodyText, len(files), err)
	}
	want := map[string]string{"report.csv": csv, "report.tsv": tsv, "detail.csv": "a,b"}
	for _, file := range files {
		data, err := file.contentBytes()
		if expected, ok := want[file.Filename]; err != nil || !ok || string(data) != expected {
			t.Fatalf("export %q changed: %v", file.Filename, err)
		}
		delete(want, file.Filename)
	}
	for _, query := range []string{"filetype=csv", "filetype=tsv", "q=mime:text/tab-separated-values+filename:report.csv"} {
		assertSearchResult(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&"+query, id)
	}
}
