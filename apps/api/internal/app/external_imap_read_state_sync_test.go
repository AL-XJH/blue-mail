package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

// externalReadSyncClient 记录批量已读写远端调用，并能返回预设的未读集合。
// 嵌入 externalIMAPSyncTestClient 复用其它方法；sync_read_state 关闭时
// 这些调用必须一次都不发生。
type externalReadSyncClient struct {
	externalIMAPSyncTestClient
	reads     []externalReadSyncCall
	unseen    imap.UIDSet
	unseenN   int
	readErr   error
	unseenErr error
}

type externalReadSyncCall struct {
	Folder string
	UIDs   []uint32
	Read   bool
}

func (c *externalReadSyncClient) SetReadMany(_ context.Context, folder string, uids []uint32, read bool) error {
	if c.readErr != nil {
		return c.readErr
	}
	c.reads = append(c.reads, externalReadSyncCall{Folder: folder, UIDs: append([]uint32(nil), uids...), Read: read})
	return nil
}

func (c *externalReadSyncClient) FetchUnseenUIDs(context.Context, string) (imap.UIDSet, error) {
	c.unseenN++
	if c.unseenErr != nil {
		return nil, c.unseenErr
	}
	return c.unseen, nil
}

type externalReadSyncFactory struct {
	opens  int
	client *externalReadSyncClient
}

func (f *externalReadSyncFactory) openExternalIMAPClient(context.Context, externalIMAPAccountRecord) (externalIMAPClient, error) {
	f.opens++
	return f.client, nil
}

func newExternalReadSyncTestApp(t *testing.T) (*App, *httptest.Server, *testClient) {
	t.Helper()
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
	t.Cleanup(ts.Close)
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	return a, ts, admin
}

// seedExternalReadSyncAccount 建一个本地存储模式的账号 + INBOX 镜像文件夹，
// 每封邮件写一条映射。返回账号 ID 与镜像文件夹 ID。
func seedExternalReadSyncAccount(t *testing.T, a *App, mailboxID, userID string, syncRead bool, uids []uint32) (string, string, []string) {
	t.Helper()
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_read_sync_" + newID("t")
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, userID, mailboxID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, boolInt(syncRead), 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	folderID, err := a.ensureFolder(ctx, mailboxID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, accountID, "INBOX", folderID, 7, 100, now, now, now); err != nil {
		t.Fatal(err)
	}
	a.saveExternalIMAPFolderSnapshot(ctx, accountID, []externalIMAPRemoteFolder{{Name: "INBOX", Role: "Inbox"}})
	ids := make([]string, 0, len(uids))
	for i, uid := range uids {
		msgID := "<read-sync-" + newID("m") + "@example.test>"
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID:  mailboxID,
			FolderID:   folderID,
			MessageUID: newID("uid"),
			MessageID:  msgID,
			Subject:    "imported " + string(rune('a'+i)),
			From:       "sender@example.test",
			To:         []string{"admin@blue-mail.local"},
			SentAt:     a.now(),
			ReceivedAt: a.now(),
			Snippet:    "synthetic",
			BodyText:   "synthetic",
			IsRead:     false,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 7, uid, msgID, id, 0, now, now); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return accountID, folderID, ids
}

func mappingRead(t *testing.T, a *App, messageID string) int {
	t.Helper()
	var read int
	if err := a.db.QueryRow(`SELECT is_read FROM external_imap_messages WHERE local_message_id=?`, messageID).Scan(&read); err != nil {
		t.Fatalf("mapping read query %q: %T %+v", messageID, err, err)
	}
	return read
}

func localRead(t *testing.T, a *App, messageID string) int {
	t.Helper()
	var read int
	if err := a.db.QueryRow(`SELECT is_read FROM messages WHERE id=?`, messageID).Scan(&read); err != nil {
		t.Fatalf("local read query %q: %T %+v", messageID, err, err)
	}
	return read
}

// 本地存储模式下网页标记已读：接口只改本地是旧行为，手机上永远看不到。
func TestMarkReadSyncsSeenToExternalMailbox(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	_, _, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{41})
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{}}
	a.externalIMAP = factory

	var resp struct {
		OK   bool `json:"ok"`
		Read bool `json:"read"`
	}
	if code := admin.do("POST", "/api/mail/messages/"+ids[0]+"/mark-read", map[string]bool{"read": true}, &resp); code != http.StatusOK || !resp.Read {
		t.Fatalf("mark-read code=%d resp=%+v", code, resp)
	}
	if factory.opens != 1 {
		t.Fatalf("mark-read opened %d IMAP connections, want 1", factory.opens)
	}
	calls := factory.client.reads
	if len(calls) != 1 || calls[0].Folder != "INBOX" || len(calls[0].UIDs) != 1 || calls[0].UIDs[0] != 41 || !calls[0].Read {
		t.Fatalf("remote read calls=%+v, want INBOX uid 41 read=true", calls)
	}
	if got := mappingRead(t, a, ids[0]); got != 1 {
		t.Fatalf("mapping is_read=%d, want 1", got)
	}
	if got := localRead(t, a, ids[0]); got != 1 {
		t.Fatalf("local is_read=%d, want 1", got)
	}

	// 标回未读同样要推远端，映射一起回到 0。
	if code := admin.do("POST", "/api/mail/messages/"+ids[0]+"/mark-read", map[string]bool{"read": false}, nil); code != http.StatusOK {
		t.Fatalf("mark unread code=%d", code)
	}
	if len(factory.client.reads) != 2 || factory.client.reads[1].Read {
		t.Fatalf("remote read calls=%+v, want second call read=false", factory.client.reads)
	}
	if got := mappingRead(t, a, ids[0]); got != 0 {
		t.Fatalf("mapping is_read=%d, want 0 after unread", got)
	}
}

