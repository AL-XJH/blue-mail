package app

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 升级时 Maildir 尚未挂载，恢复后必须从库中配置的根目录修复同一封信。
// 第一次打开邮件会把 new 文件改名到 cur，再次启动也不能重建附件或重复计算大小。
func TestLane9LegacyReaderAfterMaildirReturns(t *testing.T) {
	a, box, inbox, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	cfg := *a.config()
	root := cfg.MaildirRoot
	cfg.MaildirRoot = t.TempDir()
	raw := []byte("Message-ID: <logo-mail@example.test>\nReply-To: Support\n <desk@example.test>\n" + inlineImageRawMail)
	msg, files, err := a.parseMaildirMessage(raw, mb.Address)
	if err != nil || len(files) != 1 {
		t.Fatalf("parse fixture: files=%d err=%v", len(files), err)
	}
	png, err := files[0].contentBytes()
	if err != nil {
		t.Fatal(err)
	}
	wantSize := int64(len(msg.BodyHTML) + len(msg.BodyText) + len(png))
	msg.RawPath = filepath.Join(base, "new", "legacy-logo")
	msg.MailboxID, msg.FolderID = box, inbox
	msg.BodyHTML, msg.ReplyTo, files[0].ContentID = "<p>旧正文</p><img>", "", ""
	id, err := a.insertMessage(ctx, msg, files)
	if err != nil {
		t.Fatal(err)
	}
	var att string
	if err := a.db.QueryRow("SELECT id FROM attachments WHERE message_id=?", id).Scan(&att); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO system_settings(key,value,updated_at) VALUES('maildirRoot',?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", root, messageTimestamp(a.now())); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", inlineImageMigrationMarker); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(c *Config) { c.MaildirRoot = cfg.MaildirRoot })
	if err := a.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE id=? AND reply_to='' AND reply_to_checked_path='' AND body_html=? AND NOT EXISTS (SELECT 1 FROM system_settings WHERE key=?)", id, msg.BodyHTML, inlineImageMigrationMarker).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("repair not deferred: pending=%d err=%v", pending, err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(msg.RawPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(msg.RawPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	for restart := 1; restart <= 2; restart++ {
		app := newTestAppWithConfig(t, cfg)
		stopTestWorkers(app)
		var marker string
		if err := app.db.QueryRow("SELECT value FROM system_settings WHERE key=?", inlineImageMigrationMarker).Scan(&marker); err != nil || marker == "" {
			t.Fatalf("restart %d: missing inline migration marker: %v", restart, err)
		}
		server, owner := testServerClient(t, app)
		api := &testClient{t: t, server: server, bearer: createTestAPITokenWithScopes(t, owner, "legacy reader", []string{"messages:read"})}
		for _, view := range []string{"messages", "threads"} {
			path := "/api/mail/" + view + "?mailboxId=" + box + "&q=" + url.QueryEscape("reply-to:desk@example.test has:inline-image -has:file")
			page := getMailMessagePage(t, owner, path)
			assertMailMessageIDs(t, page.Items, []string{id})
			if page.Items[0].IsRead != (restart == 2) {
				t.Fatalf("restart %d %s: read=%t", restart, view, page.Items[0].IsRead)
			}
		}
		for _, surface := range []struct {
			client *testClient
			prefix string
		}{{api, "/api/open/v1"}, {owner, "/api/mail"}} {
			var detail MailMessage
			code := surface.client.do("GET", surface.prefix+"/messages/"+id, nil, &detail)
			if code != 200 || detail.ID != id || detail.ReplyTo != "Support <desk@example.test>" ||
				detail.SizeBytes != wantSize || !strings.Contains(detail.BodyHTML, `src="cid:logo@example.test"`) {
				t.Fatalf("restart %d %s: status=%d reply=%q size=%d want=%d html=%q", restart, surface.prefix, code, detail.ReplyTo, detail.SizeBytes, wantSize, detail.BodyHTML)
			}
			if len(detail.Attachments) != 1 || detail.Attachments[0].ID != att || detail.Attachments[0].ContentID != "logo@example.test" {
				t.Fatalf("restart %d %s: attachments=%+v", restart, surface.prefix, detail.Attachments)
			}
		}
		req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/open/v1/attachments/"+att+"?inline=1", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+api.bearer)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "inline") || !bytes.Equal(body, png) {
			t.Fatalf("restart %d inline logo: status=%d type=%q bytes=%d err=%v", restart, resp.StatusCode, resp.Header.Get("Content-Type"), len(body), err)
		}
		state, err := app.maildirMessageState(ctx, id)
		if err != nil || !state.IsRead || filepath.Base(filepath.Dir(state.RawPath)) != "cur" {
			t.Fatalf("restart %d: expected read message in cur, err=%v", restart, err)
		}
		if got, err := os.ReadFile(state.RawPath); err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("restart %d: original MIME changed or missing: %v", restart, err)
		}
		server.Close()
		if err := app.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
