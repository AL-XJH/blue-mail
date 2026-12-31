package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMaildirIncrementalScanSkipsUnchangedDirectories(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	ctx := context.Background()
	writeIncrementalMaildirMessage(t, dir, "first", "<incremental-first@example.test>")

	first, err := a.syncMaildirOnceDetailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first.Imported != 1 || first.FilesScanned != 1 || first.DirectoriesScanned == 0 {
		t.Fatalf("first counts=%+v, want one imported and scanned file", first)
	}

	second, err := a.syncMaildirOnceDetailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second.DirectoriesChecked == 0 || second.DirectoriesScanned != 0 || second.FilesScanned != 0 {
		t.Fatalf("unchanged counts=%+v, want directory checks without scans", second)
	}
	var messages int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id=?`, mb.ID).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if messages != 1 {
		t.Fatalf("messages=%d, want 1", messages)
	}
}

func TestMaildirIncrementalScanDetectsChangeAndDeletion(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	ctx := context.Background()
	firstPath := writeIncrementalMaildirMessage(t, dir, "first", "<incremental-delete@example.test>")
	if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
		t.Fatal(err)
	}

	secondPath := writeIncrementalMaildirMessage(t, dir, "second", "<incremental-second@example.test>")
	forceDirectoryChange(t, dir)
	changed, err := a.syncMaildirOnceDetailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Imported != 1 || changed.FilesScanned != 2 || changed.DirectoriesScanned == 0 {
		t.Fatalf("changed counts=%+v, want one import from changed directory", changed)
	}

	if err := os.Remove(firstPath); err != nil {
		t.Fatal(err)
	}
	forceDirectoryChange(t, dir)
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET updated_at=? WHERE mailbox_id=? AND message_id=?`, a.now().UTC().Add(-10*time.Minute).Format(time.RFC3339Nano), mb.ID, "<incremental-delete@example.test>"); err != nil {
		t.Fatal(err)
	}
	deleted, err := a.syncMaildirOnceDetailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if deleted.Cleaned != 1 || deleted.FilesScanned != 1 {
		t.Fatalf("deleted counts=%+v, want one cleanup and remaining file scan", deleted)
	}
	if _, err := os.Stat(secondPath); err != nil {
		t.Fatalf("remaining maildir file: %v", err)
	}
}

func TestMaildirIncrementalScanPerformsPeriodicFullScan(t *testing.T) {
	a, _, dir := prepareIncrementalMaildirTest(t)
	ctx := context.Background()
	writeIncrementalMaildirMessage(t, dir, "first", "<incremental-full-first@example.test>")
	if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
		t.Fatal(err)
	}

	secondPath := writeIncrementalMaildirMessage(t, dir, "second", "<incremental-full-second@example.test>")
	signature, err := statMaildirDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a mount that reports an unchanged directory signature.
	a.maildirDirs[filepath.Clean(dir)] = signature
	for a.maildirRuns < maildirFullScanEvery-1 {
		counts, err := a.syncMaildirOnceDetailed(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if counts.FilesScanned != 0 {
			t.Fatalf("pre-reconciliation counts=%+v, want no file scan", counts)
		}
	}
	full, err := a.syncMaildirOnceDetailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if full.Imported != 1 || full.FilesScanned != 2 || full.DirectoriesScanned != full.DirectoriesChecked {
		t.Fatalf("full reconciliation counts=%+v", full)
	}
	if _, err := os.Stat(secondPath); err != nil {
		t.Fatalf("second maildir file: %v", err)
	}
}

