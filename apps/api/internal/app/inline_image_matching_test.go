package app

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInlineImageMigrationMatchesMIMEType(t *testing.T) {
	const cid = "logo@example.test"
	const legacy = "<p>legacy</p>"
	for _, tc := range []struct {
		name, otherType, priorCID string
		havePNG                   bool
	}{
		{"downloadOnly", "application/octet-stream", "", false},
		{"differentImageFormat", "image/jpeg", "", false},
		{"downloadAndPNG", "application/octet-stream", "", true},
		{"resumeWithDownloadCID", "application/octet-stream", cid, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ctx, mailbox := invariantFixture(t)
			stopTestWorkers(a)
			id, _, _ := insertInboxMessage(t, a, ctx, mailbox, "<matching@example.test>", true)
			raw := strings.Replace(inlineImageRawMail, "Content-Disposition: inline", "Content-Disposition: inline; filename=logo.png", 1)
			if err := os.WriteFile(trackedRawPath(t, a, id), []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			_, parts, err := a.parseMaildirMessage([]byte(raw), "")
			if err != nil || len(parts) != 1 || parts[0].ContentID != cid {
				t.Fatalf("unexpected MIME fixture, parts=%d err=%v", len(parts), err)
			}
			// Both rows contain the same bytes under the same filename. A prior
			// run may already have assigned the CID to the download.
			store := func(kind, contentID string) string {
				t.Helper()
				part := parts[0]
				part.ContentType, part.ContentID = kind, contentID
				path, err := a.storeAttachmentWithDB(ctx, a.db, id, part)
				if err != nil {
					t.Fatal(err)
				}
				return path
			}
			otherPath := store(tc.otherType, tc.priorCID)
			want := map[string]string{otherPath: tc.priorCID}
			if tc.havePNG {
				path := store("image/png", "")
				// Historical rows can retain case and MIME parameters.
				if _, err := a.db.ExecContext(ctx, `UPDATE attachments SET content_type='IMAGE/PNG; name="logo.png"' WHERE storage_path=?`, path); err != nil {
					t.Fatal(err)
				}
				want[path] = cid
			}
			if _, err := a.db.ExecContext(ctx, "UPDATE messages SET has_attachments=1, body_html=? WHERE id=?", legacy, id); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.ExecContext(ctx, "DELETE FROM system_settings WHERE key=?", inlineImageMigrationMarker); err != nil {
				t.Fatal(err)
			}
			if err := a.migrateInlineImageContentIDs(ctx); err != nil {
				t.Fatal(err)
			}
			for path, expected := range want {
				var kind, got string
				if err := a.db.QueryRowContext(ctx, "SELECT content_type, content_id FROM attachments WHERE storage_path=?", path).Scan(&kind, &got); err != nil {
					t.Fatal(err)
				}
				if got != expected {
					t.Errorf("%s CID=%q, want %q", kind, got, expected)
				}
			}
			var body string
			if err := a.db.QueryRowContext(ctx, "SELECT body_html FROM messages WHERE id=?", id).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if (tc.havePNG && !strings.Contains(body, "cid:"+cid)) || (!tc.havePNG && body != legacy) {
				t.Errorf("unexpected body with PNG=%t: %q", tc.havePNG, body)
			}
		})
	}
}

// 同名、同类型、同大小的内嵌图仍需比对字节，避免按行顺序分配时图片串位。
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
