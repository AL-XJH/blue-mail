package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// IMAP clients create Maildir++ folders on disk (`.Projects`). The scan targets
// used to come only from the folders table, so mail moved into such a folder
// never reached the database: invisible in webmail, uncounted in quota.
func TestMaildirScanImportsFoldersCreatedByImapClients(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	ctx := context.Background()
	base := filepath.Dir(dir) // .../Maildir

	projects := filepath.Join(base, ".Projects", "cur")
	if err := os.MkdirAll(projects, 0o755); err != nil {
		t.Fatal(err)
	}
	writeIncrementalMaildirMessage(t, projects, "projects-1", "<imap-folder-1@example.test>")

	// A folder that already exists in the table must not be created twice.
	sent := filepath.Join(base, ".Sent", "cur")
	if err := os.MkdirAll(sent, 0o755); err != nil {
		t.Fatal(err)
	}
	writeIncrementalMaildirMessage(t, sent, "sent-1", "<imap-folder-sent@example.test>")

	counts, err := a.syncMaildirOnceDetailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Imported != 2 {
		t.Fatalf("imported = %d, want 2 (counts=%+v)", counts.Imported, counts)
	}
	var folderID string
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM folders WHERE mailbox_id=? AND lower(name)=lower(?)`, mb.ID, "Projects").Scan(&folderID); err != nil {
		t.Fatalf("Projects folder was not created: %v", err)
	}
	var imported int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND folder_id=? AND message_id=?`, mb.ID, folderID, "<imap-folder-1@example.test>").Scan(&imported); err != nil {
		t.Fatal(err)
	}
	if imported != 1 {
		t.Fatalf("message in IMAP-created folder rows = %d, want 1", imported)
	}
	var sentFolders int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND lower(name)=lower(?)`, mb.ID, "Sent").Scan(&sentFolders); err != nil {
		t.Fatal(err)
	}
	if sentFolders != 1 {
		t.Fatalf("Sent folder rows = %d, want 1", sentFolders)
	}

	// A second pass must be idempotent: no duplicate folder, no duplicate message.
	if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
		t.Fatal(err)
	}
	var folders, messages int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND lower(name)=lower(?)`, mb.ID, "Projects").Scan(&folders); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id=?`, mb.ID).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if folders != 1 || messages != 2 {
		t.Fatalf("after second scan folders=%d messages=%d, want 1 and 2", folders, messages)
	}
}

// IMAP 客户端建保留名目录（.已删除 / .Sent Messages）：以前直接 ensureFolder
// 入库，侧栏出现第二个「已删除」，点开 GET 却 400「文件夹名称与系统文件夹
// 冲突」，里面的邮件在 webmail 永远读不到。现在这类目录不进库，只记一次日志。
func TestMaildirScanSkipsReservedFolderNames(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	ctx := context.Background()
	base := filepath.Dir(dir)
	reserved := filepath.Join(base, ".已删除", "cur")
	if err := os.MkdirAll(reserved, 0o755); err != nil {
		t.Fatal(err)
	}
	writeIncrementalMaildirMessage(t, reserved, "reserved-1", "<imap-reserved-1@example.test>")
	// 正常名字仍然要被采纳，证明跳过的是名字而不是整个发现逻辑。
	projects := filepath.Join(base, ".Projects", "cur")
	if err := os.MkdirAll(projects, 0o755); err != nil {
		t.Fatal(err)
	}
	writeIncrementalMaildirMessage(t, projects, "projects-1", "<imap-folder-1@example.test>")

	counts, err := a.syncMaildirOnceDetailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Imported != 1 {
		t.Fatalf("imported = %d, want 1 (only the normal folder; counts=%+v)", counts.Imported, counts)
	}
	var reservedFolders, reservedMessages, projectsFolders int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND name=?`, mb.ID, "已删除").Scan(&reservedFolders); err != nil {
		t.Fatal(err)
	}
	if reservedFolders != 0 {
		t.Fatalf("reserved folder rows = %d, want 0", reservedFolders)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?`, mb.ID, "<imap-reserved-1@example.test>").Scan(&reservedMessages); err != nil {
		t.Fatal(err)
	}
	if reservedMessages != 0 {
		t.Fatalf("reserved folder messages = %d, want 0", reservedMessages)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND lower(name)=lower(?)`, mb.ID, "Projects").Scan(&projectsFolders); err != nil {
		t.Fatal(err)
	}
	if projectsFolders != 1 {
		t.Fatalf("Projects folder rows = %d, want 1", projectsFolders)
	}
}