// 批量标记已读必须合并成一条连接、一条 STORE；逐封开会超时，用户重试会
// 让后续操作落到不同的远端状态上。
func TestBulkReadSyncsSeenWithOneConnection(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	_, _, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{51, 52, 53})
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{}}
	a.externalIMAP = factory

	var resp struct {
		Updated int      `json:"updated"`
		Failed  []string `json:"failed"`
	}
	code := admin.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": ids, "action": "read"}, &resp)
	if code != http.StatusOK || resp.Updated != 3 || len(resp.Failed) != 0 {
		t.Fatalf("bulk read code=%d resp=%+v", code, resp)
	}
	if factory.opens != 1 {
		t.Fatalf("bulk read opened %d IMAP connections, want 1", factory.opens)
	}
	if len(factory.client.reads) != 1 || len(factory.client.reads[0].UIDs) != 3 || !factory.client.reads[0].Read {
		t.Fatalf("remote read calls=%+v, want one call with three UIDs", factory.client.reads)
	}
	for _, id := range ids {
		if got := mappingRead(t, a, id); got != 1 {
			t.Fatalf("mapping %s is_read=%d, want 1", id, got)
		}
	}
}

func TestExternalIMAPReadMappingRepairUsesOneBatchUpdate(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	uids := make([]uint32, 100)
	for i := range uids {
		uids[i] = uint32(i + 1)
	}
	accountID, folderID, _ := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, uids)
	if _, err := a.db.Exec(`UPDATE messages SET is_read=1,updated_at=? WHERE folder_id=?`, messageTimestamp(a.now().Add(-externalIMAPLocalReadGuard-time.Minute)), folderID); err != nil {
		t.Fatal(err)
	}
	calls := countDeliverySQL(t, a)
	calls.Store(0)
	client := &externalReadSyncClient{unseen: imap.UIDSet{}}
	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{
		ID: accountID, MailboxID: mailbox.ID, StorageMode: externalIMAPStorageLocal, SyncReadState: true,
	}}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	changed, err := a.reconcileExternalIMAPFlags(t.Context(), account, client, folder, folderID)
	if err != nil || changed != 0 || calls.Load() != 2 {
		t.Fatalf("changed=%d queries=%d err=%v, want 0 changed and one select/update", changed, calls.Load(), err)
	}
	var repaired int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_messages WHERE account_id=? AND is_read=1`, accountID).Scan(&repaired); err != nil || repaired != len(uids) {
		t.Fatalf("repaired mapping rows=%d err=%v, want %d", repaired, err, len(uids))
	}
}

// 「全部已读」走的是 markFolderRead（直接改 SQL，不经过 applyMessageRead），
// 这条路径也要推远端，否则按钮只改了自己这一侧。
func TestReadAllSyncsSeenToExternalMailbox(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	_, folderID, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{61, 62})
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{}}
	a.externalIMAP = factory

	var folderName string
	if err := a.db.QueryRow(`SELECT name FROM folders WHERE id=?`, folderID).Scan(&folderName); err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Updated   int `json:"updated"`
		Remaining int `json:"remaining"`
	}
	if code := admin.do("POST", "/api/mail/read-all", map[string]string{"mailboxId": mailbox.ID, "folder": folderName}, &resp); code != http.StatusOK || resp.Updated != 2 {
		t.Fatalf("read-all code=%d resp=%+v", code, resp)
	}
	if factory.opens != 1 {
		t.Fatalf("read-all opened %d IMAP connections, want 1", factory.opens)
	}
	if len(factory.client.reads) != 1 || len(factory.client.reads[0].UIDs) != 2 {
		t.Fatalf("remote read calls=%+v, want one call with two UIDs", factory.client.reads)
	}
	for _, id := range ids {
		if got := mappingRead(t, a, id); got != 1 {
			t.Fatalf("mapping %s is_read=%d, want 1", id, got)
		}
	}
}

// 关掉「同步已读状态」的账号不能被远端写入；本地状态照旧。
func TestMarkReadSkipsRemoteWhenSyncReadStateDisabled(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	_, _, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, false, []uint32{71})
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{}}
	a.externalIMAP = factory

	if code := admin.do("POST", "/api/mail/messages/"+ids[0]+"/mark-read", map[string]bool{"read": true}, nil); code != http.StatusOK {
		t.Fatalf("mark-read code=%d", code)
	}
	if factory.opens != 0 || len(factory.client.reads) != 0 {
		t.Fatalf("sync disabled but remote touched: opens=%d calls=%+v", factory.opens, factory.client.reads)
	}
	if got := localRead(t, a, ids[0]); got != 1 {
		t.Fatalf("local is_read=%d, want 1", got)
	}
}

// 手机/其它客户端读过的邮件，同步要把本地改成已读；本地刚改过的状态先别
// 覆盖（给推远端留时间），避免「刚点已读又变未读」。
func TestExternalIMAPSyncAdoptsRemoteReadState(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID, folderID, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{81, 82, 83, 84})
	ctx := context.Background()
	old := a.now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`UPDATE messages SET updated_at=? WHERE id IN (?,?,?)`, old, ids[0], ids[1], ids[3]); err != nil {
		t.Fatal(err)
	}
	// 82 本地已读，远端未读；83 本地已读、刚改过且远端未读；84 两边都
	// 已读但映射还是旧值 0（历史网页标记已读没回写映射）。
	if _, err := a.db.Exec(`UPDATE messages SET is_read=1 WHERE id IN (?,?,?)`, ids[1], ids[2], ids[3]); err != nil {
		t.Fatal(err)
	}
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{unseen: imap.UIDSetNum(82, 83)}}
	client := factory.client
	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{
		ID: accountID, UserID: user.ID, MailboxID: mailbox.ID, Username: "remote@example.test",
		StorageMode: externalIMAPStorageLocal, SyncReadState: true,
	}}
	if _, _, _, err := a.syncExternalIMAPFolder(ctx, account, client, externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}); err != nil {
		t.Fatalf("sync folder: %v", err)
	}
	if client.unseenN != 1 {
		t.Fatalf("FetchUnseenUIDs calls=%d, want 1", client.unseenN)
	}
	// 81：远端已读（不在 unseen）→ 本地变已读，映射同步。
	if got := localRead(t, a, ids[0]); got != 1 {
		t.Fatalf("message 81 local is_read=%d, want 1", got)
	}
	if got := mappingRead(t, a, ids[0]); got != 1 {
		t.Fatalf("message 81 mapping is_read=%d, want 1", got)
	}
	// 82：远端未读 → 本地变未读。
	if got := localRead(t, a, ids[1]); got != 0 {
		t.Fatalf("message 82 local is_read=%d, want 0", got)
	}
	if got := mappingRead(t, a, ids[1]); got != 0 {
		t.Fatalf("message 82 mapping is_read=%d, want 0", got)
	}
	// 83：本地刚改过，守卫窗口内不覆盖。
	if got := localRead(t, a, ids[2]); got != 1 {
		t.Fatalf("recent local read change was overwritten: is_read=%d, want 1", got)
	}
	// 84：本地与远端都已读，映射行要收敛到 1（只改映射，不动本地）。
	if got := localRead(t, a, ids[3]); got != 1 {
		t.Fatalf("message 84 local is_read=%d, want 1", got)
	}
	if got := mappingRead(t, a, ids[3]); got != 1 {
		t.Fatalf("message 84 mapping is_read=%d, want 1 after convergence", got)
	}
	_ = folderID
}

// 关掉同步的账号连 SEARCH UNSEEN 都不该发。
func TestExternalIMAPSyncSkipsReadReconcileWhenDisabled(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID, _, _ := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, false, []uint32{91})
	client := &externalReadSyncClient{unseen: imap.UIDSetNum(91)}
	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{
		ID: accountID, UserID: user.ID, MailboxID: mailbox.ID, Username: "remote@example.test",
		StorageMode: externalIMAPStorageLocal, SyncReadState: false,
	}}
	if _, _, _, err := a.syncExternalIMAPFolder(context.Background(), account, client, externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}); err != nil {
		t.Fatalf("sync folder: %v", err)
	}
	if client.unseenN != 0 {
		t.Fatalf("FetchUnseenUIDs called %d times with sync disabled", client.unseenN)
	}
}

type externalIMAPFlagChangeClient struct {
	externalReadSyncClient
	duringSearch func()
	starErr      error
}

func (c *externalIMAPFlagChangeClient) FetchUnseenUIDs(context.Context, string) (imap.UIDSet, error) {
	if c.duringSearch != nil {
		c.duringSearch()
	}
	return imap.UIDSet{}, nil
}

func (c *externalIMAPFlagChangeClient) FetchFlaggedUIDs(context.Context, string) (imap.UIDSet, error) {
	return imap.UIDSetNum(41), c.starErr
}

func TestExternalIMAPFlagMappingKeepsGenerationsSeparate(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	id, local, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41})
	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: id, MailboxID: mb.ID, StorageMode: externalIMAPStorageLocal, SyncReadState: true}}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	if _, err := a.db.Exec("UPDATE messages SET is_read=1,is_starred=1,updated_at=? WHERE id=?", queueTimestamp(a.now().Add(-time.Hour)), ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,is_starred,created_at,updated_at) SELECT account_id,remote_folder,8,uid,message_id,local_message_id,0,0,created_at,updated_at FROM external_imap_messages WHERE account_id=? AND uid_validity=7", id); err != nil {
		t.Fatal(err)
	}
	client := &externalIMAPFlagChangeClient{}
	if n, err := a.reconcileExternalIMAPFlags(t.Context(), account, client, folder, local); err != nil || n != 0 {
		t.Fatalf("read changed=%d err=%v", n, err)
	}
	for validity, want := range map[int]int{7: 1, 8: 0} {
		var read, star int
		if err := a.db.QueryRow("SELECT is_read,is_starred FROM external_imap_messages WHERE account_id=? AND uid_validity=? AND uid=41", id, validity).Scan(&read, &star); err != nil || read != want || star != want {
			t.Errorf("uidvalidity=%d read=%d star=%d want=%d err=%v", validity, read, star, want, err)
		}
	}
}

func TestExternalIMAPFlagSearchRechecksLocalState(t *testing.T) {
	for _, change := range []string{"renumber", "local edit"} {
		t.Run(change, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			user, mb := defaultAdminUserAndMailbox(t, a)
			id, local, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41})
			account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: id, MailboxID: mb.ID, StorageMode: externalIMAPStorageLocal, SyncReadState: true}}
			folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
			if _, err := a.db.Exec("UPDATE messages SET updated_at=? WHERE id=?", queueTimestamp(a.now().Add(-time.Hour)), ids[0]); err != nil {
				t.Fatal(err)
			}
			client := &externalIMAPFlagChangeClient{duringSearch: func() {
				if change == "local edit" {
					if _, err := a.db.Exec("UPDATE messages SET is_read=0,updated_at=? WHERE id=?", queueTimestamp(a.now()), ids[0]); err != nil {
						t.Fatal(err)
					}
					return
				}
				if _, err := a.db.Exec("UPDATE external_imap_folder_states SET uid_validity=8 WHERE account_id=?", id); err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.Exec("UPDATE external_imap_messages SET uid_validity=8 WHERE account_id=?", id); err != nil {
					t.Fatal(err)
				}
			}}
			n, err := a.reconcileExternalIMAPFlags(t.Context(), account, client, folder, local)
			if err != nil || n != 0 || localRead(t, a, ids[0]) != 0 || mappingRead(t, a, ids[0]) != 0 {
				t.Fatalf("stale search changed=%d local=%d mapping=%d err=%v", n, localRead(t, a, ids[0]), mappingRead(t, a, ids[0]), err)
			}
		})
	}
}

func TestExternalIMAPSyncBothFlagsInOnePass(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	id, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41, 42})
	if _, err := a.db.Exec("UPDATE messages SET updated_at=? WHERE id=?", queueTimestamp(a.now().Add(-time.Hour)), ids[0]); err != nil {
		t.Fatal(err)
	}
	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: id, MailboxID: mb.ID, Name: "Gmail", StorageMode: externalIMAPStorageLocal, SyncReadState: true}}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	client := &externalIMAPFlagChangeClient{}
	syncFolder := func() {
		t.Helper()
		calls.Store(0)
		if _, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil {
			t.Fatal(err)
		}
	}
	syncFolder()
	for i, message := range ids {
		var read, star, remoteRead, remoteStar int
		want := 1 - i
		err := a.db.QueryRow("SELECT m.is_read,m.is_starred,em.is_read,em.is_starred FROM messages m JOIN external_imap_messages em ON m.id=em.local_message_id WHERE m.id=?", message).Scan(&read, &star, &remoteRead, &remoteStar)
		if err != nil || read != want || star != want || remoteRead != want || remoteStar != want {
			t.Errorf("uid %d local=(%d,%d) mapping=(%d,%d) want=%d err=%v", 41+i, read, star, remoteRead, remoteStar, want, err)
		}
	}
	syncFolder()
	if n := calls.Load(); n != 4 {
		t.Errorf("unchanged sync SQL=%d want 3 folder operations and one flag lookup", n)
	}
}

func TestExternalIMAPFlagSearchPartialFailure(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	id, local, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{42})
	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: id, MailboxID: mb.ID, StorageMode: externalIMAPStorageLocal, SyncReadState: true}}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	if _, err := a.db.Exec("UPDATE messages SET updated_at=?,is_starred=1 WHERE id=?", queueTimestamp(a.now().Add(-time.Hour)), ids[0]); err != nil {
		t.Fatal(err)
	}
	for i, cause := range []error{errExternalIMAPUIDChanged, errors.New("flagged search unavailable")} {
		client := &externalIMAPFlagChangeClient{starErr: cause}
		n, err := a.reconcileExternalIMAPFlags(t.Context(), account, client, folder, local)
		if !errors.Is(err, cause) || n != i || localRead(t, a, ids[0]) != i || mappingRead(t, a, ids[0]) != i {
			t.Fatalf("cause=%v changed=%d err=%v", cause, n, err)
		}
		var star int
		if err := a.db.QueryRow("SELECT is_starred FROM messages WHERE id=?", ids[0]).Scan(&star); err != nil || star != 1 {
			t.Fatalf("star=%d err=%v", star, err)
		}
	}
}

func TestExternalIMAPStarRequiresAccountMapping(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	first, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{1})
	second, _, other := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{2})
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{}}
	a.externalIMAP = factory
	star := func(account, id string, want int) {
		t.Helper()
		if code := admin.do("POST", "/api/mail/external-accounts/"+account+"/messages/"+id+"/star", map[string]bool{"starred": true}, nil); code != want {
			t.Errorf("star %s via %s returned %d, want %d", id, account, code, want)
		}
	}
	star(first, other[0], http.StatusNotFound)
	star(second, ids[0], http.StatusNotFound)
	var starred int
	if err := a.db.QueryRow("SELECT SUM(is_starred) FROM messages WHERE id IN (?,?)", ids[0], other[0]).Scan(&starred); err != nil || starred != 0 || factory.opens != 0 {
		t.Fatalf("cross-account changes=%d connections=%d err=%v", starred, factory.opens, err)
	}
	star(first, ids[0], http.StatusOK)
	if err := a.db.QueryRow("SELECT is_starred FROM messages WHERE id=?", ids[0]).Scan(&starred); err != nil || starred != 1 || factory.opens != 1 {
		t.Fatalf("own changes=%d connections=%d err=%v", starred, factory.opens, err)
	}
}

func TestExternalIMAPLocalReadSyncsAllCurrentLabelsOnce(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	account, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41})
	other, _, _ := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, nil)
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{}}
	a.externalIMAP = factory
	for _, tc := range []struct {
		account, folder string
		validity, uid   int
	}{
		{account, "All Mail", 12, 17}, {account, "INBOX", 6, 23}, {other, "INBOX", 7, 33},
	} {
		if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,is_starred,created_at,updated_at)
 SELECT ?,?,?,?,message_id,local_message_id,0,0,created_at,updated_at FROM external_imap_messages WHERE account_id=? AND uid=41`, tc.account, tc.folder, tc.validity, tc.uid, account); err != nil {
			t.Fatal(err)
		}
	}
	var previous int
	for i := 0; i < 2; i++ {
		factory.client.reads = nil
		var result struct{ Read, RemoteSynced bool }
		if code := admin.do("POST", "/api/mail/external-accounts/"+account+"/messages/"+ids[0]+"/mark-read", map[string]bool{"read": true}, &result); code != 200 || !result.Read || !result.RemoteSynced {
			t.Fatalf("code=%d result=%+v", code, result)
		}
		want := map[string]uint32{"All Mail": 17, "INBOX": 41}
		for _, call := range factory.client.reads {
			if !call.Read || len(call.UIDs) != 1 || call.UIDs[0] != want[call.Folder] {
				t.Fatalf("unexpected remote write %+v", call)
			}
			delete(want, call.Folder)
		}
		if len(want) != 0 || factory.opens != i+1 {
			t.Fatalf("missing=%v connections=%d", want, factory.opens)
		}
		var seq, n int
		if err := a.db.QueryRow("SELECT imap_modseq FROM messages WHERE id=?", ids[0]).Scan(&seq); err != nil || seq <= 0 || i > 0 && seq != previous {
			t.Fatalf("modseq=%d previous=%d err=%v", seq, previous, err)
		}
		previous = seq
		if err := a.db.QueryRow("SELECT SUM(is_read) FROM external_imap_messages WHERE local_message_id=?", ids[0]).Scan(&n); err != nil || n != 2 {
			t.Fatalf("synced=%d err=%v", n, err)
		}
	}
}

