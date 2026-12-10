package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 远端文件夹名带 "/"（Gmail 分层标签、Outlook/QQ 子文件夹）时镜像是
// `外部 · Gmail · Work/2026`，落盘成 base/.外部 · Gmail · Work/2026 两级目录。
// 顶层 `.外部 · Gmail · Work` 不是任何文件夹，扫描不能把它采纳成幽灵文件夹。
func TestNestedMirrorFolderDoesNotAdoptParentAsGhost(t *testing.T) {
	a := newTestApp(t)
	maildirRoot := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = maildirRoot })
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()

	account := externalIMAPAccountRecord{}
	account.ID = "ximap_nested"
	account.UserID = mailbox.UserID
	account.MailboxID = mailbox.ID
	account.Name = "Gmail"
	account.Username = "remote@example.test"

	mirrorName := a.externalIMAPLocalFolderName(ctx, account, "Work/2026")
	if !strings.Contains(mirrorName, "/") {
		t.Fatalf("mirror name %q should keep the remote slash before the fix", mirrorName)
	}
	folderID, err := a.ensureFolder(ctx, mailbox.ID, mirrorName)
	if err != nil {
		t.Fatal(err)
	}
	var baseline int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE mailbox_id=?`, mailbox.ID).Scan(&baseline); err != nil {
		t.Fatal(err)
	}
	mb, err := a.maildirMailboxByID(ctx, mailbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(maildirRoot, mb.Domain, mb.LocalPart, "Maildir")
	dir := maildirFolderPath(base, mirrorName)
	for _, sub := range []string{"cur", "new", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "cur", "nested.eml"), []byte("Subject: nested\r\n\r\nbody"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 客户端自己建的嵌套文件夹在 maildir++ 里是扁平名 `.Projects.2026`，
	// 不能被「上级目录」守卫误伤。
	clientDir := filepath.Join(base, ".Projects.2026", "cur")
	if err := os.MkdirAll(clientDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clientDir, "client.eml"), []byte("Subject: client\r\n\r\nbody"), 0o600); err != nil {
		t.Fatal(err)
	}

	adopted, err := a.discoverMaildirFolders(ctx, mailbox.ID, base, []maildirFolder{{ID: folderID, Name: mirrorName, Role: strings.ToLower(mirrorName)}})
	if err != nil {
		t.Fatal(err)
	}
	adoptedNames := map[string]bool{}
	for _, folder := range adopted {
		adoptedNames[folder.Name] = true
	}
	ghost := strings.TrimSuffix(mirrorName, "/2026")
	if adoptedNames[ghost] {
		t.Fatalf("parent directory %q of a nested mirror folder was adopted as a ghost folder", ghost)
	}
	if !adoptedNames["Projects.2026"] {
		t.Fatalf("client-created maildir++ folder was not adopted (adopted=%v)", adoptedNames)
	}
	var folders int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE mailbox_id=?`, mailbox.ID).Scan(&folders); err != nil {
		t.Fatal(err)
	}
	if folders != baseline+1 { // 只多出客户端建的 Projects.2026，没有幽灵
		t.Fatalf("mailbox folder count went %d -> %d, want %d (client folder only)", baseline, folders, baseline+1)
	}
}

func TestExistingGhostMirrorParentFolderIsCleanedOnScan(t *testing.T) {
	a := newTestApp(t)
	maildirRoot := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = maildirRoot })
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	childName := "外部 · Gmail · Work/2026"
	parentName := "外部 · Gmail · Work"
	childID, err := a.ensureFolder(ctx, mailbox.ID, childName)
	if err != nil {
		t.Fatal(err)
	}
	parentID, err := a.ensureFolder(ctx, mailbox.ID, parentName)
	if err != nil {
		t.Fatal(err)
	}
	mb, err := a.maildirMailboxByID(ctx, mailbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(maildirRoot, mb.Domain, mb.LocalPart, "Maildir")
	childDir := maildirFolderPath(base, childName)
	if err := os.MkdirAll(filepath.Join(childDir, "cur"), 0o755); err != nil {
		t.Fatal(err)
	}
	mailFile := filepath.Join(childDir, "cur", "keep.eml")
	if err := os.WriteFile(mailFile, []byte("Subject: keep\r\n\r\nbody"), 0o600); err != nil {
		t.Fatal(err)
	}
	known := []maildirFolder{
		{ID: parentID, Name: parentName, Role: strings.ToLower(parentName)},
		{ID: childID, Name: childName, Role: strings.ToLower(childName)},
	}
	adopted, err := a.discoverMaildirFolders(ctx, mailbox.ID, base, known)
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range adopted {
		if strings.EqualFold(folder.Name, parentName) {
			t.Fatalf("ghost parent %q survived scan: %v", parentName, adopted)
		}
	}
	var ghost int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM folders WHERE id=?`, parentID).Scan(&ghost); err != nil {
		t.Fatal(err)
	}
	if ghost != 0 {
		t.Fatal("ghost parent folder row was not deleted")
	}
	if _, err := os.Stat(mailFile); err != nil {
		t.Fatalf("nested mirror mail file was removed: %v", err)
	}
}

func TestDeletingExternalAccountRemovesNestedMirrorDirs(t *testing.T) {
	a := newTestApp(t)
	maildirRoot := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = maildirRoot })
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)

	accountID := "ximap_nested_cleanup"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "Gmail", "imap.gmail.com", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	account := externalIMAPAccountRecord{}
	account.ID = accountID
	account.UserID = mailbox.UserID
	account.MailboxID = mailbox.ID
	account.Name = "Gmail"
	account.Username = "remote@example.test"
	mirrorName := a.externalIMAPLocalFolderName(ctx, account, "Work/2026")
	folderID, err := a.ensureFolder(ctx, mailbox.ID, mirrorName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, accountID, "Work/2026", folderID, 9, 2, now, now); err != nil {
		t.Fatal(err)
	}

	mb, err := a.maildirMailboxByID(ctx, mailbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(maildirRoot, mb.Domain, mb.LocalPart, "Maildir")
	dir := maildirFolderPath(base, mirrorName)
	if err := os.MkdirAll(filepath.Join(dir, "cur"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cur", "leftover.eml"), []byte("Subject: leftover\r\n\r\nbody"), 0o600); err != nil {
		t.Fatal(err)
	}
	parentDir := filepath.Dir(dir)

	if err := a.deleteExternalIMAPLocalData(ctx, accountID, mailbox.UserID); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Stat(parentDir); !os.IsNotExist(err) {
		t.Fatalf("empty parent directory %q survived account cleanup (%v); the next scan adopts it as a ghost folder", parentDir, err)
	}
	adopted, err := a.discoverMaildirFolders(ctx, mailbox.ID, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(adopted) != 0 {
		names := make([]string, 0, len(adopted))
		for _, folder := range adopted {
			names = append(names, folder.Name)
		}
		t.Fatalf("deleted account left folders behind: %v", names)
	}
}
