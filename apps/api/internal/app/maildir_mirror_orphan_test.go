package app

import (
	"os"
	"path/filepath"
	"testing"
)

// 旧账号删掉后，Maildir 里可能还留着 `.External …` / `.外部 · 旧账号 · …`
// 目录。.208 的“采纳 IMAP 客户端新建文件夹”逻辑曾把它们当成用户文件夹，
// 每次重启都会重新建出一排幽灵文件夹。镜像目录必须由外部账号同步管理，
// 不能进入通用 folder discovery。
func TestMaildirScanDoesNotAdoptOrphanExternalMirrorFolders(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	base := filepath.Dir(dir)

	legacy := filepath.Join(base, ".External acpH55rq88Ff 337b3d57dc78")
	stale := filepath.Join(base, ".外部 · Gmail（dead） · INBOX")
	for _, folder := range []string{legacy, stale} {
		for _, sub := range []string{"cur", "new", "tmp"} {
			if err := os.MkdirAll(filepath.Join(folder, sub), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(folder, "dovecot-uidlist"), []byte("1 V1 N1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate the rows the old discovery path created for these directories.
	// The cleanup must remove existing phantom rows, not only prevent new ones.
	for _, name := range []string{"External acpH55rq88Ff 337b3d57dc78", "外部 · Gmail（dead） · INBOX"} {
		if _, err := a.ensureFolder(t.Context(), mb.ID, name); err != nil {
			t.Fatal(err)
		}
	}

	// A normal IMAP-created folder must still be adopted, proving the guard is
	// narrow and does not disable folder discovery entirely.
	projects := filepath.Join(base, ".Projects", "cur")
	if err := os.MkdirAll(projects, 0o700); err != nil {
		t.Fatal(err)
	}
	writeIncrementalMaildirMessage(t, projects, "projects-1", "<imap-folder-1@example.test>")

	counts, err := a.syncMaildirOnceDetailed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if counts.Imported != 1 {
		t.Fatalf("imported = %d, want 1 (counts=%+v)", counts.Imported, counts)
	}
	for _, name := range []string{"External acpH55rq88Ff 337b3d57dc78", "外部 · Gmail（dead） · INBOX"} {
		var rows int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND name=?`, mb.ID, name).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 0 {
			t.Fatalf("orphan mirror %q became %d folder row(s)", name, rows)
		}
	}
	for _, folder := range []string{legacy, stale} {
		if _, err := os.Stat(folder); !os.IsNotExist(err) {
			t.Fatalf("empty orphan mirror directory %s survived cleanup: %v", folder, err)
		}
	}
	var projectsRows int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND name='Projects'`, mb.ID).Scan(&projectsRows); err != nil {
		t.Fatal(err)
	}
	if projectsRows != 1 {
		t.Fatalf("Projects folder rows = %d, want 1", projectsRows)
	}
}

func TestMaildirEmptyCleanupPreservesUnindexedDelivery(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	base := filepath.Dir(dir)
	for _, tc := range []struct{ name, path string }{
		{"外部 · Old · Messages", "cur/dovecot-uidlist"},
		{"外部 · Old · More", "new/maildirfolder"},
		{"外部 · Old · Nested", "child/tmp/dovecot-delivery"},
		{"Projects", "child/new/arrival"},
	} {
		folder := maildirFolderPath(base, tc.name)
		for _, sub := range []string{"cur", "new", "tmp", filepath.Dir(tc.path)} {
			if err := os.MkdirAll(filepath.Join(folder, sub), 0700); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(folder, tc.path)
		if err := os.WriteFile(path, []byte("Subject: delivery\r\n\r\nbody"), 0600); err != nil {
			t.Fatal(err)
		}
		if a.externalMirrorMaildirFolderEmpty(t.Context(), mb.ID, tc.name) {
			t.Errorf("%s mistaken for metadata", path)
		}
		a.removeMaildirFolderIfEmpty(mb.ID, tc.name)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("lost %s: %v", path, err)
		}
	}
}