func TestExternalIMAPLocalFlagsRecheckMappingUnderLock(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{}}
	a.externalIMAP = factory
	for _, tc := range []struct {
		name, body string
		handle     http.HandlerFunc
	}{
		{"read", `{"read":true}`, a.handleExternalIMAPMarkRead},
		{"star", `{"starred":true}`, a.handleExternalIMAPStar},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{11})
			id := ids[0]
			before, err := a.maildirMessageState(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			call := func(body string) int {
				rt := chi.NewRouteContext()
				rt.URLParams.Add("id", account)
				rt.URLParams.Add("remoteId", id)
				ctx := context.WithValue(context.WithValue(t.Context(), userContextKey, user), chi.RouteCtxKey, rt)
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body))
				rec := httptest.NewRecorder()
				tc.handle(rec, req)
				return rec.Code
			}
			for _, bad := range []string{"null", strings.Replace(tc.body, "true", "null", 1), tc.body + "{}", strings.TrimSuffix(tc.body, "}") + "," + tc.body[1:]} {
				if code := call(bad); code != 400 {
					t.Fatalf("malformed body %q status=%d", bad, code)
				}
			}
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			done := make(chan int, 1)
			go func() { done <- call(tc.body) }()
			waitForMaildirLockWaiters(t, a, id, 1)
			if _, err := a.db.Exec("UPDATE external_imap_folder_states SET uid_validity=8 WHERE account_id=?", account); err != nil {
				t.Fatal(err)
			}
			unlock()
			if code := <-done; code != 404 {
				t.Fatalf("stale request status=%d", code)
			}
			if after, err := a.maildirMessageState(t.Context(), id); err != nil || after != before || factory.opens != 0 {
				t.Fatalf("stale write: before=%+v after=%+v opens=%d err=%v", before, after, factory.opens, err)
			}
		})
	}
}

