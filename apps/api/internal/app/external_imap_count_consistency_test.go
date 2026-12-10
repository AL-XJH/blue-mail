package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func newExternalCountTestApp(t *testing.T) (*App, string, *Mailbox, string) {
	t.Helper()
	dir := newTestDir(t)
	a := newTestAppWithConfig(t, Config{
		Addr:                          ":0",
		DBPath:                        filepath.Join(dir, "blue-mail.db"),
		DataDir:                       filepath.Join(dir, "data"),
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
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_count_" + newID("acc")
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	return a, accountID, mailbox, now
}

func inboxCounts(t *testing.T, a *App, mailboxID, inboxID string) MailFolder {
	t.Helper()
	counts, err := a.loadMailFolderCounts(context.Background(), mailboxID, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range counts {
		if item.ID == inboxID {
			return item
		}
	}
	t.Fatal("inbox missing from folder counts")
	return MailFolder{}
}

// 同一封本地邮件被多条外部映射引用（Gmail INBOX + 所有邮件，或同步去重时复用了
// 一个已有本地行）时，ec 子查询按映射行计数会把侧栏数字扣成负数 / 多扣。
// 这里锁住「每封邮件只扣一次」，并在统计面板（按文件夹明细）上同样验证。
func TestFolderCountsDeduplicateRepeatedExternalMappings(t *testing.T) {
	a, accountID, mailbox, now := newExternalCountTestApp(t)
	ctx := context.Background()
	inboxID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	// 测试 App 自带种子邮件，断言一律用增量。
	before := inboxCounts(t, a, mailbox.ID, inboxID)
	insert := func(subject string, read bool) string {
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID:  mailbox.ID,
			FolderID:   inboxID,
			MessageUID: newID("uid"),
			MessageID:  "<" + subject + "@example.test>",
			Subject:    subject,
			From:       "sender@example.test",
			To:         []string{mailbox.Address},
			SentAt:     a.now(),
			ReceivedAt: a.now(),
			Snippet:    subject,
			BodyText:   subject,
			IsRead:     read,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	mappedID := insert("mapped-twice", false)
	localOnlyID := insert("local-only", true)
	var localOnlyBytes int64
	if err := a.db.QueryRow(`SELECT size_bytes FROM messages WHERE id=?`, localOnlyID).Scan(&localOnlyBytes); err != nil {
		t.Fatal(err)
	}
	for _, remote := range []string{"INBOX", "[Gmail]/所有邮件"} {
		if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, accountID, remote, 1, 1, "<mapped-twice@example.test>", mappedID, 0, now, now); err != nil {
			t.Fatal(err)
		}
	}

	after := inboxCounts(t, a, mailbox.ID, inboxID)
	if after.TotalCount != before.TotalCount+1 {
		t.Fatalf("inbox total=%d, want %d (mapped message subtracted once)", after.TotalCount, before.TotalCount+1)
	}
	if after.UnreadCount != before.UnreadCount {
		t.Fatalf("inbox unread=%d, want %d (unread mapped copy must not drive it negative)", after.UnreadCount, before.UnreadCount)
	}
	if after.TotalCount < 0 || after.UnreadCount < 0 {
		t.Fatalf("negative counts: total=%d unread=%d", after.TotalCount, after.UnreadCount)
	}

	breakdown, err := a.loadFolderBreakdown(ctx, mailbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, item := range breakdown {
		if item.Role != "inbox" {
			continue
		}
		found = true
		if item.Count != int64(after.TotalCount) || item.Unread != int64(after.UnreadCount) {
			t.Fatalf("breakdown count=%d unread=%d, want %d/%d (same as sidebar)", item.Count, item.Unread, after.TotalCount, after.UnreadCount)
		}
		if item.Bytes <= 0 {
			t.Fatalf("inbox bytes=%d, want positive", item.Bytes)
		}
	}
	if !found {
		t.Fatal("inbox missing from folder breakdown")
	}
}

// 本地会话里混入一封外部导入件时，列表行上的「会话 N 封」必须与 /thread
// 接口一致（只数当前视图可见的邮件），不能把隐藏的导入件算进去。
func TestMessageListThreadCountMatchesThreadEndpoint(t *testing.T) {
	a, accountID, mailbox, now := newExternalCountTestApp(t)
	ctx := context.Background()
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	inboxID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	threadID := "thr_consistency_" + newID("t")
	insert := func(subject string) string {
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID:  mailbox.ID,
			FolderID:   inboxID,
			MessageUID: newID("uid"),
			MessageID:  "<" + subject + "@example.test>",
			ThreadID:   threadID,
			Subject:    subject,
			From:       "sender@example.test",
			To:         []string{mailbox.Address},
			SentAt:     a.now(),
			ReceivedAt: a.now(),
			Snippet:    subject,
			BodyText:   subject,
			IsRead:     true,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	localID := insert("local-thread")
	importedID := insert("imported-thread")
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 1, 1, "<imported-thread@example.test>", importedID, 1, now, now); err != nil {
		t.Fatal(err)
	}

	var list struct {
		Items []MailMessage `json:"items"`
	}
	if code := admin.do("GET", "/api/mail/messages?mailboxId="+mailbox.ID+"&folder=Inbox", nil, &list); code != http.StatusOK {
		t.Fatalf("list code=%d", code)
	}
	var local *MailMessage
	for i := range list.Items {
		if list.Items[i].ID == importedID {
			t.Fatal("imported copy leaked into the local folder list")
		}
		if list.Items[i].ID == localID {
			local = &list.Items[i]
		}
	}
	if local == nil {
		t.Fatal("local message missing from list")
	}
	if local.ThreadCount != 1 {
		t.Fatalf("threadCount=%d, want 1 (imported copy must not be counted)", local.ThreadCount)
	}
	var thread struct {
		Items []MailMessage `json:"items"`
	}
	if code := admin.do("GET", "/api/mail/messages/"+localID+"/thread", nil, &thread); code != http.StatusOK {
		t.Fatalf("thread code=%d", code)
	}
	if len(thread.Items) != local.ThreadCount {
		t.Fatalf("thread endpoint returned %d items but list threadCount=%d", len(thread.Items), local.ThreadCount)
	}
}
