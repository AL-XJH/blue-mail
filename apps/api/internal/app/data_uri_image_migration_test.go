package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDataURIMigrationRawIsConfinedAndBounded(t *testing.T) {
	a := newTestApp(t)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })

	outside := filepath.Join(t.TempDir(), "outside.eml")
	if err := os.WriteFile(outside, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.readDataURIMigrationRaw(outside); !errors.Is(err, errMaildirPathOutsideRoot) {
		t.Fatalf("outside path error = %v, want root confinement error", err)
	}

	maildir := filepath.Join(root, "example.test", "user", "Maildir", "cur")
	if err := os.MkdirAll(maildir, 0o755); err != nil {
		t.Fatal(err)
	}
	oversized := filepath.Join(maildir, "oversized")
	f, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxMaildirRawMessageBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.readDataURIMigrationRaw(oversized); !errors.Is(err, errMaildirRawMessageTooLarge) {
		t.Fatalf("oversized path error = %v, want raw message size error", err)
	}

	link := filepath.Join(maildir, "outside-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := a.readDataURIMigrationRaw(link); !errors.Is(err, errMaildirPathOutsideRoot) {
		t.Fatalf("symlink path error = %v, want root confinement error", err)
	}
}

func TestDataURIMigrationRetriesEncodedHTMLAfterRootReturns(t *testing.T) {
	a, ctx, mb := invariantFixture(t)
	stopTestWorkers(a)
	id, _, _ := insertInboxMessage(t, a, ctx, mb, "<uri@example.test>", true)
	const src = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
	raw, err := BuildMIME(MIMEMessage{From: "sender@example.test", MessageID: "<uri@example.test>", HTML: `<p>图片</p><img src="` + src + `"><script>bad()</script>`, Date: a.now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trackedRawPath(t, a, id), raw, 0600); err != nil {
		t.Fatal(err)
	}
	const old = "<p>图片</p><img>"
	if _, err := a.db.Exec("UPDATE messages SET body_html=?,size_bytes=? WHERE id=?", old, len(old)+17, id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", dataURIImageBodiesRebuilt); err != nil {
		t.Fatal(err)
	}
	root := a.config().MaildirRoot
	a.updateConfig(func(c *Config) { c.MaildirRoot = filepath.Join(root, "missing") })
	if err := a.rebuildDataURIImageBodies(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM system_settings WHERE key=?", dataURIImageBodiesRebuilt).Scan(&n); err != nil || n != 0 {
		t.Fatalf("premature completion: %d err=%v", n, err)
	}
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	if err := a.rebuildDataURIImageBodies(ctx); err != nil {
		t.Fatal(err)
	}
	var html string
	if err := a.db.QueryRow("SELECT body_html,size_bytes FROM messages WHERE id=?", id).Scan(&html, &n); err != nil || !strings.Contains(html, src) || strings.Contains(html, "script") || n != len(html)+17 {
		t.Fatalf("html=%q size=%d err=%v", html, n, err)
	}
}
