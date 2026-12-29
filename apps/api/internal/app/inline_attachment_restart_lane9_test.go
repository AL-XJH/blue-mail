package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

// A failed body update leaves the attachment's Content-ID committed. On the
// next startup there are no new attachment matches, but the HTML still needs
// repair. The reader and both search views must agree after another restart.
func TestLane9InterruptedInlineImageMigrationAcrossRestarts(t *testing.T) {
	legacy, ctx, box := invariantFixture(t)
	stopTestWorkers(legacy)
	cfg := *legacy.config()
	id, stored, _ := insertInboxMessage(t, legacy, ctx, box, "<legacy-restart@example.test>", false)
	raw := []byte(inlineImageRawMail)
	if err := os.WriteFile(trackedRawPath(t, legacy, id), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, parts, err := legacy.parseMaildirMessage(raw, "")
	if err != nil || len(parts) != 1 {
		t.Fatalf("fixture: parts=%d err=%v", len(parts), err)
	}
	png, err := parts[0].contentBytes()
	if err != nil {
		t.Fatal(err)
	}
	parts[0].ContentID = ""
	if _, err := legacy.storeAttachmentBytesWithDB(ctx, legacy.db, id, parts[0], png); err != nil {
		t.Fatal(err)
	}
	const oldBody = `<p>旧版邮件</p><img alt="logo">`
	otherBytes := len(png) + len(stored.BodyText)
	if _, err := legacy.db.Exec("UPDATE messages SET body_html=?,size_bytes=?,has_attachments=1 WHERE id=?", oldBody, len(oldBody)+otherBytes, id); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.db.Exec("DELETE FROM system_settings WHERE key=?", inlineImageMigrationMarker); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.db.Exec("CREATE TRIGGER stop_inline_update BEFORE UPDATE OF body_html ON messages BEGIN SELECT RAISE(ABORT,'interrupt body repair'); END"); err != nil {
		t.Fatal(err)
	}
	if err := legacy.migrateInlineImageContentIDs(ctx); err == nil || !strings.Contains(err.Error(), "interrupt body repair") {
		t.Fatalf("expected an interrupted migration, got %v", err)
	}
	if _, err := legacy.db.Exec("DROP TRIGGER stop_inline_update"); err != nil {
		t.Fatal(err)
	}
	var markerCount int
	if err := legacy.db.QueryRow("SELECT COUNT(*) FROM system_settings WHERE key=?", inlineImageMigrationMarker).Scan(&markerCount); err != nil || markerCount != 0 {
		t.Fatalf("premature completion marker: count=%d err=%v", markerCount, err)
	}
	partial, err := legacy.messageByID(ctx, id, true)
	if err != nil {
		t.Fatal(err)
	}
	if partial.BodyHTML != oldBody || len(partial.Attachments) != 1 || partial.Attachments[0].ContentID != "logo@example.test" {
		t.Fatal("expected the image mapping to commit before the body repair")
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	restart := func() (string, string) {
		t.Helper()
		a, err := New(cfg, legacy.log)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := a.Close(); err != nil {
				t.Error(err)
			}
		}()
		stopTestWorkers(a)
		server, client := testServerClient(t, a)
		defer server.Close()
		var detail MailMessage
		if code := client.do("GET", "/api/mail/messages/"+id+"?markRead=0", nil, &detail); code != http.StatusOK {
			t.Fatalf("detail status=%d", code)
		}
		if detail.ID != id || detail.IsRead || len(detail.Attachments) != 1 || detail.Attachments[0] != partial.Attachments[0] {
			t.Fatal("migration changed attachment identity or read state")
		}
		if !strings.Contains(detail.BodyHTML, `src="cid:logo@example.test"`) || detail.SizeBytes != int64(len(detail.BodyHTML)+otherBytes) {
			t.Fatalf("inconsistent repaired body=%q size=%d", detail.BodyHTML, detail.SizeBytes)
		}
		var marker, updated string
		if err := a.db.QueryRow("SELECT value,updated_at FROM system_settings WHERE key=?", inlineImageMigrationMarker).Scan(&marker, &updated); err != nil || marker != "v1" || updated == "" {
			t.Fatalf("completion marker=%q err=%v", marker, err)
		}

		for _, endpoint := range []string{"messages", "threads"} {
			path := "/api/mail/" + endpoint + "?mailboxId=" + box + "&folder=Inbox&q="
			inline := getMailMessagePage(t, client, path+url.QueryEscape("has:inline-image -has:file"))
			assertMailMessageIDs(t, inline.Items, []string{id})
			files := getMailMessagePage(t, client, path+url.QueryEscape("has:file"))
			assertMailMessageIDs(t, files.Items, nil)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/mail/attachments/"+detail.Attachments[0].ID+"?inline=1", nil)
		req.AddCookie(client.cookie)
		w := httptest.NewRecorder()
		server.Config.Handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || !bytes.Equal(w.Body.Bytes(), png) {
			t.Fatalf("inline image status=%d bytes=%d", w.Code, w.Body.Len())
		}
		if w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Fatal("inline response lost its privacy or isolation headers")
		}
		return detail.BodyHTML, updated
	}
	repairedBody, completedAt := restart()
	body, updated := restart()
	if body != repairedBody || updated != completedAt {
		t.Fatal("completed migration ran again on restart")
	}
}