func TestTrackedMaildirSyncPublishesOnlyWhenMessagesChange(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	var ownerID string
	if err := a.db.QueryRow(`SELECT user_id FROM mailboxes WHERE id=?`, mb.ID).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	events, unsubscribe := a.subscribeSyncEvents(ownerID)
	defer unsubscribe()
	writeIncrementalMaildirMessage(t, dir, "first", "<incremental-event@example.test>")

	counts, err := a.syncMaildirOnceTracked(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Imported != 1 {
		t.Fatalf("counts=%+v, want one imported message", counts)
	}
	select {
	case <-events:
	default:
		t.Fatal("maildir import did not publish a sync event")
	}

	if _, err := a.syncMaildirOnceTracked(context.Background(), time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
		t.Fatal("unchanged maildir scan published a sync event")
	default:
	}
}

func prepareIncrementalMaildirTest(t *testing.T) (*App, *Mailbox, string) {
	t.Helper()
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	dir := filepath.Join(a.config().MaildirRoot, "blue-mail.local", "admin", "Maildir", "new")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return a, mb, dir
}

func writeIncrementalMaildirMessage(t *testing.T, dir, name, messageID string) string {
	t.Helper()
	raw := strings.Join([]string{
		"From: sender@example.test",
		"To: admin@blue-mail.local",
		"Subject: " + name,
		"Message-Id: " + messageID,
		"Date: Sat, 13 Jun 2026 13:00:00 +0000",
		"Content-Type: text/plain; charset=utf-8",
		"",
		name + " body",
	}, "\r\n")
	path := filepath.Join(dir, name+".eml")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// maildirDirChangeBase is far enough in the past that no real file operation can
// produce one of the timestamps forceDirectoryChange hands out.
var (
	maildirDirChangeBase = time.Now().Add(-24 * time.Hour)
	maildirDirChangeStep atomic.Int64
)

// forceDirectoryChange gives the directory an mtime that no earlier call produced.
//
// The incremental scan keys off the directory mtime (statMaildirDirectory) and records
// the value it saw. Deriving the new mtime from the current one is not enough: an
// intervening os.Remove resets the mtime to the real clock, so a fixed offset can land
// back on the value the previous scan already recorded — the scan then treats the
// directory as unchanged and skips the deletion the test just made. Stepping a shared
// counter instead makes every call produce a distinct signature.
func forceDirectoryChange(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	changed := maildirDirChangeBase.Add(time.Duration(maildirDirChangeStep.Add(1)) * time.Second)
	if err := os.Chtimes(dir, changed, changed); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkMaildirCleanup(b *testing.B) {
	a, ctx, mb := benchSeed(b, 2000)
	stopTestWorkers(a)
	root := b.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	cur, fresh := filepath.Join(root, "cur"), filepath.Join(root, "new")
	seen := make(map[string]struct{})
	for _, dir := range []string{cur, fresh} {
		if err := os.Mkdir(dir, 0700); err != nil {
			b.Fatal(err)
		}
	}
	for i := range 2000 {
		path := filepath.Join(cur, fmt.Sprintf("bench-msg-%d", i))
		if err := os.WriteFile(path, nil, 0600); err != nil {
			b.Fatal(err)
		}
		seen[path] = struct{}{}
	}
	if _, err := a.db.Exec(`UPDATE messages SET raw_path=?||id, updated_at='2000-01-01' WHERE mailbox_id=? AND id LIKE 'bench-msg-%'`, cur+string(filepath.Separator), mb); err != nil {
		b.Fatal(err)
	}
	scanned := map[string]string{fresh: mb}
	for _, full := range []bool{false, true} {
		b.Run(fmt.Sprintf("full=%t", full), func(b *testing.B) {
			var observed map[string]struct{}
			if full {
				observed = seen
			}
			b.ReportAllocs()
			for b.Loop() {
				if n, _, err := a.cleanupMissingMaildirMessages(ctx, observed, scanned, nil, full, nil); err != nil || n != 0 {
					b.Fatalf("deleted=%d err=%v", n, err)
				}
			}
		})
	}
}

func TestMaildirCleanupScopesIncrementalPaths(t *testing.T) {
	a, ctx, mb := benchSeed(t, 6)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	scanned := map[string]string{}
	seen := map[string]struct{}{}
	blocked := map[string]struct{}{}
	for i, name := range []string{"cur_%", "new", "cur_%2", "wrong", "seen", "blocked"} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "邮件:2,S")
		if _, err := a.db.Exec(`UPDATE messages SET raw_path=?,updated_at='2000-01-01' WHERE id=?`, path, fmt.Sprintf("bench-msg-%d", i)); err != nil {
			t.Fatal(err)
		}
		scanned[dir] = mb
		switch name {
		case "cur_%2":
			delete(scanned, dir)
		case "wrong":
			scanned[dir] = "other"
		case "seen":
			seen[path] = struct{}{}
		case "blocked":
			blocked[dir] = struct{}{}
		}
	}
	if n, _, err := a.cleanupMissingMaildirMessages(ctx, seen, scanned, blocked, false, nil); err != nil || n != 2 {
		t.Fatalf("deleted=%d err=%v", n, err)
	}
	var protected int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id IN ('bench-msg-2','bench-msg-3','bench-msg-4','bench-msg-5')`).Scan(&protected); err != nil || protected != 4 {
		t.Fatalf("protected=%d err=%v", protected, err)
	}
}

func seedIdleMaildir(tb testing.TB, n int) (*App, *atomic.Int64) {
	a, ctx, mb := benchSeed(tb, 0)
	stopTestWorkers(a)
	root := tb.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	for i := range n {
		if _, err := a.ensureFolder(ctx, mb, fmt.Sprintf("Custom-%d", i)); err != nil {
			tb.Fatal(err)
		}
	}
	queries := countMailQueries(tb, a)
	for range 2 {
		if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
			tb.Fatal(err)
		}
	}
	queries.Store(0)
	return a, queries
}

func BenchmarkMaildirUnchangedFolders(b *testing.B) {
	a, queries := seedIdleMaildir(b, 100)
	b.ReportAllocs()
	for b.Loop() {
		a.maildirRuns = 1
		if counts, err := a.syncMaildirOnceDetailed(b.Context()); err != nil || counts.DirectoriesScanned != 0 || counts.DirectoriesChecked < 200 {
			b.Fatalf("counts=%+v err=%v", counts, err)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestMaildirUnchangedFoldersBatchChecks(t *testing.T) {
	a, queries := seedIdleMaildir(t, 150)
	counts, err := a.syncMaildirOnceDetailed(t.Context())
	if err != nil || counts.DirectoriesScanned != 0 || counts.DirectoriesChecked < 300 || queries.Load() > 10 {
		t.Fatalf("counts=%+v queries=%d err=%v", counts, queries.Load(), err)
	}
}

func TestMaildirUnchangedSignatureChecksBothDirectories(t *testing.T) {
	a, mb, fresh := prepareIncrementalMaildirTest(t)
	cur := filepath.Join(filepath.Dir(fresh), "cur")
	if err := os.MkdirAll(cur, 0700); err != nil {
		t.Fatal(err)
	}
	paths := []string{writeIncrementalMaildirMessage(t, fresh, "fresh", "<fresh@example.test>"), writeIncrementalMaildirMessage(t, cur, "old:2,S", "<old@example.test>")}
	if counts, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || counts.Imported != 2 {
		t.Fatalf("counts=%+v err=%v", counts, err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET updated_at='2000-01-01' WHERE mailbox_id=?`, mb.ID); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Dir(path)
		sig, err := statMaildirDirectory(dir)
		if err != nil {
			t.Fatal(err)
		}
		a.maildirDirs[dir] = sig
	}
	if counts, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || counts.DirectoriesScanned != 2 || counts.Cleaned != 2 {
		t.Fatalf("counts=%+v err=%v", counts, err)
	}
}