func TestExternalIMAPReadMappingFailureIsNotReportedAsSynced(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	account, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41})
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{}}
	a.externalIMAP = factory
	if _, err := a.db.Exec(`CREATE TRIGGER reject_mapping BEFORE UPDATE OF is_read ON external_imap_messages
 BEGIN SELECT RAISE(ABORT, 'mapping unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{false, true} {
		var result struct{ Read, RemoteSynced bool }
		if code := admin.do("POST", "/api/mail/external-accounts/"+account+"/messages/"+ids[0]+"/mark-read", map[string]bool{"read": true}, &result); code != 200 || !result.Read || result.RemoteSynced != want {
			t.Fatalf("code=%d result=%+v want remoteSynced=%v", code, result, want)
		}
		if localRead(t, a, ids[0]) != 1 || mappingRead(t, a, ids[0]) != boolInt(want) || len(factory.client.reads) != 1+boolInt(want) {
			t.Fatal("wrong local, mapping or remote progress")
		}
		if !want {
			if _, err := a.db.Exec("DROP TRIGGER reject_mapping"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestExternalIMAPFlagReconcileRechecksSnapshotAfterLock(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	for _, tc := range []struct{ name, query string }{
		{"local edit", "UPDATE messages SET updated_at=? WHERE id=?"},
		{"remapped UID", "UPDATE external_imap_messages SET updated_at=?,uid=42 WHERE local_message_id=?"},
		{"replaced UIDVALIDITY", `UPDATE external_imap_folder_states SET updated_at=?,uid_validity=8
 WHERE remote_folder='INBOX' AND account_id=(SELECT account_id FROM external_imap_messages WHERE local_message_id=?)`},
		{"rebound mirror", `UPDATE external_imap_folder_states SET updated_at=?,local_folder_id=''
 WHERE remote_folder='INBOX' AND account_id=(SELECT account_id FROM external_imap_messages WHERE local_message_id=?)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accountID, folderID, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41})
			id := ids[0]
			if _, err := a.db.Exec("UPDATE messages SET updated_at=? WHERE id=?", queueTimestamp(a.now().Add(-time.Hour)), id); err != nil {
				t.Fatal(err)
			}
			account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: accountID, MailboxID: mb.ID, StorageMode: externalIMAPStorageLocal, SyncReadState: true}}
			folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
			ctx := context.WithValue(t.Context(), externalIMAPMirrorKey{accountID, folder.Name}, externalIMAPMirrorSnapshot{localID: folderID, present: true})
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			done := make(chan struct{})
			defer func() {
				unlock()
				<-done
			}()
			var changed int
			var err error
			go func() {
				defer close(done)
				changed, err = a.reconcileExternalIMAPFlags(ctx, account, &externalIMAPFlagChangeClient{}, folder, folderID)
			}()
			waitForMaildirLockWaiters(t, a, id, 1)
			if _, err := a.db.Exec(tc.query, queueTimestamp(a.now()), id); err != nil {
				t.Fatal(err)
			}
			unlock()
			<-done
			state, loadErr := a.maildirMessageState(t.Context(), id)
			if err != nil || changed != 0 || loadErr != nil || state.IsRead || state.IsStarred {
				t.Fatalf("stale search changed=%d read=%t starred=%t errors=%v/%v", changed, state.IsRead, state.IsStarred, err, loadErr)
			}
			var mappedRead, mappedStar int
			if err := a.db.QueryRow("SELECT is_read,is_starred FROM external_imap_messages WHERE local_message_id=?", id).Scan(&mappedRead, &mappedStar); err != nil || mappedRead != 0 || mappedStar != 0 {
				t.Fatalf("stale search changed mapping read=%d starred=%d err=%v", mappedRead, mappedStar, err)
			}
		})
	}
}

