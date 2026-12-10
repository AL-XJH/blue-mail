package app

import (
	"context"
	"errors"
	"testing"
	"time"
)

// 同步里单封取信/解析/入库失败时，last_uid 仍然前进（不能一封坏信卡死后面
// 所有邮件），但失败的那封必须记进待重试表，按 UID 单独重取。否则它永久
// 留在远端、本地永远缺这一封。
type externalIMAPPendingTestClient struct {
	items       []externalIMAPRemoteMessage
	raw         map[uint32][]byte
	rawFailures int
	uidValidity uint32
	fetchAfter  []uint32
}

func (c *externalIMAPPendingTestClient) Close() error { return nil }

func (c *externalIMAPPendingTestClient) ListFolders(context.Context) ([]externalIMAPRemoteFolder, error) {
	return nil, nil
}

func (c *externalIMAPPendingTestClient) FetchSummaries(context.Context, string, string, string, int, string) ([]externalIMAPRemoteMessage, string, int, error) {
	return nil, "", 0, nil
}

func (c *externalIMAPPendingTestClient) FetchNew(_ context.Context, _ string, afterUID uint32, limit int) ([]externalIMAPRemoteMessage, error) {
	c.fetchAfter = append(c.fetchAfter, afterUID)
	out := make([]externalIMAPRemoteMessage, 0, len(c.items))
	for _, item := range c.items {
		if item.UID > afterUID {
			out = append(out, item)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (c *externalIMAPPendingTestClient) FetchRaw(_ context.Context, folder string, uid uint32) ([]byte, externalIMAPRemoteMessage, error) {
	if c.rawFailures > 0 {
		c.rawFailures--
		return nil, externalIMAPRemoteMessage{}, errors.New("synthetic raw fetch failure")
	}
	raw, ok := c.raw[uid]
	if !ok {
		return nil, externalIMAPRemoteMessage{}, errors.New("synthetic missing raw body")
	}
	return raw, externalIMAPRemoteMessage{UID: uid, UIDValidity: c.uidValidity, Folder: folder}, nil
}

func (c *externalIMAPPendingTestClient) FetchAttachments(context.Context, string, uint32) ([]Attachment, error) {
	return nil, nil
}

func (c *externalIMAPPendingTestClient) FetchPart(context.Context, string, uint32, string) ([]byte, Attachment, error) {
	return nil, Attachment{}, nil
}

func (c *externalIMAPPendingTestClient) SetRead(context.Context, string, uint32, bool) error {
	return nil
}

func insertExternalIMAPPendingTestAccount(t *testing.T, a *App, accountID, userID, mailboxID string) externalIMAPAccountRecord {
	t.Helper()
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, userID, mailboxID, "pending retry", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	return externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{
		ID: accountID, UserID: userID, MailboxID: mailboxID,
		Username: "remote@example.test", StorageMode: externalIMAPStorageLocal,
	}}
}

func seedExternalIMAPPendingRow(t *testing.T, a *App, accountID string, uidValidity, uid uint32, next time.Time) {
	t.Helper()
	stamp := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO external_imap_pending_fetches
		(account_id,remote_folder,uid_validity,uid,attempts,last_error,next_attempt_at,created_at,updated_at)
		VALUES(?,?,?,?,1,'seeded',?,?,?)`, accountID, "INBOX", uidValidity, uid, next.UTC().Format(time.RFC3339Nano), stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func TestExternalIMAPFailedMessageIsRetriedFromPendingTable(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pending_retry", mailbox.UserID, mailbox.ID)
	base := a.now().UTC()
	a.setNow(func() time.Time { return base })

	client := &externalIMAPPendingTestClient{
		items: []externalIMAPRemoteMessage{
			{UID: 1, UIDValidity: 7, Folder: "INBOX", IsRead: true,
				Raw: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: first\r\nMessage-ID: <pending-one@example.test>\r\n\r\nbody one")},
			{UID: 2, UIDValidity: 7, Folder: "INBOX", IsRead: false},
		},
		raw: map[uint32][]byte{
			2: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: retry me\r\nMessage-ID: <pending-two@example.test>\r\n\r\nbody two"),
		},
		rawFailures: 1,
		uidValidity: 7,
	}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}

	imported, _, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if imported != 1 || failed != 1 {
		t.Fatalf("first sync imported=%d failed=%d, want 1 and 1", imported, failed)
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=? AND uid=2`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("failed UID was not scheduled for retry (pending rows=%d)", pending)
	}

	// 过了 5 分钟退避窗口，同一文件夹再同步一次：增量扫描从 last_uid=2 开始
	// 什么也看不到，只有待重试表能把 UID 2 取回来。
	a.setNow(func() time.Time { return base.Add(6 * time.Minute) })
	imported, _, failed, err = a.syncExternalIMAPFolder(t.Context(), account, client, folder)
	if err != nil {
		t.Fatalf("retry sync: %v", err)
	}
	if imported != 1 || failed != 0 {
		t.Fatalf("retry sync imported=%d failed=%d, want 1 and 0", imported, failed)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending rows after successful retry=%d, want 0", pending)
	}
	var copies int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id='<pending-two@example.test>'`, mailbox.ID).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if copies != 1 {
		t.Fatalf("retried message stored %d times, want 1", copies)
	}
	if !a.externalIMAPRemoteMessageExists(t.Context(), account.ID, "INBOX", 7, 2) {
		t.Fatal("retried UID has no external mapping")
	}
}

func TestExternalIMAPPendingFetchGivesUpAfterMaxAttempts(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pending_giveup", mailbox.UserID, mailbox.ID)
	base := a.now().UTC()
	a.setNow(func() time.Time { return base })

	client := &externalIMAPPendingTestClient{
		items: []externalIMAPRemoteMessage{
			{UID: 1, UIDValidity: 7, Folder: "INBOX", Raw: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: one\r\nMessage-ID: <giveup-one@example.test>\r\n\r\nbody")},
			{UID: 2, UIDValidity: 7, Folder: "INBOX"},
		},
		raw:         map[uint32][]byte{2: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: two\r\nMessage-ID: <giveup-two@example.test>\r\n\r\nbody")},
		rawFailures: 100,
		uidValidity: 7,
	}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	if _, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil {
		t.Fatalf("first sync: %v", err)
	}

	for i := 0; i < externalIMAPPendingMaxAttempts; i++ {
		a.setNow(func() time.Time { return base.Add(time.Duration(i+1) * 25 * time.Hour) })
		if _, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil {
			t.Fatalf("retry %d: %v", i+1, err)
		}
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending rows after giving up=%d, want 0", pending)
	}
}

func TestExternalIMAPPendingFetchClearedWhenUIDValidityChanges(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pending_uidv", mailbox.UserID, mailbox.ID)
	base := a.now().UTC()
	a.setNow(func() time.Time { return base })
	now := base.Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, account.ID, "INBOX", "", 7, 5, now, now, now); err != nil {
		t.Fatal(err)
	}
	seedExternalIMAPPendingRow(t, a, account.ID, 7, 2, base.Add(-time.Minute))

	client := &externalIMAPPendingTestClient{
		items: []externalIMAPRemoteMessage{
			{UID: 1, UIDValidity: 8, Folder: "INBOX", Raw: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: new space\r\nMessage-ID: <uidv-eight@example.test>\r\n\r\nbody")},
		},
		raw:         map[uint32][]byte{},
		uidValidity: 8,
	}
	// 旧 UID 空间里的待重试项不能被拿去找新 UID。
	imported, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 8})
	if err != nil {
		t.Fatalf("sync after uidvalidity change: %v", err)
	}
	if imported != 1 {
		t.Fatalf("imported=%d, want 1", imported)
	}
	for _, after := range client.fetchAfter {
		if after == 1 {
			t.Fatalf("stale pending UID was retried in the new UID space (FetchNew after=1)")
		}
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending rows after uidvalidity change=%d, want 0", pending)
	}
}

func TestExternalIMAPPendingFetchDroppedWhenMessageDeletedRemotely(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pending_gone", mailbox.UserID, mailbox.ID)
	base := a.now().UTC()
	a.setNow(func() time.Time { return base })
	now := base.Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, account.ID, "INBOX", "", 7, 2, now, now, now); err != nil {
		t.Fatal(err)
	}
	seedExternalIMAPPendingRow(t, a, account.ID, 7, 2, base.Add(-time.Minute))

	client := &externalIMAPPendingTestClient{
		items: []externalIMAPRemoteMessage{
			{UID: 1, UIDValidity: 7, Folder: "INBOX", IsRead: true, Raw: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: still here\r\nMessage-ID: <gone-one@example.test>\r\n\r\nbody")},
		},
		raw:         map[uint32][]byte{},
		uidValidity: 7,
	}
	if _, skipped, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}); err != nil {
		t.Fatalf("sync: %v", err)
	} else if skipped != 1 {
		t.Fatalf("skipped=%d, want 1 (deleted remote UID)", skipped)
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending rows for deleted remote message=%d, want 0", pending)
	}
	var copies int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id='<gone-two@example.test>'`, mailbox.ID).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if copies != 0 {
		t.Fatalf("deleted remote message was re-imported %d times", copies)
	}
}
