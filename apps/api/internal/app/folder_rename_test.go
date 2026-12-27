package app

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 自定义文件夹重命名必须同时改 Maildir 目录、folders.name 和 messages.raw_path。
// 只改数据库的话，IMAP 客户端仍看到旧目录，下一轮扫描会把旧文件重新认领回来。
func TestRenameMailFolderMovesMaildirAndRawPath(t *testing.T) {
	a := newTestApp(t)
	_, client := testServerClient(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })

	var folder MailFolder
	if code := client.do("POST", "/api/mail/folders", map[string]any{"name": "Work"}, &folder); code != http.StatusCreated {
		t.Fatalf("create folder code=%d", code)
	}
	maildirMB, err := a.maildirMailboxByID(context.Background(), mailbox.ID)
	if err != nil {
		t.Fatalf("maildir mailbox: %v", err)
	}
	base := filepath.Join(root, maildirMB.Domain, maildirMB.LocalPart, "Maildir")
	oldDir := filepath.Join(base, ".Work")
	oldFile := filepath.Join(oldDir, "cur", "msg1")
	if err := os.MkdirAll(filepath.Dir(oldFile), 0o755); err != nil {
		t.Fatalf("mkdir old folder: %v", err)
	}
	if err := os.WriteFile(oldFile, []byte("raw"), 0o600); err != nil {
		t.Fatalf("write old message: %v", err)
	}
	messageID := insertRawMessageForTest(t, a, mailbox.ID, folder.ID, "", "<rename@example.test>", "body")
	if _, err := a.db.Exec(`UPDATE messages SET raw_path=? WHERE id=?`, oldFile, messageID); err != nil {
		t.Fatalf("set raw_path: %v", err)
	}

	var renamed MailFolder
	if code := client.do("POST", "/api/mail/folders/"+folder.ID, map[string]any{"name": "Projects"}, &renamed); code != http.StatusOK {
		t.Fatalf("rename folder code=%d", code)
	}
	if renamed.Name != "Projects" || renamed.Role != "projects" {
		t.Fatalf("renamed=%q role=%q, want Projects/projects", renamed.Name, renamed.Role)
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("old maildir still exists: %v", err)
	}
	newFile := filepath.Join(base, ".Projects", "cur", "msg1")
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("new maildir file missing: %v", err)
	}
	var rawPath string
	if err := a.db.QueryRow(`SELECT raw_path FROM messages WHERE id=?`, messageID).Scan(&rawPath); err != nil {
		t.Fatalf("read raw_path: %v", err)
	}
	if !strings.HasPrefix(rawPath, filepath.Join(base, ".Projects")+string(os.PathSeparator)) {
		t.Fatalf("raw_path=%q, want under .Projects", rawPath)
	}

	var other MailFolder
	if code := client.do("POST", "/api/mail/folders", map[string]any{"name": "Other"}, &other); code != http.StatusCreated {
		t.Fatalf("create other code=%d", code)
	}
	if code := client.do("POST", "/api/mail/folders/"+folder.ID, map[string]any{"name": "other"}, nil); code != http.StatusConflict {
		t.Fatalf("rename to duplicate code=%d, want 409", code)
	}
	var inboxID string
	if err := a.db.QueryRow(`SELECT id FROM folders WHERE mailbox_id=? AND name='Inbox'`, mailbox.ID).Scan(&inboxID); err != nil {
		t.Fatalf("find inbox: %v", err)
	}
	if code := client.do("POST", "/api/mail/folders/"+inboxID, map[string]any{"name": "收件箱2"}, nil); code != http.StatusBadRequest {
		t.Fatalf("rename system folder code=%d, want 400", code)
	}
}

func TestRenameMailFolderWaitsForMaildirSync(t *testing.T) {
	a := newTestApp(t)
	_, client := testServerClient(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	var folder MailFolder
	if code := client.do("POST", "/api/mail/folders", map[string]any{"name": "Work"}, &folder); code != http.StatusCreated {
		t.Fatalf("create folder code=%d", code)
	}
	maildirMB, err := a.maildirMailboxByID(context.Background(), mailbox.ID)
	if err != nil {
		t.Fatalf("maildir mailbox: %v", err)
	}
	base := filepath.Join(root, maildirMB.Domain, maildirMB.LocalPart, "Maildir")
	oldDir := filepath.Join(base, ".Work")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatalf("mkdir folder: %v", err)
	}

	a.maildirSyncMu.Lock()
	result := make(chan int, 1)
	go func() {
		result <- client.do("POST", "/api/mail/folders/"+folder.ID, map[string]any{"name": "Projects"}, nil)
	}()
	select {
	case code := <-result:
		a.maildirSyncMu.Unlock()
		t.Fatalf("rename completed while sync lock held, code=%d", code)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := os.Stat(oldDir); err != nil {
		a.maildirSyncMu.Unlock()
		t.Fatalf("old directory changed while sync lock held: %v", err)
	}
	a.maildirSyncMu.Unlock()
	select {
	case code := <-result:
		if code != http.StatusOK {
			t.Fatalf("rename code=%d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rename did not finish after sync lock was released")
	}
}

func TestRenameMailFolderRollsBackSkippedUpdates(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, client := testServerClient(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	folderID, err := a.ensureFolder(t.Context(), mb.ID, "项目")
	if err != nil {
		t.Fatal(err)
	}
	box, err := a.maildirMailboxByID(t.Context(), mb.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, box.Domain, box.LocalPart, "Maildir")
	old := filepath.Join(base, ".项目", "cur", "original")
	if err := os.MkdirAll(filepath.Dir(old), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("raw"), 0600); err != nil {
		t.Fatal(err)
	}
	id := insertRawMessageForTest(t, a, mb.ID, folderID, "", "<rename-skip@example.test>", "body")
	if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id=?", old, id); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"name ON folders", "raw_path ON messages"} {
		if _, err := a.db.Exec("CREATE TRIGGER skip_rename BEFORE UPDATE OF " + target + " BEGIN SELECT RAISE(IGNORE); END"); err != nil {
			t.Fatal(err)
		}
		code := client.do("POST", "/api/mail/folders/"+folderID, map[string]any{"name": "Projects"}, nil)
		if code < 400 {
			t.Fatalf("skipped %s returned %d", target, code)
		}
		f, err := a.folderByID(t.Context(), folderID, mb.ID)
		if err != nil || f.Name != "项目" || trackedRawPath(t, a, id) != old {
			t.Fatalf("%s left inconsistent folder %+v err=%v", target, f, err)
		}
		if _, err := os.Stat(old); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec("DROP TRIGGER skip_rename"); err != nil {
			t.Fatal(err)
		}
	}
}