func seedScanMailboxes(tb testing.TB, n int) (*App, string, []maildirMailbox, *atomic.Int64) {
	tb.Helper()
	a, ctx, owner := benchSeed(tb, 0)
	stopTestWorkers(a)
	root := tb.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Rollback()
	boxes := make([]maildirMailbox, 0, n+1)
	for i := range n {
		id := fmt.Sprintf("scan-%03d", i)
		addr := id + "@blue-mail.local"
		if _, err := tx.Exec("INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at) SELECT ?,user_id,domain_id,?,?,display_name,password_hash,created_at,updated_at FROM mailboxes WHERE id=?", id, id, addr, owner); err != nil {
			tb.Fatal(err)
		}
		if _, err := tx.Exec("INSERT INTO folders(id,mailbox_id,name,role,created_at) VALUES(?,?,'Inbox','inbox','')", "inbox-"+id, id); err != nil {
			tb.Fatal(err)
		}
		boxes = append(boxes, maildirMailbox{ID: id, Address: addr, LocalPart: id, Domain: "blue-mail.local"})
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	boxes = append(boxes, maildirMailbox{LocalPart: "__unregistered__", Domain: "blue-mail.local", Unregistered: true})
	return a, root, boxes, countMailQueries(tb, a)
}

func BenchmarkMaildirScanTargets(b *testing.B) {
	a, root, boxes, queries := seedScanMailboxes(b, 128)
	for b.Loop() {
		targets, _, err := a.maildirScanTargets(b.Context(), root, boxes)
		if err != nil || len(targets) != 2*len(boxes) {
			b.Fatalf("targets=%d err=%v", len(targets), err)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestMaildirScanTargetsBatchAcrossMailboxes(t *testing.T) {
	a, root, boxes, queries := seedScanMailboxes(t, 129)
	targets, _, err := a.maildirScanTargets(t.Context(), root, boxes)
	if err != nil || len(targets) != 2*len(boxes) || queries.Load() != 2 {
		t.Fatalf("targets=%d queries=%d err=%v", len(targets), queries.Load(), err)
	}
	for i, mb := range boxes {
		want := "inbox-" + mb.ID
		if mb.Unregistered {
			want = ""
		}
		for j, sub := range []string{"new", "cur"} {
			target := targets[i*2+j]
			if target.Mailbox != mb || target.Folder.ID != want || target.Directory != filepath.Join(root, mb.Domain, mb.LocalPart, "Maildir", sub) {
				t.Fatalf("mailbox %d sub=%s: %+v", i, sub, target)
			}
		}
	}
}

// 让增量范围跨过旧的 64 个文件夹阈值，并在范围外保留大量原文路径。
func seedMaildirPathScope(tb testing.TB, folders, outside int) (*App, []string) {
	tb.Helper()
	a, ctx, mb := benchSeed(tb, outside+folders)
	stopTestWorkers(a)
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Rollback()
	ids := make([]string, folders)
	for i := range ids {
		id := fmt.Sprintf("scan-folder-%03d", i)
		ids[i] = id
		if _, err := tx.Exec("INSERT INTO folders(id,mailbox_id,name,role,created_at) VALUES(?,?,?,'custom','')", id, mb, id); err != nil {
			tb.Fatal(err)
		}
		if _, err := tx.Exec("UPDATE messages SET folder_id=? WHERE id=?", id, fmt.Sprintf("bench-msg-%d", i)); err != nil {
			tb.Fatal(err)
		}
	}
	if _, err := tx.Exec("UPDATE messages SET raw_path='/maildir/'||folder_id||'/cur/'||id WHERE id LIKE 'bench-msg-%'"); err != nil {
		tb.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		tb.Fatal(err)
	}
	return a, ids
}

func BenchmarkMaildirScopedPaths(b *testing.B) {
	a, ids := seedMaildirPathScope(b, 96, 5000)
	queries := countMailQueries(b, a)
	var loaded int
	for b.Loop() {
		files, err := a.knownMaildirFilesInFolders(b.Context(), ids)
		if err != nil || len(files) < len(ids) {
			b.Fatalf("loaded %d paths: %v", len(files), err)
		}
		loaded = len(files)
	}
	b.ReportMetric(float64(loaded), "paths/op")
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestMaildirScopedPathsExcludeUnscannedFolders(t *testing.T) {
	a, ids := seedMaildirPathScope(t, 129, 3)
	queries := countMailQueries(t, a)
	for _, n := range []int{0, 1, 64, 65, 128, 129} {
		queries.Store(0)
		files, err := a.knownMaildirFilesInFolders(t.Context(), ids[:n])
		if err != nil || len(files) != n || queries.Load() != int64((n+127)/128) {
			t.Fatalf("requested=%d paths=%d queries=%d err=%v", n, len(files), queries.Load(), err)
		}
		for i, id := range ids[:n] {
			path := fmt.Sprintf("/maildir/%s/cur/bench-msg-%d", id, i)
			state, ok := files[path]
			if !ok || state.FolderID != id || state.MailboxID == "" || state.IsRead != (i%3 == 0) || state.IsStarred != (i%11 == 0) {
				t.Fatalf("path=%s state=%+v", path, state)
			}
		}
	}
}

func BenchmarkMaildirPathLookup(b *testing.B) {
	a, ctx, mb := benchSeed(b, 8000)
	stopTestWorkers(a)
	root := b.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	path := filepath.Join(root, "existing.eml")
	if err := os.WriteFile(path, []byte("From: sender@example.test\r\nMessage-ID: <bench-0@example.test>\r\nSubject: example\r\n\r\nhello"), 0600); err != nil {
		b.Fatal(err)
	}
	folder, err := a.ensureFolder(ctx, mb, "Inbox")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET raw_path=CASE WHEN id='bench-msg-0' THEN ? ELSE id END WHERE id LIKE 'bench-msg-%'", path); err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		b.Fatal(err)
	}
	queries := countMailQueries(b, a)
	b.Run("existing", func(b *testing.B) {
		queries.Store(0)
		for b.Loop() {
			inserted, _, err := a.syncMaildirFile(ctx, maildirMailbox{ID: mb}, maildirFolder{ID: folder, Name: "Inbox"}, path)
			if err != nil || inserted {
				b.Fatalf("inserted=%t err=%v", inserted, err)
			}
		}
		b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
	})
	b.Run("new", func(b *testing.B) {
		queries.Store(0)
		msg := storedMessage{FolderID: folder, RawPath: "new.eml", MessageID: "<missing@example.test>"}
		for b.Loop() {
			handled, err := a.syncExistingMaildirMessageState(ctx, maildirMailbox{ID: mb}, &msg, nil, nil)
			if err != nil || handled {
				b.Fatalf("handled=%t err=%v", handled, err)
			}
		}
		b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
	})
}

func TestMaildirPathHitSkipsDuplicateProbe(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	inbox, err := a.ensureFolder(t.Context(), mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	path := writeIncrementalMaildirMessage(t, dir, "existing", "<existing@example.test>")
	syncFile := func() bool {
		t.Helper()
		inserted, _, err := a.syncMaildirFile(t.Context(), maildirMailbox{ID: mb.ID, Address: mb.Address}, maildirFolder{ID: inbox, Name: "Inbox"}, path)
		if err != nil {
			t.Fatal(err)
		}
		return inserted
	}
	if !syncFile() {
		t.Fatal("first import skipped")
	}
	queries := countMailQueries(t, a)
	if syncFile() {
		t.Fatal("same file imported twice")
	}
	if n := queries.Load(); n != 1 {
		t.Fatalf("existing path used %d queries, want 1", n)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND raw_path=?", mb.ID, path).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows=%d err=%v", n, err)
	}
}

func TestMaildirIncrementalMoveToUnchangedCurKeepsMessage(t *testing.T) {
	a, mb, fresh := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	cur := filepath.Join(filepath.Dir(fresh), "cur")
	if err := os.MkdirAll(cur, 0700); err != nil {
		t.Fatal(err)
	}
	old := writeIncrementalMaildirMessage(t, fresh, "move", "<move@example.test>")
	if counts, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || counts.Imported != 1 {
		t.Fatalf("initial counts=%+v err=%v", counts, err)
	}
	var id string
	if err := a.db.QueryRow("SELECT id FROM messages WHERE mailbox_id=? AND raw_path=?", mb.ID, old).Scan(&id); err != nil {
		t.Fatal(err)
	}
	before, err := a.maildirMessageState(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET updated_at='2000-01-01' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(cur, filepath.Base(old)+maildirFlagSeparator()+"FS")
	if err := os.Rename(old, moved); err != nil {
		t.Fatal(err)
	}
	forceDirectoryChange(t, fresh)
	// 同一时钟刻度里的改名，目标目录仍命中缓存。源目录已确定变化。
	sig, err := statMaildirDirectory(cur)
	if err != nil {
		t.Fatal(err)
	}
	a.maildirDirs[cur] = sig
	if counts, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || counts.Cleaned != 0 || counts.Imported != 0 || counts.Updated != 1 {
		t.Fatalf("move counts=%+v err=%v", counts, err)
	}
	after, err := a.maildirMessageState(t.Context(), id)
	if err != nil || after.RawPath != moved || !after.IsRead || !after.IsStarred || after.IMAPUID != before.IMAPUID || after.IMAPModSeq <= before.IMAPModSeq {
		t.Fatalf("before=%+v after=%+v err=%v", before, after, err)
	}
	if counts, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || counts.DirectoriesScanned != 0 {
		t.Fatalf("idle counts=%+v err=%v", counts, err)
	}
}

func TestMaildirIncrementalMoveRetriesUnreadableMIMEBeforeCleanup(t *testing.T) {
	a, mb, fresh := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	ctx := t.Context()
	old := writeIncrementalMaildirMessage(t, fresh, "moving", "<moving@example.test>")
	gone := writeIncrementalMaildirMessage(t, fresh, "deleted", "<deleted@example.test>")
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Imported != 2 {
		t.Fatalf("initial %+v err=%v", counts, err)
	}
	var id string
	if err := a.db.QueryRow("SELECT id FROM messages WHERE raw_path=?", old).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET updated_at='2000-01-01' WHERE mailbox_id=?", mb.ID); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	cur := filepath.Join(filepath.Dir(fresh), "cur")
	if err := os.MkdirAll(cur, 0700); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(cur, filepath.Base(old)+maildirFlagSeparator()+"S")
	if err := os.Rename(old, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moved, []byte("malformed header"), 0600); err != nil {
		t.Fatal(err)
	}
	forceDirectoryChange(t, fresh)
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.FileErrors != 1 || counts.Cleaned != 1 {
		t.Fatalf("parse failure %+v err=%v", counts, err)
	}
	if got := trackedRawPath(t, a, id); got != old {
		t.Fatalf("old path=%q", got)
	}
	// 原地恢复内容不会改变目录签名。
	if err := os.WriteFile(moved, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Updated != 1 || counts.Imported != 0 || counts.Cleaned != 0 {
		t.Fatalf("retry %+v err=%v", counts, err)
	}
	if got := trackedRawPath(t, a, id); got != moved {
		t.Fatalf("adopted path=%q", got)
	}
}

func TestMaildirIncrementalMoveAcrossCachedFolders(t *testing.T) {
	a, mb, fresh := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	ctx := t.Context()
	base := filepath.Dir(fresh)
	archive, err := a.ensureFolder(ctx, mb.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(maildirFolderPath(base, "Archive"), "cur")
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	old := writeIncrementalMaildirMessage(t, fresh, "between-folders", "<between-folders@example.test>")
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Imported != 1 {
		t.Fatalf("initial %+v err=%v", counts, err)
	}
	var id string
	if err := a.db.QueryRow("UPDATE messages SET updated_at='2000-01-01' WHERE raw_path=? RETURNING id", old).Scan(&id); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(dest, filepath.Base(old)+maildirFlagSeparator()+"S")
	if err := os.Rename(old, moved); err != nil {
		t.Fatal(err)
	}
	// 两个源目录均需扫描；目标目录的签名碰巧没变。
	forceDirectoryChange(t, fresh)
	delete(a.maildirDirs, filepath.Join(base, "cur"))
	sig, err := statMaildirDirectory(dest)
	if err != nil {
		t.Fatal(err)
	}
	a.maildirDirs[dest] = sig
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Cleaned != 0 || counts.Imported != 0 || counts.Updated != 1 {
		t.Fatalf("move %+v err=%v", counts, err)
	}
	if state, err := a.maildirMessageState(ctx, id); err != nil || state.FolderID != archive || state.RawPath != moved || !state.IsRead {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.DirectoriesScanned != 0 {
		t.Fatalf("idle %+v err=%v", counts, err)
	}
}

func TestMaildirCleanupDefersMoveAfterDirectoryEnumeration(t *testing.T) {
	a, mb, fresh := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	ctx := t.Context()
	if _, err := a.ensureFolder(ctx, mb.ID, "Archive"); err != nil {
		t.Fatal(err)
	}
	cur := filepath.Join(maildirFolderPath(filepath.Dir(fresh), "Archive"), "cur")
	if err := os.MkdirAll(cur, 0700); err != nil {
		t.Fatal(err)
	}
	old := writeIncrementalMaildirMessage(t, fresh, "late-move", "<late-move@example.test>")
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Imported != 1 {
		t.Fatalf("initial scan: %+v, %v", counts, err)
	}
	var id string
	if err := a.db.QueryRow("UPDATE messages SET updated_at='2000-01-01' WHERE raw_path=? RETURNING id", old).Scan(&id); err != nil {
		t.Fatal(err)
	}

	// Archive is scanned before Inbox. Processing another message in Archive
	// moves the old file after its destination was listed and before Inbox is scanned.
	writeIncrementalMaildirMessage(t, cur, "trigger", "<late-move-trigger@example.test>")
	a.maildirRuns = maildirFullScanEvery - 1
	moved := filepath.Join(cur, filepath.Base(old)+maildirFlagSeparator()+"S")
	now := a.now()
	didMove := false
	a.setNow(func() time.Time {
		if !didMove {
			didMove = true
			if err := os.Rename(old, moved); err != nil {
				t.Fatal(err)
			}
			forceDirectoryChange(t, cur)
		}
		return now
	})
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || !didMove || counts.Cleaned != 0 {
		t.Fatalf("scan during move: %+v, %v", counts, err)
	}
	if got := trackedRawPath(t, a, id); got != old {
		t.Fatalf("tracked path = %q, want %q", got, old)
	}
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Updated != 1 || counts.Imported != 0 {
		t.Fatalf("retry after move: %+v, %v", counts, err)
	}
	if got := trackedRawPath(t, a, id); got != moved {
		t.Fatalf("tracked path = %q, want %q", got, moved)
	}
}

func TestMaildirCleanupRechecksDestinationAfterWaitingForLock(t *testing.T) {
	a, mb, fresh := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	ctx := t.Context()
	if _, err := a.ensureFolder(ctx, mb.ID, "Archive"); err != nil {
		t.Fatal(err)
	}
	base := filepath.Dir(fresh)
	dest := filepath.Join(maildirFolderPath(base, "Archive"), "cur")
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	old := writeIncrementalMaildirMessage(t, fresh, "late-lock-move", "<late-lock-move@example.test>")
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Imported != 1 {
		t.Fatalf("initial scan: %+v, %v", counts, err)
	}
	var id string
	if err := a.db.QueryRowContext(ctx, "UPDATE messages SET updated_at='2000-01-01' WHERE raw_path=? RETURNING id", old).Scan(&id); err != nil {
		t.Fatal(err)
	}
	// The external client temporarily holds the file in tmp, which the scanner
	// intentionally ignores. It publishes the file after cleanup starts waiting.
	tmp := filepath.Join(base, "tmp", filepath.Base(old))
	if err := os.MkdirAll(filepath.Dir(tmp), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, tmp); err != nil {
		t.Fatal(err)
	}
	forceDirectoryChange(t, fresh)
	unlock := a.lockMaildirMessage(id)
	type result struct {
		counts maildirSyncCounts
		err    error
	}
	done := make(chan result, 1)
	go func() {
		counts, err := a.syncMaildirOnceDetailed(ctx)
		done <- result{counts, err}
	}()
	defer func() {
		if unlock != nil {
			unlock()
			<-done
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		a.maildirMessageLocksMu.Lock()
		waiting := a.maildirMessageLocks[id].refs > 1
		a.maildirMessageLocksMu.Unlock()
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cleanup did not wait for message lock")
		}
		time.Sleep(time.Millisecond)
	}
	moved := filepath.Join(dest, filepath.Base(old)+maildirFlagSeparator()+"S")
	if err := os.Rename(tmp, moved); err != nil {
		t.Fatal(err)
	}
	forceDirectoryChange(t, dest)
	unlock()
	unlock = nil
	got := <-done
	if got.err != nil || got.counts.Cleaned != 0 {
		t.Fatalf("cleanup during move: %+v, %v", got.counts, got.err)
	}
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Updated != 1 || counts.Imported != 0 {
		t.Fatalf("retry after move: %+v, %v", counts, err)
	}
	if got := trackedRawPath(t, a, id); got != moved {
		t.Fatalf("tracked path = %q, want %q", got, moved)
	}
}

func seedCatchAllScan(tb testing.TB, n int) (*App, string, *atomic.Int64) {
	tb.Helper()
	a, ctx, _ := benchSeed(tb, n)
	stopTestWorkers(a)
	root := tb.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root; c.CatchAllEnabled = true })
	dir := filepath.Join(root, "blue-mail.local", "__unregistered__", "Maildir", "new")
	if err := os.MkdirAll(dir, 0700); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET mailbox_id=NULL,folder_id=NULL,raw_path=?||id WHERE id LIKE 'bench-msg-%'", dir+"-other/"); err != nil {
		tb.Fatal(err)
	}
	path := filepath.Join(dir, "known")
	if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id='bench-msg-0'", path); err != nil {
		tb.Fatal(err)
	}
	// A known file must be skipped before MIME parsing, even with a broken header.
	if err := os.WriteFile(path, []byte("broken header\n"), 0600); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("DELETE FROM messages WHERE mailbox_id IS NOT NULL"); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		tb.Fatal(err)
	}
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.FileErrors != 0 || counts.FilesScanned != 1 {
		tb.Fatalf("counts=%+v err=%v", counts, err)
	}
	return a, dir, countMailQueries(tb, a)
}

func BenchmarkMaildirCatchAllIncremental(b *testing.B) {
	a, dir, queries := seedCatchAllScan(b, 5000)
	for b.Loop() {
		a.maildirRuns = 1
		delete(a.maildirDirs, dir)
		counts, err := a.syncMaildirOnceDetailed(b.Context())
		if err != nil || counts.FilesScanned != 1 || counts.FileErrors != 0 || counts.DirectoriesScanned != 1 {
			b.Fatalf("counts=%+v err=%v", counts, err)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestMaildirCatchAllIncrementalPaths(t *testing.T) {
	a, dir, queries := seedCatchAllScan(t, 100)
	for _, check := range []bool{false, true} {
		q, args := a.catchAllPathsSQL([]string{dir, filepath.Join(filepath.Dir(dir), "cur")}, check)
		var count int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM ("+q+")", args...).Scan(&count); err != nil || count != 1 {
			t.Fatalf("check=%v paths=%d err=%v", check, count, err)
		}
	}
	// An unchanged signature must not hide a missing tracked file.
	if err := os.Remove(filepath.Join(dir, "known")); err != nil {
		t.Fatal(err)
	}
	sig, err := statMaildirDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.maildirDirs[dir] = sig
	queries.Store(0)
	counts, err := a.syncMaildirOnceDetailed(t.Context())
	if err != nil || counts.DirectoriesScanned != 1 || counts.Cleaned != 0 || queries.Load() > 7 {
		t.Fatalf("counts=%+v queries=%d err=%v", counts, queries.Load(), err)
	}
}

func TestMaildirCleanupDefersMoveIntoNewFolder(t *testing.T) {
	a, _, fresh := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	ctx := t.Context()
	old := writeIncrementalMaildirMessage(t, fresh, "new-folder-move", "<new-folder-move@example.test>")
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Imported != 1 {
		t.Fatalf("initial scan: %+v, %v", counts, err)
	}
	var id string
	if err := a.db.QueryRowContext(ctx, "UPDATE messages SET updated_at='2000-01-01' WHERE raw_path=? RETURNING id", old).Scan(&id); err != nil {
		t.Fatal(err)
	}
	base := filepath.Dir(fresh)
	tmp := filepath.Join(base, "tmp", filepath.Base(old))
	if err := os.MkdirAll(filepath.Dir(tmp), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, tmp); err != nil {
		t.Fatal(err)
	}
	forceDirectoryChange(t, fresh)
	unlock := sync.OnceFunc(a.lockMaildirMessage(id))
	type result struct {
		counts maildirSyncCounts
		err    error
	}
	done := make(chan result, 1)
	go func() {
		counts, err := a.syncMaildirOnceDetailed(ctx)
		done <- result{counts, err}
		close(done)
	}()
	defer func() { unlock(); <-done }()
	waitForMaildirLockWaiters(t, a, id, 1)

	// A client creates a folder after scan targets have already been selected.
	dest := filepath.Join(maildirFolderPath(base, "New Project"), "cur")
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(dest, filepath.Base(old)+maildirFlagSeparator()+"S")
	if err := os.Rename(tmp, moved); err != nil {
		t.Fatal(err)
	}
	forceDirectoryChange(t, base)
	unlock()
	if got := <-done; got.err != nil || got.counts.Cleaned != 0 {
		t.Fatalf("cleanup during move to new folder: %+v, %v", got.counts, got.err)
	}
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Updated != 1 || counts.Imported != 0 {
		t.Fatalf("retry after discovering new folder: %+v, %v", counts, err)
	}
	if got := trackedRawPath(t, a, id); got != moved {
		t.Fatalf("tracked path = %q, want %q", got, moved)
	}
}

func TestTrackedMaildirCancellationRetriesUnfinishedDirectory(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	events, stop := a.subscribeSyncEvents(mb.UserID)
	defer stop()
	other, stopOther := a.subscribeSyncEvents("unrelated")
	defer stopOther()
	// ReadDir is ordered by name. Pause at the second file after importing the first.
	writeIncrementalMaildirMessage(t, dir, "000-first", "<first@example.test>")
	writeIncrementalMaildirMessage(t, dir, "100.mail_waiting.blocked", "<second@example.test>")
	writeIncrementalMaildirMessage(t, dir, "200-last", "<last@example.test>")
	unlock := sync.OnceFunc(a.lockMaildirMessage("mail_waiting"))
	defer unlock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	var counts maildirSyncCounts
	go func() {
		var err error
		counts, err = a.syncMaildirOnceTracked(ctx, time.Second)
		done <- err
	}()
	waitForMaildirLockWaiters(t, a, "mail_waiting", 1)
	cancel()
	unlock()
	if err := <-done; err != context.Canceled || counts.Imported != 1 || counts.FileErrors != 0 {
		t.Errorf("interrupted scan: %+v err=%v", counts, err)
	}
	if len(events) != 1 || len(other) != 0 {
		t.Errorf("SSE owner=%d other=%d", len(events), len(other))
	}
	retry, err := a.syncMaildirOnceDetailed(t.Context())
	if err != nil || retry.Imported != 2 || retry.FileErrors != 0 {
		t.Errorf("retry: %+v err=%v", retry, err)
	}
	for _, header := range []string{"<first@example.test>", "<second@example.test>", "<last@example.test>"} {
		if n := messageCountByID(t, a, mb.ID, header); n != 1 {
			t.Errorf("%s copies=%d", header, n)
		}
	}
}