type externalIMAPRunFlagClient struct{ externalIMAPFlagChangeClient }

func (*externalIMAPRunFlagClient) ListFolders(context.Context) ([]externalIMAPRemoteFolder, error) {
	return []externalIMAPRemoteFolder{{Name: "INBOX", UIDValidity: 7}}, nil
}

func TestExternalIMAPFlagFailuresReachRunHistory(t *testing.T) {
	for _, stage := range []string{"search", "local", "mapping"} {
		t.Run(stage, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			user, mb := defaultAdminUserAndMailbox(t, a)
			id, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41, 42})
			if _, err := a.db.Exec("UPDATE messages SET updated_at=? WHERE id IN (?,?)", queueTimestamp(a.now().Add(-time.Hour)), ids[0], ids[1]); err != nil {
				t.Fatal(err)
			}
			client := &externalIMAPRunFlagClient{}
			client.items = uidValidityRescanItems("flag-run", 101, 7, 1)
			a.externalIMAP = &externalIMAPWorkerTestFactory{client: client}
			switch stage {
			case "search":
				client.starErr = errors.New("private diagnostic")
			case "local", "mapping":
				table := "messages"
				predicate := "OLD.id='" + ids[0] + "'"
				if stage == "mapping" {
					table = "external_imap_messages"
					predicate = "OLD.uid=41"
				}
				if _, err := a.db.Exec("CREATE TRIGGER reject_flags BEFORE UPDATE OF is_read ON " + table + " WHEN " + predicate + " BEGIN SELECT RAISE(ABORT,'private diagnostic'); END"); err != nil {
					t.Fatal(err)
				}
			}
			run, err := a.syncExternalIMAPAccount(t.Context(), id)
			if err == nil || run.Status != "partial" || run.Failed != 1 || run.Imported != 1 {
				t.Errorf("run status=%s failures=%d imports=%d err=%v", run.Status, run.Failed, run.Imported, err)
			}
			var status, accountStatus, reason, accountReason string
			var lastUID int
			if err := a.db.QueryRow("SELECT r.status,a.last_status,r.error,a.last_error,s.last_uid FROM external_imap_sync_runs r JOIN external_imap_accounts a ON a.id=r.account_id JOIN external_imap_folder_states s ON s.account_id=a.id WHERE r.id=?", run.ID).Scan(&status, &accountStatus, &reason, &accountReason, &lastUID); err != nil {
				t.Fatal(err)
			}
			if status != "partial" || accountStatus != status || reason == "" || reason != accountReason || strings.Contains(reason, "private diagnostic") || lastUID != 101 {
				t.Fatalf("history=%s account=%s reason=%q accountReason=%q cursor=%d", status, accountStatus, reason, accountReason, lastUID)
			}
			if localRead(t, a, ids[1]) != 1 || localRead(t, a, ids[0]) != boolInt(stage != "local") {
				t.Fatal("successful flag changes were lost")
			}
			if stage != "search" {
				if _, err := a.db.Exec("DROP TRIGGER reject_flags"); err != nil {
					t.Fatal(err)
				}
			}
			client.starErr = nil
			later := a.now().Add(time.Hour)
			a.setNow(func() time.Time { return later })
			run, err = a.syncExternalIMAPAccount(t.Context(), id)
			if err != nil || run.Status != "ok" || run.Imported != 0 || mappingRead(t, a, ids[0]) != 1 || mappingRead(t, a, ids[1]) != 1 {
				t.Fatalf("recovery status=%s imports=%d err=%v", run.Status, run.Imported, err)
			}
		})
	}
}

