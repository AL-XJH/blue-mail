package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 删除外部账号（或重新接入同一账号）只删 folders 行，Maildir++ 目录留在盘上：
// `.外部 · Gmail · 收件箱` 会被 maildir 扫描当成 IMAP 客户端新建的文件夹重新
// 采纳，侧栏于是出现一个永远空着、点开没有任何邮件的幽灵文件夹。清理必须
// 连磁盘目录一起删。
func TestDeletingExternalAccountRemovesMirrorMaildirDirs(t *testing.T) {
	a := newTestApp(t)
	maildirRoot := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = maildirRoot })
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)

	accountID := "ximap_mirror_dirs"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "Gmail", "imap.gmail.com", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	const mirrorName = "外部 · Gmail · 收件箱"
	folderID, err := a.ensureFolder(ctx, mailbox.ID, mirrorName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, accountID, "INBOX", folderID, 7, 3, now, now); err != nil {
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
	// 残留文件（对应账号删掉后没被清掉的孤儿）也要一起走。
	if err := os.WriteFile(filepath.Join(dir, "cur", "leftover.eml"), []byte("Subject: leftover\r\n\r\nbody"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := a.deleteExternalIMAPLocalData(ctx, accountID, mailbox.UserID); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	var folders int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE id=?`, folderID).Scan(&folders); err != nil {
		t.Fatal(err)
	}
	if folders != 0 {
		t.Fatalf("mirror folder row survived account cleanup")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("mirror maildir directory still on disk (%v); the next scan will adopt it as a ghost folder", err)
	}

	// 下一轮扫描不能再把它当客户端新建的文件夹采纳回来。
	adopted, err := a.discoverMaildirFolders(ctx, mailbox.ID, base, nil)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for _, folder := range adopted {
		if folder.Name == mirrorName {
			t.Fatalf("deleted account's mirror folder was re-adopted as %q", folder.Name)
		}
	}
}
