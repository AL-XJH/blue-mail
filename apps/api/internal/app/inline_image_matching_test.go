package app

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

// 迁移只能按 filename+size 找候选（旧库没有 content_id）。同名同大小的
// 两张内嵌图（邮件里两个 logo.png、表格 spacer）按行顺序分配会把
// Content-ID 张冠李戴：正文里的图串位，A 图显示成 B 图。必须比对字节。
func TestInlineImageMigrationMatchesAttachmentsByContent(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	id, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<dup-inline@example.test>", true)
	// size 相同的两份不同内容
	imgX := []byte("\x89PNG\r\n\x1a\nAAAA-image-one")
	imgY := []byte("\x89PNG\r\n\x1a\nBBBB-image-two")
	if len(imgX) != len(imgY) {
		t.Fatalf("test fixture sizes differ: %d vs %d", len(imgX), len(imgY))
	}
	dir := filepath.Join(a.config().DataDir, "attachments", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	pathX := filepath.Join(dir, "att_x.png")
	pathY := filepath.Join(dir, "att_y.png")
	if err := os.WriteFile(pathX, imgX, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathY, imgY, 0o600); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Format("2006-01-02T15:04:05Z07:00")
	// 先插 Y 再插 X：行顺序与 MIME 部件顺序相反，按顺序分配必然错配。
	for _, attachment := range []struct{ id, path string }{{"att_y", pathY}, {"att_x", pathX}} {
		if _, err := a.db.ExecContext(ctx, `INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,content_id,created_at)
			VALUES(?,?,?,?,?,?,?,?)`, attachment.id, id, "logo.png", "image/png", len(imgX), attachment.path, "", now); err != nil {
			t.Fatal(err)
		}
	}

	raw := "From: Sender <sender@example.test>\r\nTo: admin@blue-mail.local\r\nSubject: dup inline\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/related; boundary=\"rel-dup\"\r\n\r\n" +
		"--rel-dup\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" +
		`<html><body><p>two</p><img src="cid:img-x@example.test"><img src="cid:img-y@example.test"></body></html>` + "\r\n" +
		"--rel-dup\r\nContent-Type: image/png; name=\"logo.png\"\r\nContent-Transfer-Encoding: base64\r\nContent-ID: <img-x@example.test>\r\nContent-Disposition: inline; filename=\"logo.png\"\r\n\r\n" +
		base64.StdEncoding.EncodeToString(imgX) + "\r\n" +
		"--rel-dup\r\nContent-Type: image/png; name=\"logo.png\"\r\nContent-Transfer-Encoding: base64\r\nContent-ID: <img-y@example.test>\r\nContent-Disposition: inline; filename=\"logo.png\"\r\n\r\n" +
		base64.StdEncoding.EncodeToString(imgY) + "\r\n--rel-dup--\r\n"
	rawPath := filepath.Join(a.config().MaildirRoot, "dup-inline.eml")
	if err := os.WriteFile(rawPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?, has_attachments=1, body_html='<p>two</p>' WHERE id=?`, rawPath, id); err != nil {
		t.Fatal(err)
	}

	if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, inlineImageMigrationMarker); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateInlineImageContentIDs(ctx); err != nil {
		t.Fatalf("migration: %v", err)
	}

	want := map[string]string{"att_x": "img-x@example.test", "att_y": "img-y@example.test"}
	for attachmentID, wantContentID := range want {
		var got string
		if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(content_id,'') FROM attachments WHERE id=?`, attachmentID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != wantContentID {
			t.Fatalf("%s content_id=%q, want %q (same filename+size must be matched by bytes, not row order)", attachmentID, got, wantContentID)
		}
	}
}
