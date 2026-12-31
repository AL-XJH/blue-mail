package app

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeMirrorCleanupCopy(t *testing.T, a *App, id string) string {
	t.Helper()
	if written, err := a.backfillMaildirMessage(t.Context(), id); err != nil || !written {
		t.Fatalf("write mirror copy: written=%v err=%v", written, err)
	}
	state, err := a.maildirMessageState(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state.RawPath); err != nil {
		t.Fatal(err)
	}
	return state.RawPath
}

// 账号独占的副本删除后，应一并清理空目录，避免下次扫描留下幽灵文件夹。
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
		VALUES(?,?,?,?,?,?,?)`, accountID, "INBOX", folderID, 1, 1, now, now); err != nil {
		t.Fatal(err)
	}

	mb, err := a.maildirMailboxByID(ctx, mailbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(maildirRoot, mb.Domain, mb.LocalPart, "Maildir")
	dir := maildirFolderPath(base, mirrorName)
	id := insertExternalMappedMessage(t, a, mailbox.ID, folderID, accountID, "INBOX", "mirror")
	writeMirrorCleanupCopy(t, a, id)
	if err := os.WriteFile(filepath.Join(dir, "dovecot-uidlist"), []byte("1 V1 N1\n"), 0o600); err != nil {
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

func TestExternalIMAPCleanupPreservesUnindexedMaildirDelivery(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{http.MethodDelete, "new/arrival"},
		{http.MethodDelete, "child/cur/local"},
		{http.MethodPost, "cur/dovecot-uidlist"},
		{http.MethodPost, "child/tmp/delivery"},
	} {
		t.Run(tc.method+"/"+tc.path, func(t *testing.T) {
			a, _, admin := newExternalReadSyncTestApp(t)
			user, mb := defaultAdminUserAndMailbox(t, a)
			account, folder, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{7})
			mapped := writeMirrorCleanupCopy(t, a, ids[0])
			dir := filepath.Dir(filepath.Dir(mapped))
			arrival := filepath.Join(dir, tc.path)
			if err := os.MkdirAll(filepath.Dir(arrival), 0o700); err != nil {
				t.Fatal(err)
			}
			const raw = "Subject: unindexed\r\n\r\nlocal delivery"
			if err := os.WriteFile(arrival, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			var body any
			if tc.method == http.MethodPost {
				body = map[string]any{"name": "replacement", "host": "imap.example.test", "username": "new@example.test", "tlsMode": externalIMAPTLS}
			}
			if code := admin.do(tc.method, "/api/me/external-imap-accounts/"+account, body, nil); code != http.StatusOK {
				t.Fatalf("cleanup status=%d", code)
			}
			if _, err := os.Stat(mapped); !os.IsNotExist(err) {
				t.Fatalf("mapped copy survived cleanup: %v", err)
			}
			if _, err := a.syncMaildirOnceDetailed(t.Context()); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(arrival); err != nil || string(data) != raw {
				t.Fatalf("unindexed delivery lost or changed: %v", err)
			}
			var count int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM folders WHERE id=? OR (mailbox_id=? AND name=?)", folder, mb.ID, "外部 · Gmail · 收件箱").Scan(&count); err != nil || count != 0 {
				t.Fatalf("mirror rows after scan=%d err=%v", count, err)
			}
		})
	}
}