func TestMaildirScanDiscoversDovecotPrefixedFolders(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	base := filepath.Dir(dir)
	cur := filepath.Join(base, ".Dovecot Notes", "cur")
	for _, path := range []string{cur, filepath.Join(base, ".dovecot archive", "new")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeIncrementalMaildirMessage(t, cur, "notes", "<notes@example.test>")
	for pass, want := range []int{1, 0} {
		counts, err := a.syncMaildirOnceDetailed(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if counts.Imported != want {
			t.Errorf("scan %d imported %d, want %d", pass+1, counts.Imported, want)
		}
	}
	for _, scope := range []string{mb.ID, ""} {
		stats := readDetailedMailStats(t, a, mb.UserID, scope)
		if stats.TotalMessages != 1 || stats.StorageBytes <= 0 {
			t.Errorf("scope %q totals = %d messages, %d bytes", scope, stats.TotalMessages, stats.StorageBytes)
		}
		var notes, archive bool
		for _, item := range stats.ByFolder {
			switch item.Folder {
			case "Dovecot Notes":
				notes = item.Count == 1 && item.Unread == 1 && item.Bytes == stats.StorageBytes
			case "dovecot archive":
				archive = item.Count == 0 && item.Unread == 0 && item.Bytes == 0
			}
		}
		if !notes || !archive {
			t.Errorf("scope %q incorrect folder stats: notes ok=%t, archive ok=%t", scope, notes, archive)
		}
	}
}

// Dovecot keeps its own bookkeeping next to the maildirs. Those entries must not
// be turned into user folders.
func TestMaildirScanSkipsDovecotBookkeeping(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	ctx := context.Background()
	base := filepath.Dir(dir)
	if err := os.MkdirAll(filepath.Join(base, ".dovecot.sieve"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, ".dovecot.sieve", "cur"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, ".subscriptions"), []byte("Sent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND (lower(name) LIKE 'dovecot%' OR lower(name)=lower(?))`, mb.ID, "subscriptions").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("dovecot bookkeeping became %d folder(s)", count)
	}
}

func BenchmarkMaildirDiscoverKnownFolders(b *testing.B) {
	a := benchNewApp(b)
	stopTestWorkers(a)
	base := b.TempDir()
	var mailboxID string
	if err := a.db.QueryRow("SELECT id FROM mailboxes ORDER BY created_at LIMIT 1").Scan(&mailboxID); err != nil {
		b.Fatal(err)
	}
	known := make([]maildirFolder, 0, 300)
	for i := range 300 {
		name := fmt.Sprintf("Project.%03d", i)
		if i%5 == 0 {
			name = fmt.Sprintf("外部 · Mail · Team%03d/Reports/2026", i)
		}
		if err := os.MkdirAll(maildirFolderPath(base, name), 0700); err != nil {
			b.Fatal(err)
		}
		known = append(known, maildirFolder{ID: fmt.Sprintf("known-%d", i), Name: name})
	}
	for b.Loop() {
		got, err := a.discoverMaildirFolders(b.Context(), mailboxID, base, known)
		if err != nil || len(got) != len(known) {
			b.Fatalf("folders=%d err=%v", len(got), err)
		}
	}
}

func TestMaildirDiscoveryMatchesOnlyWholeParentSegments(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	base := filepath.Dir(dir)
	for _, name := range []string{"team", "Teamwork", "Team.Projects", "Archive2026"} {
		if err := os.MkdirAll(maildirFolderPath(base, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	known := []maildirFolder{{ID: "nested", Name: "TEAM/Reports/2026"}, {ID: "flat", Name: "Archive2026.Old"}}
	got, err := a.discoverMaildirFolders(t.Context(), mb.ID, base, known)
	if err != nil {
		t.Fatal(err)
	}
	names := make(map[string]bool)
	for _, folder := range got {
		names[folder.Name] = true
	}
	if len(got) != 5 || names["team"] || !names["Teamwork"] || !names["Team.Projects"] || !names["Archive2026"] || !names["TEAM/Reports/2026"] || !names["Archive2026.Old"] {
		t.Fatalf("unexpected folders: %+v", got)
	}
	var parents int
	if err := a.db.QueryRow("SELECT count(*) FROM folders WHERE mailbox_id=? AND lower(name)='team'", mb.ID).Scan(&parents); err != nil || parents != 0 {
		t.Fatalf("ghost parents=%d err=%v", parents, err)
	}
}
