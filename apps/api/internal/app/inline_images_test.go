package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const inlineImageRawMail = `From: Sender <sender@example.test>
To: admin@blue-mail.local
Subject: inline logo
MIME-Version: 1.0
Content-Type: multipart/related; boundary="rel-boundary"

--rel-boundary
Content-Type: text/html; charset=utf-8

<html><body><p>Hello inline</p><img src="cid:logo@example.test" alt="logo"></body></html>
--rel-boundary
Content-Type: image/png
Content-Transfer-Encoding: base64
Content-ID: <logo@example.test>
Content-Disposition: inline

iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==
--rel-boundary--
`

func TestInlineImageAttachmentComparisonStaysUnderRoot(t *testing.T) {
	dir := t.TempDir()
	a := newTestAppWithConfigValue(Config{DataDir: dir})
	root := filepath.Join(dir, "attachments")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	want := []byte("image")
	for _, path := range []string{filepath.Join(root, "actual"), filepath.Join(dir, "outside")} {
		if err := os.WriteFile(path, want, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("actual", filepath.Join(root, "inside-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "outside"), filepath.Join(root, "outside-link")); err != nil {
		t.Fatal(err)
	}
	if same, err := a.attachmentFileMatchesBytes(filepath.Join(root, "inside-link"), want); err != nil || !same {
		t.Fatalf("in-root link: match=%v, error=%v", same, err)
	}
	if same, err := a.attachmentFileMatchesBytes(filepath.Join(root, "outside-link"), want); err == nil || same {
		t.Fatalf("escaping link: match=%v, error=%v", same, err)
	}
	if same, err := a.attachmentFileMatchesBytes(filepath.Join(root, "actual"), want[:len(want)-1]); err != nil || same {
		t.Fatalf("matching prefix: match=%v, error=%v", same, err)
	}
}

// 内嵌图（Content-ID）在入库消毒时被整条 <img> 删除，阅读器永远是碎图。
// 读取路径改由附件接口按 cid 映射，所以入库必须保留 cid: 引用。
func TestParseInlineImageKeepsCIDReference(t *testing.T) {
	a := newTestApp(t)
	msg, attachments, err := a.parseMaildirMessage([]byte(inlineImageRawMail), "admin@blue-mail.local")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg.BodyHTML, `src="cid:logo@example.test"`) {
		t.Fatalf("body html lost cid reference: %q", msg.BodyHTML)
	}
	if len(attachments) != 1 {
		t.Fatalf("attachments=%d, want 1 inline image", len(attachments))
	}
	if attachments[0].ContentID != "logo@example.test" {
		t.Fatalf("content id=%q, want logo@example.test", attachments[0].ContentID)
	}
}

// 阅读器把 cid 映射到附件下载地址时会带 ?inline=1：图片必须以 inline 下发，
// 非图片附件不能借这个参数变成可在本站直接渲染的页面。
func TestInlineAttachmentFlagOnlyServesImagesInline(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	messageID, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<inline-att@example.test>", true)
	dir := filepath.Join(a.config().DataDir, "attachments", messageID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	insertAttachment := func(name, contentType string, body []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		id := newID("att")
		if _, err := a.db.ExecContext(ctx, `INSERT INTO attachments (id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES (?,?,?,?,?,?,?)`,
			id, messageID, name, contentType, len(body), path, now); err != nil {
			t.Fatal(err)
		}
		return id
	}
	imageID := insertAttachment("logo.png", "image/png", []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	htmlID := insertAttachment("page.html", "text/html", []byte("<script>alert(1)</script>"))

	var ownerID string
	if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	user := &User{ID: ownerID}
	fetch := func(id string, inline bool) *httptest.ResponseRecorder {
		target := "/api/mail/attachments/" + id
		if inline {
			target += "?inline=1"
		}
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req = withChiParam(req, "id", id)
		req = req.WithContext(context.WithValue(req.Context(), userContextKey, user))
		rec := httptest.NewRecorder()
		a.handleAttachment(rec, req)
		return rec
	}

	rec := fetch(imageID, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("inline image status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "inline") {
		t.Fatalf("inline image Content-Disposition=%q, want inline", got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got == "" {
		t.Fatalf("inline image response has no CSP header")
	}
	if got := rec.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("inline image Content-Type=%q", got)
	}

	rec = fetch(htmlID, true)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("html attachment inline status=%d, want 404 (不能把附件当同源页面渲染)", rec.Code)
	}
	rec = fetch(htmlID, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("html attachment download status=%d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") {
		t.Fatalf("download Content-Disposition=%q, want attachment", got)
	}
}

var _ = time.Now

// ?inline=1 以前只看 DB 里发件人声明的 Content-Type：把 HTML/SVG 字节标成
// image/png 就能拿到 200 + inline 处置，只剩浏览器行为在挡。现在必须字节
// 真正符合声明格式才 inline 下发，否则按 404 处理（普通下载不受影响）。
func TestInlineAttachmentRejectsSpoofedImageBytes(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	messageID, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<inline-spoof@example.test>", true)
	dir := filepath.Join(a.config().DataDir, "attachments", messageID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	insertAttachment := func(name, contentType string, body []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		id := newID("att")
		if _, err := a.db.ExecContext(ctx, `INSERT INTO attachments (id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES (?,?,?,?,?,?,?)`,
			id, messageID, name, contentType, len(body), path, now); err != nil {
			t.Fatal(err)
		}
		return id
	}
	htmlAsPNG := insertAttachment("fake.png", "image/png", []byte("<!doctype html><script>alert(1)</script>"))
	svgAsGIF := insertAttachment("fake.gif", "image/gif", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`))
	// 发件方把真实 JPEG 标成 image/png：字节是真图片，仍应 inline 显示，
	// 只是响应类型按字节识别成 image/jpeg。
	mislabeledJPEG := insertAttachment("photo.png", "image/png", []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F'})

	var ownerID string
	if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	user := &User{ID: ownerID}
	fetch := func(id string, inline bool) *httptest.ResponseRecorder {
		target := "/api/mail/attachments/" + id
		if inline {
			target += "?inline=1"
		}
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req = withChiParam(req, "id", id)
		req = req.WithContext(context.WithValue(req.Context(), userContextKey, user))
		rec := httptest.NewRecorder()
		a.handleAttachment(rec, req)
		return rec
	}
	for _, id := range []string{htmlAsPNG, svgAsGIF} {
		if rec := fetch(id, true); rec.Code != http.StatusNotFound {
			t.Fatalf("spoofed image inline status=%d body=%s, want 404", rec.Code, rec.Body.String())
		}
		rec := fetch(id, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("normal download status=%d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") {
			t.Fatalf("download Content-Disposition=%q, want attachment", got)
		}
	}
	rec := fetch(mislabeledJPEG, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("mislabeled real JPEG inline status=%d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Fatalf("mislabeled JPEG served as %q, want image/jpeg (type must follow the bytes)", got)
	}
}

// 历史邮件：旧消毒器已经把 cid 引用删掉、attachments 也没有 content_id。
// 启动迁移必须能从 raw MIME 把两者补回来，否则老邮件永远是碎图。
func TestInlineImageMigrationRepairsLegacyRows(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	stopTestWorkers(a)
	messageID, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<legacy-inline@example.test>", true)
	var rawPath string
	if err := a.db.QueryRowContext(ctx, `SELECT raw_path FROM messages WHERE id=?`, messageID).Scan(&rawPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rawPath, []byte(inlineImageRawMail), 0o644); err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.config().DataDir, "attachments", messageID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	storagePath := filepath.Join(dir, "legacy-inline.bin")
	if err := os.WriteFile(storagePath, decoded, 0o644); err != nil {
		t.Fatal(err)
	}
	attID := newID("att")
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
		VALUES(?,?,?,?,?,?,?)`, attID, messageID, "attachment.bin", "image/png", len(decoded), storagePath, now); err != nil {
		t.Fatal(err)
	}
	const legacyBody = `<html><body><p>旧正文</p><img alt="logo"><img alt="missing"></body></html>`
	const otherBytes = 127
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET body_html=?,size_bytes=?,has_attachments=1 WHERE id=?`,
		legacyBody, len(legacyBody)+otherBytes, messageID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, inlineImageMigrationMarker); err != nil {
		t.Fatal(err)
	}

	if err := a.migrateInlineImageContentIDs(ctx); err != nil {
		t.Fatal(err)
	}

	var body, contentID string
	var size int
	if err := a.db.QueryRowContext(ctx, `SELECT body_html,size_bytes FROM messages WHERE id=?`, messageID).Scan(&body, &size); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `src="cid:logo@example.test"`) {
		t.Fatalf("migration did not restore cid reference: %q", body)
	}
	if want := len(body) + otherBytes; size != want {
		t.Fatalf("size_bytes=%d, want %d", size, want)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(content_id,'') FROM attachments WHERE id=?`, attID).Scan(&contentID); err != nil {
		t.Fatal(err)
	}
	if contentID != "logo@example.test" {
		t.Fatalf("content_id=%q, want logo@example.test", contentID)
	}
	var marker string
	if err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, inlineImageMigrationMarker).Scan(&marker); err != nil || marker != "v1" {
		t.Fatalf("marker=%q err=%v", marker, err)
	}
	// 第二次执行应直接返回，不重复改写。
	if err := a.migrateInlineImageContentIDs(ctx); err != nil {
		t.Fatal(err)
	}
}

// 详情接口要把 contentId 带出去，阅读器才能建立 cid→附件 URL 的映射。
func TestMessageDetailExposesAttachmentContentID(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	messageID, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<detail-inline@example.test>", true)
	dir := filepath.Join(a.config().DataDir, "attachments", messageID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "logo.bin")
	if err := os.WriteFile(path, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,content_id,created_at)
		VALUES(?,?,?,?,?,?,?,?)`, newID("att"), messageID, "logo.bin", "image/png", 3, path, "logo@example.test", a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	detail, err := a.messageByID(ctx, messageID, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Attachments) != 1 || detail.Attachments[0].ContentID != "logo@example.test" {
		t.Fatalf("attachments=%+v, want one with content id", detail.Attachments)
	}
}

// 单个 raw 文件永久缺失（清理、部分恢复）不是「挂载未就绪」：迁移应记录
// 跳过并照常写 marker，否则每次启动都会全量重查、重读所有候选。
func TestInlineImageMigrationSkipsPermanentlyMissingRaw(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	messageID, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<deferred-inline@example.test>", true)
	var rawPath string
	if err := a.db.QueryRowContext(ctx, `SELECT raw_path FROM messages WHERE id=?`, messageID).Scan(&rawPath); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET has_attachments=1,body_html='<html><body><img alt="logo"></body></html>' WHERE id=?`, messageID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(rawPath); err != nil {
		t.Fatalf("remove raw: %v", err)
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, inlineImageMigrationMarker); err != nil {
		t.Fatal(err)
	}

	if err := a.migrateInlineImageContentIDs(ctx); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	var marker string
	if err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, inlineImageMigrationMarker).Scan(&marker); err != nil || marker != "v1" {
		t.Fatalf("marker=%q err=%v", marker, err)
	}
}

// 没有附件行可映射时不能把带 cid: 的正文写进去：阅读器查不到映射会保留 src，
// 正文就永久悬空成碎图，而 marker 写过后不会再重试。
func TestInlineImageMigrationKeepsBodyWhenNoAttachmentRows(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	messageID, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<unmatched-inline@example.test>", true)
	var rawPath string
	if err := a.db.QueryRowContext(ctx, `SELECT raw_path FROM messages WHERE id=?`, messageID).Scan(&rawPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rawPath, []byte(inlineImageRawMail), 0o644); err != nil {
		t.Fatal(err)
	}
	const legacyBody = `<html><body><p>Hello inline</p><img alt="logo"></body></html>`
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET has_attachments=1,body_html=? WHERE id=?`, legacyBody, messageID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, inlineImageMigrationMarker); err != nil {
		t.Fatal(err)
	}

	if err := a.migrateInlineImageContentIDs(ctx); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := a.db.QueryRowContext(ctx, `SELECT body_html FROM messages WHERE id=?`, messageID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if body != legacyBody {
		t.Fatalf("body_html=%q, want unchanged legacy body without dangling cid", body)
	}
}

func TestInlineImageMigrationAttachmentReads(t *testing.T) {
	const legacy = "<p>legacy</p>"
	const cid = "logo@example.test"
	const image = `<img src="cid:logo@example.test" alt="logo">`
	// The related root identifies the HTML itself. The image part may have
	// lost its CID even when the database still holds a valid mapping.
	root := strings.Replace(inlineImageRawMail, "Content-ID: <"+cid+">\n", "", 1)
	root = strings.Replace(root, "Content-Type: text/html", "Content-ID: <root@example.test>\nContent-Type: text/html", 1)
	for _, tc := range []struct {
		name, raw, storedCID, wantCID string
		messages, reads               int
		restoreBody                   bool
	}{
		{"rootOnly", strings.Replace(root, image, "cid:logo@example.test", 1), "", "", 10, 2, false},
		{"storedMapping", root, cid, cid, 1, 3, true},
		{"missingMapping", root, "", "", 1, 3, false},
		{"attachmentOnly", strings.Replace(inlineImageRawMail, image, "", 1), "", cid, 1, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ctx, mailbox := invariantFixture(t)
			stopTestWorkers(a)
			_, parts, err := a.parseMaildirMessage([]byte(tc.raw), "")
			if err != nil || len(parts) != 1 {
				t.Fatalf("MIME fixture: parts=%d err=%v", len(parts), err)
			}
			parts[0].ContentID = tc.storedCID
			var ids []string
			for range tc.messages {
				id, _, _ := insertInboxMessage(t, a, ctx, mailbox, "<"+newID("cid")+"@example.test>", true)
				ids = append(ids, id)
				if err := os.WriteFile(trackedRawPath(t, a, id), []byte(tc.raw), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := a.storeAttachmentWithDB(ctx, a.db, id, parts[0]); err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.ExecContext(ctx, "UPDATE messages SET has_attachments=1,body_html=? WHERE id=?", legacy, id); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.db.ExecContext(ctx, "DELETE FROM system_settings WHERE key=?", inlineImageMigrationMarker); err != nil {
				t.Fatal(err)
			}
			reads := countMailQueries(t, a)
			if err := a.migrateInlineImageContentIDs(ctx); err != nil {
				t.Fatal(err)
			}
			// Marker and candidate list, then only the required attachment reads.
			if got := reads.Load(); got != int64(tc.reads) {
				t.Errorf("%d messages: got %d reads, want %d", tc.messages, got, tc.reads)
			}
			for _, id := range ids {
				var body, mapping string
				if err := a.db.QueryRowContext(ctx, `SELECT m.body_html,a.content_id FROM messages m
					JOIN attachments a ON a.message_id=m.id WHERE m.id=?`, id).Scan(&body, &mapping); err != nil {
					t.Fatal(err)
				}
				if mapping != tc.wantCID || (tc.restoreBody && !strings.Contains(body, `src="cid:`+cid+`"`)) || (!tc.restoreBody && body != legacy) {
					t.Errorf("unexpected migration result: body=%q CID=%q", body, mapping)
				}
			}
			reads.Store(0)
			if err := a.migrateInlineImageContentIDs(ctx); err != nil || reads.Load() != 1 {
				t.Errorf("expected only marker read on replay, got %d reads, err=%v", reads.Load(), err)
			}
		})
	}
}

func TestInlineImageMigrationCompletesWithoutCandidates(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	for _, root := range []string{"", "   "} {
		a.updateConfig(func(c *Config) { c.MaildirRoot = root })
		if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, inlineImageMigrationMarker); err != nil {
			t.Fatal(err)
		}
		if err := a.migrateInlineImageContentIDs(ctx); err != nil {
			t.Fatalf("migration without candidates, root=%q: %v", root, err)
		}
		var marker string
		if err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, inlineImageMigrationMarker).Scan(&marker); err != nil || marker != "v1" {
			t.Fatalf("marker without candidates, root=%q: %q err=%v", root, marker, err)
		}
	}
}

func TestInlineImageMigrationDefersWhenMaildirRootUnavailable(t *testing.T) {
	const legacy = `<p>Legacy image</p><img alt="logo">`
	const cid = "logo@example.test"
	for _, state := range []string{"unconfigured", "whitespace", "missing", "regular-file", "replaced-during-migration"} {
		t.Run(state, func(t *testing.T) {
			a, ctx, mailboxID := invariantFixture(t)
			stopTestWorkers(a)
			id, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<deferred-root@example.test>", true)
			raw := []byte(inlineImageRawMail)
			if err := os.WriteFile(trackedRawPath(t, a, id), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			_, parts, err := a.parseMaildirMessage(raw, "")
			if err != nil || len(parts) != 1 || parts[0].ContentID != cid {
				t.Fatalf("unexpected MIME fixture, parts=%d err=%v", len(parts), err)
			}
			parts[0].ContentID = ""
			if _, err := a.storeAttachmentWithDB(ctx, a.db, id, parts[0]); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.ExecContext(ctx, `UPDATE messages SET has_attachments=1,body_html=? WHERE id=?`, legacy, id); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, inlineImageMigrationMarker); err != nil {
				t.Fatal(err)
			}

			root := a.config().MaildirRoot
			moved := filepath.Join(t.TempDir(), "offline")
			firstRun := a
			if state == "unconfigured" || state == "whitespace" {
				a.updateConfig(func(c *Config) {
					c.MaildirRoot = ""
					if state == "whitespace" {
						c.MaildirRoot = "   "
					}
				})
			} else if state == "replaced-during-migration" {
				// 原件已读取，正文事务即将开始。即使新挂载点也是目录，
				// 也不能让旧目录的修复结果阻止下一次启动重试。
				firstRun = interleaveBeforeTransaction(t, a, func() {
					if err := os.Rename(root, moved); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(root, 0o700); err != nil {
						t.Fatal(err)
					}
				})
				firstRun.policy = a.policy
			} else {
				if err := os.Rename(root, moved); err != nil {
					t.Fatal(err)
				}
				if state == "regular-file" {
					if err := os.WriteFile(root, nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			readImageState := func() (body, mapping string) {
				t.Helper()
				if err := a.db.QueryRowContext(ctx, `SELECT body_html,COALESCE(content_id,'') FROM messages m
					JOIN attachments a ON a.message_id=m.id WHERE m.id=?`, id).Scan(&body, &mapping); err != nil {
					t.Fatal(err)
				}
				return body, mapping
			}
			if err := firstRun.migrateInlineImageContentIDs(ctx); err != nil {
				t.Fatal(err)
			}
			var markerRows int
			if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM system_settings WHERE key=?`, inlineImageMigrationMarker).Scan(&markerRows); err != nil {
				t.Fatal(err)
			}
			if markerRows != 0 {
				t.Errorf("wrote %d completion markers with an unavailable Maildir root", markerRows)
			}
			if state != "replaced-during-migration" {
				if body, mapping := readImageState(); body != legacy || mapping != "" {
					t.Errorf("changed legacy message with an unavailable root: body=%q CID=%q", body, mapping)
				}
			}
			if state == "unconfigured" || state == "whitespace" {
				a.updateConfig(func(c *Config) { c.MaildirRoot = root })
			} else {
				if state != "missing" {
					if err := os.Remove(root); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Rename(moved, root); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.migrateInlineImageContentIDs(ctx); err != nil {
				t.Fatal(err)
			}
			if body, mapping := readImageState(); !strings.Contains(body, `src="cid:`+cid+`"`) || mapping != cid {
				t.Errorf("retry did not restore image: body=%q CID=%q", body, mapping)
			}
			var marker string
			if err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, inlineImageMigrationMarker).Scan(&marker); err != nil || marker != "v1" {
				t.Errorf("marker after retry=%q err=%v", marker, err)
			}
		})
	}
}

func BenchmarkInlineAttachmentComparison(b *testing.B) {
	dir := b.TempDir()
	a := newTestAppWithConfigValue(Config{DataDir: dir})
	root := filepath.Join(dir, "attachments")
	if err := os.Mkdir(root, 0700); err != nil {
		b.Fatal(err)
	}
	path := filepath.Join(root, "large.png")
	data := bytes.Repeat([]byte{0, 1, 2, 255}, 1<<20)
	if err := os.WriteFile(path, data, 0600); err != nil {
		b.Fatal(err)
	}
	for _, name := range []string{"equal", "different"} {
		b.Run(name, func(b *testing.B) {
			if name == "different" {
				data[0]++
				defer func() { data[0]-- }()
			}
			b.ReportAllocs()
			for b.Loop() {
				same, err := a.attachmentFileMatchesBytes(path, data)
				if err != nil || same != (name == "equal") {
					b.Fatalf("same=%v err=%v", same, err)
				}
			}
		})
	}
}

func TestInlineAttachmentComparisonBoundaries(t *testing.T) {
	dir := t.TempDir()
	a := newTestAppWithConfigValue(Config{DataDir: dir})
	path := filepath.Join(dir, "attachments", "cached")
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("X"), (64<<10)+1)
	for _, size := range []int{0, 1, 32 << 10, 64 << 10, len(data)} {
		if err := os.WriteFile(path, data[:size], 0600); err != nil {
			t.Fatal(err)
		}
		for _, want := range [][]byte{data[:size], data[:max(0, size-1)], data[:min(len(data), size+1)], append(bytes.Clone(data[:max(0, size-1)]), 'Y')} {
			if same, err := a.attachmentFileMatchesBytes(path, want); err != nil || same != bytes.Equal(data[:size], want) {
				t.Fatalf("file=%d want=%d same=%v err=%v", size, len(want), same, err)
			}
		}
	}
}

