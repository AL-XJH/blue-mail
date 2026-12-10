package app

import (
	"context"
	"testing"
	"time"
)

type uidValidityUnknownClient struct{ opened int }

func (c *uidValidityUnknownClient) Close() error { return nil }
func (c *uidValidityUnknownClient) ListFolders(ctx context.Context) ([]externalIMAPRemoteFolder, error) {
	return []externalIMAPRemoteFolder{{Name: "INBOX", Role: "inbox", UIDValidity: 0}}, nil
}
func (c *uidValidityUnknownClient) FetchSummaries(ctx context.Context, folder string, query string, cursor string, limit int, filter string) ([]externalIMAPRemoteMessage, string, int, error) {
	return nil, "", 0, nil
}
func (c *uidValidityUnknownClient) FetchNew(ctx context.Context, folder string, afterUID uint32, limit int) ([]externalIMAPRemoteMessage, error) {
	c.opened++
	return nil, nil
}
func (c *uidValidityUnknownClient) FetchRaw(ctx context.Context, folder string, uid uint32) ([]byte, externalIMAPRemoteMessage, error) {
	return nil, externalIMAPRemoteMessage{}, nil
}
func (c *uidValidityUnknownClient) FetchAttachments(ctx context.Context, folder string, uid uint32) ([]Attachment, error) {
	return nil, nil
}
func (c *uidValidityUnknownClient) FetchPart(ctx context.Context, folder string, uid uint32, partID string) ([]byte, Attachment, error) {
	return nil, Attachment{}, nil
}
func (c *uidValidityUnknownClient) SetRead(ctx context.Context, folder string, uid uint32, read bool) error {
	return nil
}

// 服务器偶尔拿不到 UIDVALIDITY（Outlook 的 LIST-STATUS 被拒后逐文件夹 STATUS，
// 单次失败就留空）。未知不能当成 0 写库：墓碑集合、pending 重试与变更检测
// 都按 uid_validity 匹配，写 0 会让它们全部静默失效且不可自愈。
func TestSyncKeepsKnownUIDValidityWhenServerOmitsIt(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)

	const accountID = "ximap_uidvalidity_unknown"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "Outlook", "outlook.office365.com", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	folderID, err := a.ensureFolder(ctx, mailbox.ID, "外部 · Outlook · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, accountID, "INBOX", folderID, 7, 5, now, now); err != nil {
		t.Fatal(err)
	}
	account, err := a.externalIMAPAccountByID(ctx, accountID)
	if err != nil {
		t.Fatal(err)
	}
	client := &uidValidityUnknownClient{}
	if _, _, _, err := a.syncExternalIMAPFolder(ctx, account, client, externalIMAPRemoteFolder{Name: "INBOX", Role: "inbox", UIDValidity: 0}); err != nil {
		t.Fatalf("sync: %v", err)
	}
	var stored int
	if err := a.db.QueryRowContext(ctx, `SELECT uid_validity FROM external_imap_folder_states WHERE account_id=? AND remote_folder='INBOX'`, accountID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 7 {
		t.Fatalf("stored uid_validity=%d after a sync that could not read it, want 7 (0 disables tombstones and change detection)", stored)
	}
}
