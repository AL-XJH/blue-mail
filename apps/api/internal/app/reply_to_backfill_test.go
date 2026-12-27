package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReplyToBackfillStartupRetriesAndPreservesRows(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	_, mb := defaultAdminUserAndMailbox(t, a)
	folder, err := a.ensureFolder(t.Context(), mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	insert := func(name, raw, existing string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if raw != "" {
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
		}
		id, err := a.insertMessage(t.Context(), storedMessage{MailboxID: mb.ID, FolderID: folder, MessageUID: newID("uid"), MessageID: "<" + name + "@example.test>", From: "sender@example.test", To: []string{mb.Address}, Subject: name, BodyText: "body unchanged", RawPath: path, ReplyTo: existing, SentAt: time.Now(), ReceivedAt: time.Now()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	header := "From: sender@example.test\r\nReply-To: Support\r\n <support@example.test>\r\nSubject: old mail\r\n\r\n"
	var repaired []string
	// Cross the 100-row page boundary used by the startup migration.
	for i := 0; i < 105; i++ {
		repaired = append(repaired, insert(fmt.Sprintf("old-%03d", i), header+strings.Repeat("body", 32), ""))
	}
	missing := insert("missing", "", "")
	broken := insert("broken", "not a valid header\r\n\r\nbody", "")
	oversize := insert("oversize", "X-Large: "+strings.Repeat("x", replyToHeaderLimit)+"\r\nReply-To: late@example.test\r\n\r\n", "")
	preserved := insert("preserved", header, "chosen@example.test")
	none := insert("none", "From: sender@example.test\r\n\r\nbody", "")
	symlink := insert("symlink", "", "")
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte(header), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "symlink")); err != nil {
		t.Fatal(err)
	}
	outsideID := insert("outside-row", "", "")
	if _, err := a.db.Exec(`UPDATE messages SET raw_path=? WHERE id=?`, outside, outsideID); err != nil {
		t.Fatal(err)
	}
	if err := a.migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, id := range repaired {
		var reply, body string
		if err := a.db.QueryRow(`SELECT reply_to,body_text FROM messages WHERE id=?`, id).Scan(&reply, &body); err != nil {
			t.Fatal(err)
		}
		if reply != "Support <support@example.test>" || body != "body unchanged" {
			t.Fatalf("backfill reply=%q body=%q", reply, body)
		}
	}
	// 缺失/不可读/越界的文件仍可重试，不能写一次性标记；永久损坏或超限的头则要标记，
	// 否则每次启动都会重新读取同一批邮件。
	for _, id := range []string{missing, symlink, outsideID} {
		var reply, checkedPath string
		if err := a.db.QueryRow(`SELECT reply_to,reply_to_checked_path FROM messages WHERE id=?`, id).Scan(&reply, &checkedPath); err != nil {
			t.Fatal(err)
		}
		if reply != "" || checkedPath != "" {
			t.Fatalf("failed/unsafe raw marked complete: reply=%q checked=%q", reply, checkedPath)
		}
	}
	for _, tc := range []struct{ id, path string }{{broken, filepath.Join(root, "broken")}, {oversize, filepath.Join(root, "oversize")}} {
		var reply, checkedPath string
		if err := a.db.QueryRow(`SELECT reply_to,reply_to_checked_path FROM messages WHERE id=?`, tc.id).Scan(&reply, &checkedPath); err != nil {
			t.Fatal(err)
		}
		if reply != "" || checkedPath != tc.path {
			t.Fatalf("permanently broken header not marked: id=%s reply=%q checked=%q", tc.id, reply, checkedPath)
		}
	}
	var value string
	if err := a.db.QueryRow(`SELECT reply_to FROM messages WHERE id=?`, preserved).Scan(&value); err != nil || value != "chosen@example.test" {
		t.Fatalf("existing Reply-To changed: %q err=%v", value, err)
	}
	if err := a.db.QueryRow(`SELECT reply_to_checked_path FROM messages WHERE id=?`, none).Scan(&value); err != nil || value != filepath.Join(root, "none") {
		t.Fatalf("successful no-header read not remembered: checked=%q err=%v", value, err)
	}
	// Retry the previously unavailable file; no global completed flag may hide it.
	if err := os.WriteFile(filepath.Join(root, "missing"), []byte(header), 0600); err != nil {
		t.Fatal(err)
	}
	// A changed file for an already-checked path must not be parsed again.
	if err := os.WriteFile(filepath.Join(root, "none"), []byte(header), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := *a.config()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	b := newTestAppWithConfig(t, cfg)
	stopTestWorkers(b)
	for _, tc := range []struct{ id, want string }{{missing, "Support <support@example.test>"}, {none, ""}, {preserved, "chosen@example.test"}} {
		if err := b.db.QueryRow(`SELECT reply_to FROM messages WHERE id=?`, tc.id).Scan(&value); err != nil || value != tc.want {
			t.Fatalf("after restart reply=%q want=%q err=%v", value, tc.want, err)
		}
	}
	t.Log("105 historical Reply-To rows repaired; unreadable/unsafe deferred; malformed/oversized marked once; missing file repaired on actual restart; existing values and checked empty headers preserved")
}

type replyToCountReader struct {
	source io.Reader
	n      int
}

func (c *replyToCountReader) Read(p []byte) (int, error) {
	n, err := c.source.Read(p)
	c.n += n
	return n, err
}

// 启动迁移早于 loadPersistedSystemSettings；maildirRoot 也可能在后台改过。
// 只看 env 默认值会把真实邮件路径判成越界并整批跳过，修复永远不执行。
func TestStartupRepairUsesPersistedMaildirRoot(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	persisted := t.TempDir()
	// 模拟 env/默认值与会话里的库值不同：真实文件只在 persisted 下。
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO system_settings(key,value,updated_at) VALUES('maildirRoot',?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, persisted, now); err != nil {
		t.Fatalf("persist maildir root: %v", err)
	}
	_, mb := defaultAdminUserAndMailbox(t, a)
	folder, err := a.ensureFolder(t.Context(), mb.ID, "Inbox")
	if err != nil {
		t.Fatalf("ensure inbox: %v", err)
	}
	raw := filepath.Join(persisted, "persisted-reply-to")
	if err := os.WriteFile(raw, []byte("From: sender@example.test\r\nReply-To: Support\r\n <support@example.test>\r\nSubject: persisted\r\n\r\nbody"), 0600); err != nil {
		t.Fatalf("write raw: %v", err)
	}
	id, err := a.insertMessage(t.Context(), storedMessage{
		MailboxID: mb.ID, FolderID: folder, MessageUID: newID("uid"),
		MessageID: "<persisted-reply-to@example.test>", From: "sender@example.test",
		To: []string{mb.Address}, Subject: "persisted", BodyText: "body",
		RawPath: raw, SentAt: a.now(), ReceivedAt: a.now(),
	}, nil)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}

	if err := a.migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var reply string
	if err := a.db.QueryRow(`SELECT reply_to FROM messages WHERE id=?`, id).Scan(&reply); err != nil {
		t.Fatal(err)
	}
	if reply != "Support <support@example.test>" {
		t.Fatalf("reply_to=%q, want header from persisted maildir root", reply)
	}
}

func TestReplyToHeaderReadIsBounded(t *testing.T) {
	body := &replyToCountReader{source: strings.NewReader("Reply-To: support@example.test\r\n\r\n" + strings.Repeat("b", 1<<20))}
	header, err := readReplyToHeader(body)
	if err != nil || header.Get("Reply-To") != "support@example.test" || body.n > 4096 {
		t.Fatalf("body read beyond header buffer: bytes=%d header=%v err=%v", body.n, header, err)
	}
	large := &replyToCountReader{source: strings.NewReader("X-Large: " + strings.Repeat("x", replyToHeaderLimit*2))}
	if _, err := readReplyToHeader(large); err == nil {
		t.Fatal("oversized header accepted")
	}
	if large.n > replyToHeaderLimit+1 {
		t.Fatalf("unbounded header read: %d", large.n)
	}
	if _, err := readReplyToHeader(strings.NewReader("Reply-To: support@example.test\r\n")); err == nil {
		t.Fatal("unterminated header treated as complete")
	}
	if _, err := readReplyToHeader(strings.NewReader("From: sender@example.test\nReply-To: support@example.test\n\nbody")); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkReplyToBackfillCheckedMailbox(b *testing.B) {
	a, ctx, _ := benchSeed(b, 5000)
	stopTestWorkers(a)
	root := b.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	if _, err := a.db.Exec("UPDATE messages SET raw_path=?||id,reply_to_checked_path=?||id WHERE id LIKE 'bench-msg-%'", root+"/", root+"/"); err != nil {
		b.Fatal(err)
	}
	if err := a.backfillMessageReplyTo(ctx); err != nil {
		b.Fatal(err)
	}
	queries := countMailQueries(b, a)
	b.ReportAllocs()
	for b.Loop() {
		if err := a.backfillMessageReplyTo(ctx); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestReplyToBackfillIndexesChangedPaths(t *testing.T) {
	a, ctx, _ := benchSeed(t, 250)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	if _, err := a.db.Exec("UPDATE messages SET raw_path=?||id,reply_to_checked_path=?||id WHERE id LIKE 'bench-msg-%'", root+"/", root+"/"); err != nil {
		t.Fatal(err)
	}
	if err := a.backfillMessageReplyTo(ctx); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "moved")
	if err := os.WriteFile(path, []byte("Reply-To: new@example.test\r\n\r\nbody"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id='bench-msg-249'", path); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE messages"); err != nil {
		t.Fatal(err)
	}
	var id, parent, unused int
	var plan string
	if err := a.db.QueryRow("EXPLAIN QUERY PLAN "+pendingReplyToPage, "").Scan(&id, &parent, &unused, &plan); err != nil || !strings.Contains(plan, "idx_messages_pending_reply_to") {
		t.Fatalf("plan=%s err=%v", plan, err)
	}
	if err := a.backfillMessageReplyTo(ctx); err != nil {
		t.Fatal(err)
	}
	var reply string
	if err := a.db.QueryRow("SELECT reply_to FROM messages WHERE id='bench-msg-249'").Scan(&reply); err != nil || reply != "new@example.test" {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
}
