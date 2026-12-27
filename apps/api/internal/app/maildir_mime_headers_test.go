package app

import (
	"bytes"
	"context"
	"os"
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
