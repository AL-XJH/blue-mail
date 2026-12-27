package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// 真实 IMAP 服务端按 COPYUID 返回的目标 UID 集是升序的（go-imap 的 UIDSetNum
// 也会把请求里的 UID 排序后发出），而批量移动原来按调用方传入顺序
// newUIDs[i] ↔ items[i] 配对。传入顺序不是升序时（bulk 入口是 map 迭代，
// 本来就是随机），映射会挂到别人的新 UID 上，之后单删/单移会操作到另一封信。
type sortedCopyUIDClient struct {
	externalIMAPSyncTestClient
	received         [][]uint32
	beforeMoveReply  func()
	rejectGeneration uint32
	rejected         int
}

func (c *sortedCopyUIDClient) stale(ctx context.Context) bool {
	if c.rejectGeneration != 0 && ctx.Value(externalIMAPUIDValidityKey{}) == c.rejectGeneration {
		c.rejected++
		return true
	}
	return false
}
func (c *sortedCopyUIDClient) MoveMessage(ctx context.Context, _ string, _ uint32, _ string) (uint32, uint32, bool, error) {
	if c.stale(ctx) {
		return 0, 0, false, errExternalIMAPUIDChanged
	}
	if c.beforeMoveReply != nil {
		c.beforeMoveReply()
		return 9000, 1, true, nil
	}
	return 0, 0, false, nil
}