type externalStarSyncClient struct {
	externalIMAPSyncTestClient
	reject string
	calls  map[string]uint32
}

func (c *externalStarSyncClient) SetStarredMany(_ context.Context, folder string, uids []uint32, starred bool) error {
	if len(uids) != 1 {
		return errors.New("expected a single UID per label")
	}
	c.calls[folder] = uids[0]
	if folder == c.reject {
		return errors.New("remote store failed")
	}
	return nil
}

func TestExternalIMAPStarReportsRemoteProgress(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	account, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, false, []uint32{41})
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,is_starred,created_at,updated_at)
 SELECT account_id,'Archive',2,17,message_id,local_message_id,0,0,created_at,updated_at FROM external_imap_messages WHERE account_id=?`, account); err != nil {
		t.Fatal(err)
	}
	client := &externalStarSyncClient{reject: "Archive"}
	a.externalIMAP = remoteAttachmentTestFactory{client: client}
	star := func(id string, value, want bool) {
		t.Helper()
		client.calls = map[string]uint32{}
		var result struct {
			OK, Starred  bool
			RemoteSynced *bool
		}
		code := admin.do("POST", "/api/mail/external-accounts/"+account+"/messages/"+id+"/star", map[string]bool{"starred": value}, &result)
		if code != 200 || !result.OK || result.Starred != value || result.RemoteSynced == nil || *result.RemoteSynced != want {
			t.Fatalf("status=%d ok=%v starred=%v remoteSynced=%v want=%v", code, result.OK, result.Starred, result.RemoteSynced, want)
		}
	}
	check := func(value, want bool, mapped int) {
		t.Helper()
		star(ids[0], value, want)
		var local, total int
		err := a.db.QueryRow("SELECT m.is_starred,SUM(em.is_starred) FROM messages m JOIN external_imap_messages em ON em.local_message_id=m.id WHERE m.id=? GROUP BY m.is_starred", ids[0]).Scan(&local, &total)
		if err != nil || local != boolInt(value) || total != mapped || len(client.calls) != 2 || client.calls["INBOX"] != 41 || client.calls["Archive"] != 17 {
			t.Fatalf("local=%d mappings=%d calls=%v err=%v", local, total, client.calls, err)
		}
	}
	check(true, false, 1)
	client.reject = ""
	check(true, true, 2)
	if _, err := a.db.Exec("CREATE TRIGGER reject_star BEFORE UPDATE OF is_starred ON external_imap_messages BEGIN SELECT RAISE(ABORT, 'mapping unavailable'); END"); err != nil {
		t.Fatal(err)
	}
	check(false, false, 2)
	if _, err := a.db.Exec("DROP TRIGGER reject_star"); err != nil {
		t.Fatal(err)
	}
	check(false, true, 0)
	if _, err := a.db.Exec("UPDATE external_imap_accounts SET storage_mode=? WHERE id=?", externalIMAPStorageRemote, account); err != nil {
		t.Fatal(err)
	}
	star(encodeExternalRemoteID("INBOX", 52), true, true)
	if len(client.calls) != 1 || client.calls["INBOX"] != 52 {
		t.Fatalf("direct writes=%v", client.calls)
	}
}

type externalIMAPInterleavedStore struct {
	externalIMAPSyncTestClient
	onStore func() error
}

func (c *externalIMAPInterleavedStore) SetReadMany(context.Context, string, []uint32, bool) error {
	return c.onStore()
}
func (c *externalIMAPInterleavedStore) SetStarredMany(context.Context, string, []uint32, bool) error {
	return c.onStore()
}

func TestExternalIMAPFlagReceiptChecksMappingPairs(t *testing.T) {
	for _, op := range []string{"read", "star"} {
		for _, change := range []string{"swapped", "generation"} {
			t.Run(op+"/"+change, func(t *testing.T) {
				a := newTestApp(t)
				stopTestWorkers(a)
				user, mb := defaultAdminUserAndMailbox(t, a)
				account, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41, 42, 43})
				called := false
				a.externalIMAP = remoteAttachmentTestFactory{client: &externalIMAPInterleavedStore{onStore: func() error {
					called = true
					if change == "generation" {
						_, err := a.db.Exec("UPDATE external_imap_folder_states SET uid_validity=8 WHERE account_id=?", account)
						return err
					}
					// 两个本地 ID 仍属于同批请求，但都已指向另一个 UID。第三个映射未变。
					_, err := a.db.Exec("UPDATE external_imap_messages SET local_message_id=CASE uid WHEN 41 THEN ? ELSE ? END WHERE account_id=? AND uid IN (41,42)", ids[1], ids[0], account)
					return err
				}}}
				var synced bool
				if op == "read" {
					synced = a.syncExternalIMAPReadTargets(t.Context(), ids, true, account)
				} else {
					synced = a.externalIMAPSyncStarStateNow(t.Context(), ids, true, account)
				}
				var stale, stable int
				err := a.db.QueryRow("SELECT SUM(CASE WHEN uid<>43 THEN is_read+is_starred ELSE 0 END),SUM(CASE WHEN uid=43 THEN is_read+is_starred ELSE 0 END) FROM external_imap_messages WHERE account_id=?", account).Scan(&stale, &stable)
				if err != nil || !called || synced || stale != 0 || stable != boolInt(change == "swapped") {
					t.Fatalf("called=%t synced=%t stale=%d stable=%d err=%v", called, synced, stale, stable, err)
				}
			})
		}
	}
}

func TestExternalIMAPFlagDiffRows(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	id, folder, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9})
	// 2、3、4、8 未读，1、5、6 加星。7 的本地已读和 9 的映射星标需单独修复。
	if _, err := a.db.Exec(`UPDATE external_imap_messages SET is_read=uid NOT IN (2,3,4,8),is_starred=uid IN (1,5,6,9) WHERE account_id=?`, id); err != nil {
		t.Fatal(err)
	}
	for i, msg := range ids {
		uid := i + 1
		if _, err := a.db.Exec("UPDATE messages SET is_read=? NOT IN (2,3,4,7,8),is_starred=? IN (1,5,6) WHERE id=?", uid, uid, msg); err != nil {
			t.Fatal(err)
		}
	}
	unseen := imap.UIDSetNum(2, 3, 4, 8)
	stars := imap.UIDSetNum(1, 5, 6)
	check := func(readOK, starOK bool, want string) {
		t.Helper()
		filter, args := externalIMAPFlagDiffSQL(unseen, stars, readOK, starOK)
		query := "SELECT group_concat(uid) FROM (" + a.externalIMAPFlagRowsSQL() + filter + " ORDER BY em.uid)"
		var got string
		err := a.db.QueryRow(query, append([]any{id, "INBOX", folder, mb.ID, 7}, args...)...).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("rows=%s want=%s err=%v", got, want, err)
		}
	}
	check(true, true, "7,9")
	check(true, false, "7")
	check(false, true, "9")
	unseen, stars = nil, nil
	check(true, true, "1,2,3,4,5,6,7,8,9")
	unseen = imap.UIDSetNum(1, 3, 5, 7, 9, 11, 13, 15, 17)
	check(true, false, "1,2,3,4,5,6,7,8,9")
}
