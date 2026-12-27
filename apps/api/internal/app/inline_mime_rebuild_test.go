package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 重建 raw MIME（保存草稿、刷新 Sent 副本、原件缺失重建）以前把内嵌图当
// 普通附件平铺在 multipart/mixed 里，也不写 Content-ID：正文里的 cid: 引用
// 在 IMAP 客户端打开重建后的草稿/已发送副本时全是碎图（webmail 走数据库
// 所以看不出来）。内嵌图必须与正文同处 multipart/related 并带 Content-ID。
func TestStoredMaildirMIMERebuildKeepsInlineImageParts(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	id, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<inline-rebuild@example.test>", true)
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET body_html=? WHERE id=?`,
		`<p>hi</p><img src="cid:logo@example.test" alt="logo">`, id); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.config().DataDir, "attachments", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\ninline-image-bytes")
	storagePath := filepath.Join(dir, "logo.png")
	if err := os.WriteFile(storagePath, png, 0o600); err != nil {
		t.Fatal(err)
	}
	attachmentID := newID("att")
	if _, err := a.db.ExecContext(ctx, `INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,content_id,created_at)
		VALUES(?,?,?,?,?,?,?,?)`, attachmentID, id, "logo.png", "image/png", len(png), storagePath, "logo@example.test", a.now().UTC().Format("2006-01-02T15:04:05Z07:00")); err != nil {
		t.Fatal(err)
	}

	if err := a.rewriteMessageMaildir(ctx, id); err != nil {
		t.Fatalf("rewrite maildir: %v", err)
	}
	var rawPath string
	if err := a.db.QueryRow(`SELECT raw_path FROM messages WHERE id=?`, id).Scan(&rawPath); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	// 头部名字由 textproto 规范化（Content-Id），比较时统一小写。
	lowerRaw := bytes.ToLower(raw)
	for _, want := range []string{
		`multipart/related; type="multipart/alternative"`,
		"content-id: <logo@example.test>",
		"content-disposition: inline;",
	} {
		if !bytes.Contains(lowerRaw, []byte(want)) {
			t.Fatalf("rebuilt raw is missing %q:\n%s", want, raw)
		}
	}

	// 重建出来的 raw 必须还能被我们自己解析回来（IMAP 客户端与 maildir
	// 同步读的是同一份结构），否则 cid 映射只是换个地方碎。
	parsed, attachments, err := a.parseMaildirMessage(raw, "")
	if err != nil {
		t.Fatalf("rebuilt raw is unparsable: %v", err)
	}
	if !strings.Contains(parsed.BodyHTML, `cid:logo@example.test`) {
		t.Fatalf("rebuilt body lost the cid reference: %q", parsed.BodyHTML)
	}
	if len(attachments) != 1 || attachments[0].ContentID != "logo@example.test" {
		t.Fatalf("rebuilt attachments = %+v, want one inline part with Content-ID", attachments)
	}
}

func TestRuleForwardRebuildKeepsInlineImageParts(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	id, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<forward-inline@example.test>", true)
	png := []byte("\x89PNG\r\n\x1a\ninline-image-bytes")
	input := AttachmentInput{Filename: "logo.png", ContentType: "image/png", ContentID: "logo@example.test"}
	if _, err := a.storeAttachmentBytesWithDB(ctx, a.db, id, input, png); err != nil {
		t.Fatal(err)
	}
	msg := storedMessage{From: "sender@example.test", To: []string{"user@example.test"}, Subject: "logo", BodyHTML: "<img src=\"cid:logo@example.test\">"}
	raw, skipped, err := a.ruleForwardMIME(ctx, id, msg, "user@example.test")
	if err != nil || skipped {
		t.Fatalf("forward skipped=%v err=%v", skipped, err)
	}
	parsed, attachments, err := a.parseMaildirMessage(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(parsed.BodyHTML, "cid:"+input.ContentID) || len(attachments) != 1 || attachments[0].ContentID != input.ContentID || !bytes.Contains(raw, []byte("multipart/related")) {
		t.Fatalf("forward lost inline image: html=%q attachments=%+v", parsed.BodyHTML, attachments)
	}
	data, err := attachments[0].contentBytes()
	if err != nil || !bytes.Equal(data, png) {
		t.Fatalf("forwarded image=%x err=%v", data, err)
	}
}