func (c *sortedCopyUIDClient) MoveMessages(ctx context.Context, _ string, uids []uint32, _ string) ([]uint32, uint32, error) {
	if c.stale(ctx) {
		return nil, 0, errExternalIMAPUIDChanged
	}
	if c.beforeMoveReply != nil {
		c.beforeMoveReply()
	}
	c.received = append(c.received, append([]uint32(nil), uids...))
	sorted := append([]uint32(nil), uids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	out := make([]uint32, len(sorted))
	for i := range sorted {
		out[i] = 9000 + uint32(i)
	}
	return out, 1, nil
}

func (c *sortedCopyUIDClient) DeleteMessage(ctx context.Context, _ string, _ uint32) error {
	if c.stale(ctx) {
		return errExternalIMAPUIDChanged
	}
	return nil
}

func (c *sortedCopyUIDClient) DeleteMessages(ctx context.Context, _ string, _ []uint32) error {
	if c.stale(ctx) {
		return errExternalIMAPUIDChanged
	}
	return nil
}

type sortedCopyUIDFactory struct {
	client *sortedCopyUIDClient
}

func (f *sortedCopyUIDFactory) openExternalIMAPClient(context.Context, externalIMAPAccountRecord) (externalIMAPClient, error) {
	return f.client, nil
}

func TestBulkMovePairsDestUIDsBySourceUIDOrder(t *testing.T) {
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
	accountID := "ximap_bulk_move_pairing"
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
			VALUES(?,?,?,?,?,?,?,?)`, accountID, remote, local, 1, 100, now, now, now); err != nil {
			t.Fatal(err)
		}
	}
	a.saveExternalIMAPFolderSnapshot(ctx, accountID, []externalIMAPRemoteFolder{
		{Name: "INBOX", Role: "Inbox"},
		{Name: "Trash", Role: "Trash"},
	})

	// 故意用非升序的 UID（30, 10, 20）构造输入，模拟 bulk 入口的 map 迭代顺序。
	uids := []uint32{30, 10, 20}
	ids := make([]string, 0, len(uids))
	messages := make([]*MailMessage, 0, len(uids))
	for _, uid := range uids {
		messageID := fmt.Sprintf("<bulk-move-pairing-%d@example.test>", uid)
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID:  mailbox.ID,
			FolderID:   inboxID,
			MessageUID: newID("uid"),
			MessageID:  messageID,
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
			VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 1, uid, messageID, id, 1, now, now); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		messages = append(messages, &MailMessage{ID: id, MailboxID: mailbox.ID, FolderID: inboxID, Folder: "外部 · Gmail · 收件箱"})
	}

	factory := &sortedCopyUIDFactory{client: &sortedCopyUIDClient{}}
	a.externalIMAP = factory
	t.Run("remote UIDVALIDITY changed after local lookup", func(t *testing.T) {
		factory.client.rejectGeneration = 1
		defer func() { factory.client.rejectGeneration = 0 }()
		if err := a.externalIMAPDeleteOnServer(ctx, messages[0]); !isExternalIMAPRemoteMutationError(err) {
			t.Fatalf("delete: %v", err)
		}
		if failed := a.externalIMAPDeleteManyOnServer(ctx, messages); len(failed) != len(messages) {
			t.Fatalf("bulk delete: %v", failed)
		}
		if err := a.externalIMAPMoveOnServer(ctx, messages[0], trashID, "Trash"); !isExternalIMAPRemoteMutationError(err) {
			t.Fatalf("move: %v", err)
		}
		if failed := a.externalIMAPMoveManyOnServer(ctx, messages, trashID, "Trash"); len(failed) != len(messages) {
			t.Fatalf("bulk move: %v", failed)
		}
		if factory.client.rejected != 4 {
			t.Fatalf("stale commands rejected: %d", factory.client.rejected)
		}
	})
	if failed := a.externalIMAPMoveManyOnServer(ctx, messages, trashID, "Trash"); len(failed) != 0 {
		t.Fatalf("bulk move failed=%v", failed)
	}
	if len(factory.client.received) != 1 {
		t.Fatalf("MoveMessages calls=%v, want one", factory.client.received)
	}
	// 服务端按升序源 UID 分配 9000,9001,9002：10→9000、20→9001、30→9002。
	sortedUIDs := append([]uint32(nil), uids...)
	sort.Slice(sortedUIDs, func(i, j int) bool { return sortedUIDs[i] < sortedUIDs[j] })
	wantBySource := map[uint32]uint32{}
	for rank, uid := range sortedUIDs {
		wantBySource[uid] = 9000 + uint32(rank)
	}
	for i, uid := range uids {
		var got uint32
		err := a.db.QueryRow(`SELECT uid FROM external_imap_messages WHERE account_id=? AND remote_folder='Trash' AND local_message_id=?`, accountID, ids[i]).Scan(&got)
		if err != nil {
			t.Fatalf("mapping for source uid %d: %v", uid, err)
		}
		if want := wantBySource[uid]; got != want {
			t.Fatalf("source uid %d mapped to dest uid %d, want %d (mappings must follow COPYUID order)", uid, got, want)
		}
	}
}

// 在远端收到 MOVE、返回 COPYUID 前模拟另一个同步任务写入本地映射。
func TestExternalIMAPMoveConcurrentSync(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		for _, scenario := range []string{"reassigned", "occupied", "flags"} {
			t.Run(fmt.Sprintf("bulk=%t/%s", bulk, scenario), func(t *testing.T) {
				a := newTestApp(t)
				stopTestWorkers(a)
				messages := seedIMAPMutationBatch(t, a, 2)
				client := a.externalIMAP.(*sortedCopyUIDFactory).client
				called := false
				client.beforeMoveReply = func() {
					called = true
					query := map[string]string{
						"reassigned": `UPDATE external_imap_messages SET local_message_id='other' WHERE remote_folder='INBOX' AND uid=1`,
						"occupied":   `INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at) VALUES('ximap_uid_batch','Trash',1,9000,'other','2026','2026')`,
						"flags":      `UPDATE external_imap_messages SET is_read=1,is_starred=1 WHERE remote_folder='INBOX' AND uid=1`,
					}[scenario]
					if _, err := a.db.Exec(query); err != nil {
						t.Fatal(err)
					}
				}
				var moveErr error
				if bulk {
					failed := a.externalIMAPMoveManyOnServer(t.Context(), messages, "", "Trash")
					moveErr = failed["msg-1"]
					if err := failed["msg-3"]; err != nil {
						t.Fatalf("independent move: %v", err)
					}
				} else {
					moveErr = a.externalIMAPMoveOnServer(t.Context(), messages[0], "", "Trash")
				}
				if !called {
					t.Fatal("MOVE skipped")
				}
				check := func(folder string, uid int, want string, flags int) {
					t.Helper()
					var id string
					var got int
					err := a.db.QueryRow(`SELECT COALESCE(MAX(local_message_id),''),COALESCE(MAX(is_read+is_starred),0) FROM external_imap_messages WHERE remote_folder=? AND uid=?`, folder, uid).Scan(&id, &got)
					if err != nil || id != want || got != flags {
						t.Errorf("%s/%d id=%q flags=%d want %q/%d err=%v", folder, uid, id, got, want, flags, err)
					}
				}
				switch scenario {
				case "reassigned":
					check("INBOX", 1, "other", 0)
					check("Trash", 9000, "", 0)
				case "occupied":
					check("Trash", 9000, "other", 0)
					check("INBOX", 1, "msg-1", 0)
				case "flags":
					check("Trash", 9000, "msg-1", 2)
					check("INBOX", 1, "", 0)
				}
				if bulk {
					check("Trash", 9001, "msg-3", 0)
				}
				if scenario == "flags" && moveErr != nil || scenario != "flags" && !isExternalIMAPRemoteMutationError(moveErr) {
					t.Errorf("unexpected move result: %v", moveErr)
				}
			})
		}
	}
}