func TestInlineImageReferencesUseHTMLAttributes(t *testing.T) {
	body := `<p>cid:example</p><a href="cid:not-an-image">link</a><img alt="cid:decoy" src="CID:a&amp;b%40example.test"><img src='cid:second'>`
	refs := cidReferencesInHTML(body)
	if strings.Join(refs, "|") != "a&b%40example.test|second" {
		t.Fatalf("refs=%q", refs)
	}
	ids := map[string]struct{}{}
	addContentID(ids, "a&b@example.test")
	if !unresolvedCIDReferences(refs, ids) {
		t.Fatal("missing second reference")
	}
	addContentID(ids, "SECOND")
	if unresolvedCIDReferences(refs, ids) {
		t.Fatal("valid references failed to resolve")
	}
}

func TestInlineImageMigrationResumesWithIdenticalAttachmentBytes(t *testing.T) {
	a, ctx, mb := invariantFixture(t)
	stopTestWorkers(a)
	id, _, _ := insertInboxMessage(t, a, ctx, mb, "<inline-retry@example.test>", true)
	raw, _, ok := strings.Cut(inlineImageRawMail, "--rel-boundary--")
	if !ok {
		t.Fatal("missing MIME boundary")
	}
	partStart := strings.Index(raw, "--rel-boundary\nContent-Type: image/png")
	if partStart < 0 {
		t.Fatal("missing image part")
	}
	raw = strings.Replace(raw, `<img src="cid:logo@example.test" alt="logo">`, `<img src="cid:logo@example.test"><img src="cid:other@example.test">`, 1) + strings.Replace(raw[partStart:], "<logo@example.test>", "<other@example.test>", 1) + "--rel-boundary--\n"
	if err := os.WriteFile(trackedRawPath(t, a, id), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	_, parts, err := a.parseMaildirMessage([]byte(raw), "")
	if err != nil || len(parts) != 2 {
		t.Fatalf("parts=%d err=%v", len(parts), err)
	}
	var attachmentPaths [2]string
	for i, part := range parts {
		// One CID was persisted before the preceding run stopped.
		if i == 1 {
			part.ContentID = ""
		}
		path, err := a.storeAttachmentWithDB(ctx, a.db, id, part)
		if err != nil {
			t.Fatal(err)
		}
		attachmentPaths[i] = path
	}
	if _, err := a.db.Exec("UPDATE messages SET has_attachments=1,body_html='<p>legacy</p>' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", inlineImageMigrationMarker); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateInlineImageContentIDs(ctx); err != nil {
		t.Fatal(err)
	}
	type messageState struct {
		body, updatedAt string
		size            int64
	}
	readState := func() messageState {
		t.Helper()
		for i, want := range []string{"logo@example.test", "other@example.test"} {
			var cid string
			if err := a.db.QueryRowContext(ctx, "SELECT content_id FROM attachments WHERE storage_path=? AND message_id=?", attachmentPaths[i], id).Scan(&cid); err != nil || cid != want {
				t.Fatalf("attachment %d: CID=%q want %q err=%v", i, cid, want, err)
			}
		}
		var state messageState
		if err := a.db.QueryRowContext(ctx, "SELECT body_html,updated_at,size_bytes FROM messages WHERE id=?", id).Scan(&state.body, &state.updatedAt, &state.size); err != nil {
			t.Fatal(err)
		}
		return state
	}
	state := readState()
	if !strings.Contains(state.body, `src="cid:logo@example.test"`) || !strings.Contains(state.body, `src="cid:other@example.test"`) {
		t.Fatalf("missing restored image references: %q", state.body)
	}
	// Force a replay even though the migration marked this run complete.
	next := a.now().Add(time.Hour)
	a.setNow(func() time.Time { return next })
	if _, err := a.db.ExecContext(ctx, "DELETE FROM system_settings WHERE key=?", inlineImageMigrationMarker); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateInlineImageContentIDs(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readState(); got != state {
		t.Fatalf("replay changed message state: %+v, want %+v", got, state)
	}
}
