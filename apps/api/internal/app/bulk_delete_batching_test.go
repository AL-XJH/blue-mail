package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// bulkDeleteBatchingClient 记录批量删除用了多少次 MOVE。旧实现逐封
// applyMessageDeleteOne→externalIMAPMoveOnServer，每封都 DialTLS+LOGIN；
// 几十封就会超过前端请求超时，用户重试时这些信已经在镜像回收站里，
// 会被当成「再删一次」直接 EXPUNGE。
type bulkDeleteBatchingClient struct {
	externalIMAPSyncTestClient
	moves     [][]uint32
	deleteAll [][]uint32
}

func (c *bulkDeleteBatchingClient) MoveMessage(context.Context, string, uint32, string) (uint32, uint32, bool, error) {
	return 0, 0, false, nil
}

func (c *bulkDeleteBatchingClient) MoveMessages(_ context.Context, _ string, uids []uint32, _ string) ([]uint32, uint32, error) {
	c.moves = append(c.moves, append([]uint32(nil), uids...))
	out := make([]uint32, len(uids))
	for i, uid := range uids {
		out[i] = 9000 + uid
	}
	return out, 1, nil
}

func (c *bulkDeleteBatchingClient) DeleteMessage(context.Context, string, uint32) error { return nil }

func (c *bulkDeleteBatchingClient) DeleteMessages(_ context.Context, _ string, uids []uint32) error {
	c.deleteAll = append(c.deleteAll, append([]uint32(nil), uids...))
	return nil
}

type bulkDeleteBatchingFactory struct {
	opens  int
	client *bulkDeleteBatchingClient
}

func (f *bulkDeleteBatchingFactory) openExternalIMAPClient(context.Context, externalIMAPAccountRecord) (externalIMAPClient, error) {
	f.opens++
	return f.client, nil
}

func TestBulkDeleteExternalMessagesMovesWithOneConnection(t *testing.T) {
	dir := newTestDir(t)
	a := newTestAppWithConfig(t, Config{
		Addr:                          ":0",
		DBPath:                        filepath.Join(dir, "blue-mail.db"),
		DataDir:                       filepath.Join(dir, "data"),
		MaildirRoot:                   filepath.Join(dir, "mail"),
		CookieName:                    "blue_mail_test",
		SessionTTLHours:               24,
		AdminEmail:                    "admin@blue-mail.local",
		AdminPassword:                 "ChangeMe123!",
		PublicHostname:                "mail.example.test",
		PublicBaseURL:                 "http://localhost:5173",
		AllowInsecureHTTP:             true,
		ExternalIMAPEnabled:           true,
		ExternalIMAPSecretKey:         "test-secret",
		ExternalIMAPAllowPrivateHosts: true,
	})
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_bulk_delete_batching"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(ctx, mailbox.ID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	trashID, err := a.ensureFolder(ctx, mailbox.ID, "外部 · Gmail · 已删除邮件")
	if err != nil {
		t.Fatal(err)
	}
	for remote, local := range map[string]string{"INBOX": inboxID, "Trash": trashID} {
		if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?)`, accountID, remote, local, 1, 10, now, now, now); err != nil {
			t.Fatal(err)
		}
	}
	a.saveExternalIMAPFolderSnapshot(ctx, accountID, []externalIMAPRemoteFolder{
		{Name: "INBOX", Role: "Inbox"},
		{Name: "Trash", Role: "Trash"},
	})
	ids := make([]string, 0, 3)
	for i := 1; i <= 3; i++ {
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID:  mailbox.ID,
			FolderID:   inboxID,
			MessageUID: newID("uid"),
			MessageID:  "<bulk-delete-batch-" + string(rune('0'+i)) + "@example.test>",
			Subject:    "imported",
			From:       "sender@example.test",
			To:         []string{mailbox.Address},
			SentAt:     a.now(),
			ReceivedAt: a.now(),
			Snippet:    "imported",
			BodyText:   "imported",
			IsRead:     true,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 1, uint32(i), "<bulk-delete-batch-"+string(rune('0'+i))+"@example.test>", id, 0, now, now); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}

	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory
	var resp struct {
		Updated int      `json:"updated"`
		Failed  []string `json:"failed"`
	}
	code := admin.do("POST", "/api/mail/messages/bulk", map[string]any{
		"ids":               ids,
		"action":            "delete",
		"externalAccountId": accountID,
	}, &resp)
	if code != http.StatusOK {
		t.Fatalf("bulk delete code=%d, want 200", code)
	}
	if resp.Updated != 3 || len(resp.Failed) != 0 {
		t.Fatalf("bulk delete updated=%d failed=%v, want all three moved", resp.Updated, resp.Failed)
	}
	if factory.opens != 1 {
		t.Fatalf("bulk delete opened %d IMAP connections, want 1 (one MOVE per account)", factory.opens)
	}
	if len(factory.client.moves) != 1 || len(factory.client.moves[0]) != 3 {
		t.Fatalf("MoveMessages calls=%v, want one call with three UIDs", factory.client.moves)
	}
	for _, id := range ids {
		var folderID string
		if err := a.db.QueryRow(`SELECT folder_id FROM messages WHERE id=?`, id).Scan(&folderID); err != nil {
			t.Fatal(err)
		}
		if folderID != trashID {
			t.Fatalf("message %s folder=%q, want mirror trash %q", id, folderID, trashID)
		}
	}
}
