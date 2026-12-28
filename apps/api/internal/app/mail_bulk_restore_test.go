package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// 批量菜单在垃圾邮件/回收站里必须提供「移出」，后端 action 落到收件箱。
// 以前只有 trash/spam 两个方向，在垃圾邮件里批量「移入垃圾邮件」目标等于
// 当前文件夹，接口返回 200 但什么都没发生。
func TestBulkRestoreActionsMoveMessagesOutOfSpamAndTrash(t *testing.T) {
	dir := newTestDir(t)
	a := newTestAppWithConfig(t, Config{
		Addr:              ":0",
		DBPath:            filepath.Join(dir, "blue-mail.db"),
		DataDir:           filepath.Join(dir, "data"),
		CookieName:        "blue_mail_test",
		SessionTTLHours:   24,
		AdminEmail:        "admin@blue-mail.local",
		AdminPassword:     "ChangeMe123!",
		PublicHostname:    "mail.example.test",
		PublicBaseURL:     "http://localhost:5173",
		AllowInsecureHTTP: true,
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folder := func(name string) string {
		id, err := a.ensureFolder(t.Context(), mailbox.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	inboxID := folder("Inbox")
	spamID := folder("Spam")
	trashID := folder("Trash")
	now := a.now().UTC()
	insert := func(messageID, folderID, subject string) string {
		id, err := a.insertMessage(t.Context(), storedMessage{
			MailboxID: mailbox.ID, FolderID: folderID, MessageUID: newID("uid"),
			MessageID: messageID, Subject: subject,
			From: "sender@example.test", To: []string{mailbox.Address},
			SentAt: now, ReceivedAt: now, BodyText: subject, Snippet: subject,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	spamMessageID := insert("<msg_bulk_spam@example.test>", spamID, "restore from spam")
	trashMessageID := insert("<msg_bulk_trash@example.test>", trashID, "restore from trash")

	run := func(id, action string) {
		var result struct {
			OK      bool     `json:"ok"`
			Updated int      `json:"updated"`
			Failed  []string `json:"failed"`
		}
		if code := admin.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": []string{id}, "action": action}, &result); code != http.StatusOK {
			t.Fatalf("bulk %s code=%d", action, code)
		}
		if result.Updated != 1 || len(result.Failed) != 0 {
			t.Fatalf("bulk %s updated=%d failed=%v", action, result.Updated, result.Failed)
		}
		var gotFolder string
		if err := a.db.QueryRow(`SELECT folder_id FROM messages WHERE id=?`, id).Scan(&gotFolder); err != nil {
			t.Fatalf("load %s: %v", id, err)
		}
		if gotFolder != inboxID {
			t.Fatalf("bulk %s moved %s to folder %q, want inbox %q", action, id, gotFolder, inboxID)
		}
	}
	run(spamMessageID, "notspam")
	run(trashMessageID, "untrash")

	// 归档文件夹里的批量「取消归档」：与单封 toggle 一致回到收件箱。
	archiveID := folder("Archive")
	archivedMessageID := insert("<msg_bulk_archive@example.test>", archiveID, "restore from archive")
	run(archivedMessageID, "unarchive")

	// 目标等于当前文件夹时必须记失败，不能返回 200 假成功。
	inboxMessageID := insert("<msg_bulk_inbox@example.test>", inboxID, "already archived")
	var archived struct {
		OK      bool     `json:"ok"`
		Updated int      `json:"updated"`
		Failed  []string `json:"failed"`
		Error   string   `json:"error"`
	}
	if code := admin.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": []string{inboxMessageID}, "action": "archive"}, &archived); code != http.StatusOK {
		t.Fatalf("bulk archive code=%d", code)
	}
	if archived.Updated != 1 || len(archived.Failed) != 0 {
		t.Fatalf("first archive updated=%d failed=%v", archived.Updated, archived.Failed)
	}
	if code := admin.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": []string{inboxMessageID}, "action": "archive"}, &archived); code != http.StatusOK {
		t.Fatalf("repeat archive code=%d", code)
	}
	if archived.Updated != 0 || len(archived.Failed) != 1 || archived.Error != errMessageAlreadyInFolder.Error() {
		t.Fatalf("repeat archive updated=%d failed=%v error=%q, want 0/[id]/%q", archived.Updated, archived.Failed, archived.Error, errMessageAlreadyInFolder.Error())
	}
	var folderAfter string
	if err := a.db.QueryRow(`SELECT folder_id FROM messages WHERE id=?`, inboxMessageID).Scan(&folderAfter); err != nil {
		t.Fatal(err)
	}
	if folderAfter != archiveID {
		t.Fatalf("repeat archive moved message to %q, want unchanged %q", folderAfter, archiveID)
	}
}

// 外部账号的批量「移出」要解析成镜像收件箱，而不是新建本地系统 Inbox。
func TestExternalIMAPMirrorFolderNameForRoleResolvesInbox(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_bulk_restore"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	inboxMirror, err := a.ensureFolder(ctx, mailbox.ID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	spamMirror, err := a.ensureFolder(ctx, mailbox.ID, "外部 · Gmail · 垃圾邮件")
	if err != nil {
		t.Fatal(err)
	}
	// QQ 的回收站不带 SPECIAL-USE，快照 Role 是 "Imported"，只能按名字识别。
	trashMirror, err := a.ensureFolder(ctx, mailbox.ID, "外部 · Gmail · 已删除邮件")
	if err != nil {
		t.Fatal(err)
	}
	for remote, local := range map[string]string{"INBOX": inboxMirror, "Junk": spamMirror, "Deleted Messages": trashMirror} {
		if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?)`, accountID, remote, local, 1, 0, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_snapshots(account_id,payload,fetched_at) VALUES(?,?,?)`,
		accountID, `[{"name":"INBOX","role":"Inbox"},{"name":"Junk","role":"Spam"},{"name":"Deleted Messages","role":"Imported"}]`, now); err != nil {
		t.Fatal(err)
	}
	for role, want := range map[string]string{"Inbox": "外部 · Gmail · 收件箱", "Spam": "外部 · Gmail · 垃圾邮件", "Trash": "外部 · Gmail · 已删除邮件"} {
		got, ok := a.externalIMAPMirrorFolderNameForRole(ctx, accountID, role)
		if !ok || got != want {
			t.Fatalf("mirror for role %s = %q ok=%v, want %q", role, got, ok, want)
		}
	}
}

// 批量彻底删除走「远端已批量删、只删本地」的快路径时，也要处理同 Message-ID
// 的旧副本；否则删了回收站那份，收件箱里的老副本还在，用户以为没删掉。
func TestBulkPermanentDeleteHandlesTwinCopies(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_bulk_twins"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	trashID, err := a.ensureFolder(ctx, mailbox.ID, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	messageID := "<bulk-twin@example.test>"
	insert := func(folderID string) string {
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID: mailbox.ID, FolderID: folderID, MessageUID: newID("uid"),
			MessageID: messageID, Subject: "twin copy",
			From: "sender@example.test", To: []string{mailbox.Address},
			SentAt: a.now().UTC(), ReceivedAt: a.now().UTC(), BodyText: "twin", Snippet: "twin",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	trashCopy := insert(trashID)
	inboxCopy := insert(inboxID)
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "[Gmail]/已删除邮件", 1, 7, messageID, trashCopy, 0, now, now); err != nil {
		t.Fatal(err)
	}
	msg := &MailMessage{ID: trashCopy, MailboxID: mailbox.ID, FolderID: trashID, Folder: "Trash", MessageID: messageID}
	mappings, err := a.externalIMAPMappingsForMessage(ctx, msg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.finishBulkDelete(ctx, msg, mappings, "", map[string]bool{trashCopy: true}); err != nil {
		t.Fatalf("permanent delete: %v", err)
	}
	var deleted int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, trashCopy).Scan(&deleted); err != nil || deleted != 0 {
		t.Fatalf("trash copy rows=%d err=%v, want 0", deleted, err)
	}
	var twinFolder string
	if err := a.db.QueryRow(`SELECT folder_id FROM messages WHERE id=?`, inboxCopy).Scan(&twinFolder); err != nil {
		t.Fatalf("twin was removed: %v", err)
	}
	if twinFolder != trashID {
		t.Fatalf("twin folder=%q, want trash %q", twinFolder, trashID)
	}
}

func TestDeleteTwinsChecksEveryAccountEvenInSameFolder(t *testing.T) {
	a := newTestApp(t)
	_, mb := defaultAdminUserAndMailbox(t, a)
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	for _, id := range []string{"account_a", "account_b"} {
		insertExternalIMAPPendingTestAccount(t, a, id, mb.UserID, mb.ID)
	}
	for _, id := range []string{"other", "shared", "own"} {
		reconcileTestMessage(t, a, mb.ID, trash, id)
	}
	reconcileTestMapping(t, a, "account_b", "Trash", 1, 1, "other")
	reconcileTestMapping(t, a, "account_a", "Trash", 1, 2, "shared")
	reconcileTestMapping(t, a, "account_b", "Trash", 1, 2, "shared")
	reconcileTestMapping(t, a, "account_a", "Trash", 1, 3, "own")
	for _, id := range []string{"other", "shared", "own"} {
		msg := &MailMessage{ID: "mail_" + id, FolderID: trash, Folder: "Trash"}
		if got := a.messageCopyBelongsToSameSource(t.Context(), msg, map[string]bool{"account_a": true}); got != (id == "own") {
			t.Errorf("same-source verdict for %s = %v", id, got)
		}
	}
}

func TestDeleteTwinsPreservesUnmappedAuthoredMailInSameFolder(t *testing.T) {
	a := newTestApp(t)
	_, mb := defaultAdminUserAndMailbox(t, a)
	for _, name := range []string{"Sent", "Drafts", "Outbox", "Inbox"} {
		folder := reconcileTestFolder(t, a, mb.ID, name, "")
		reconcileTestMessage(t, a, mb.ID, folder, name+"@example.test")
		// 主行刚刚移走，原文件夹里还有一封同 Message-ID 的本地邮件。
		msg := &MailMessage{ID: "imported", MailboxID: mb.ID, FolderID: folder, Folder: name, MessageID: "<" + name + "@example.test>"}
		accounts := map[string]bool{"account_a": true}
		if name == "Inbox" {
			accounts = map[string]bool{}
		} // 查询快照前映射已被摘掉
		a.applyMessageDeleteTwins(t.Context(), msg, accounts)
		state, err := a.maildirMessageState(t.Context(), "mail_"+name+"@example.test")
		if err != nil || state.FolderID != folder {
			t.Errorf("local %s copy moved or deleted: %+v, err=%v", name, state, err)
		}
	}
}

func TestDeleteMessageRejectsSharedExternalRow(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, client := testServerClient(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory
	for _, account := range []string{"delete_a", "delete_b"} {
		insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
	}
	for _, name := range []string{"Inbox", "Trash"} {
		folder := reconcileTestFolder(t, a, mb.ID, name, "")
		reconcileTestMessage(t, a, mb.ID, folder, name)
		for _, account := range []string{"delete_a", "delete_b"} {
			reconcileTestState(t, a, account, name, folder, 1)
			reconcileTestMapping(t, a, account, name, 1, 1, name)
		}
		id := "mail_" + name
		if code := client.do("DELETE", "/api/mail/messages/"+id, nil, nil); code != http.StatusConflict {
			t.Errorf("%s delete status=%d", name, code)
		}
		if name == "Trash" {
			// Simulate a second account mapping arriving after the batch selected this row.
			if err := a.permanentlyDeleteMessage(t.Context(), &MailMessage{ID: id, MailboxID: mb.ID, FolderID: folder}); err != errExternalMessageAmbiguousAccount {
				t.Errorf("late ambiguity: %v", err)
			}
		}
		state, err := a.maildirMessageState(t.Context(), id)
		if err != nil || state.FolderID != folder {
			t.Fatalf("%s moved or deleted: %+v %v", id, state, err)
		}
		accounts, err := a.externalIMAPAccountIDsForMessage(t.Context(), id)
		if err != nil || len(accounts) != 2 {
			t.Fatalf("%s mappings=%v err=%v", id, accounts, err)
		}
	}
	var tombstones int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id IN ('delete_a','delete_b')").Scan(&tombstones); err != nil || tombstones != 0 || factory.opens != 0 {
		t.Fatalf("tombstones=%d opens=%d err=%v", tombstones, factory.opens, err)
	}
}

func TestBulkPermanentDeleteRechecksSelectedAccount(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	for _, account := range []string{"original", "replacement"} {
		insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
	}
	reconcileTestMessage(t, a, mb.ID, trash, "changed")
	reconcileTestMapping(t, a, "original", "Trash", 1, 5, "changed")
	msg := &MailMessage{ID: "mail_changed", MailboxID: mb.ID, FolderID: trash, Folder: "Trash"}
	// 远端操作期间，原映射被替换。新账号没有参与本次远端删除。
	if _, err := a.db.Exec("UPDATE external_imap_messages SET account_id='replacement' WHERE local_message_id=?", msg.ID); err != nil {
		t.Fatal(err)
	}
	for _, mappings := range [][]externalIMAPRemoteMapping{{{AccountID: "original", RemoteFolder: "Trash", UIDValidity: 1, UID: 5}}, nil} {
		if err := a.finishBulkDelete(t.Context(), msg, mappings, "", nil); err != errMessageSourceChanged {
			t.Fatalf("selected mappings %+v err=%v", mappings, err)
		}
		if got := messageFolderID(t, a, msg.ID); got != trash {
			t.Fatalf("folder=%s", got)
		}
		accounts, err := a.externalIMAPAccountIDsForMessage(t.Context(), msg.ID)
		if err != nil || !accounts["replacement"] || len(accounts) != 1 {
			t.Fatalf("accounts=%v err=%v", accounts, err)
		}
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id='replacement'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected tombstones=%d err=%v", count, err)
	}
}

func TestDeleteTwinsSkipsMalformedMessageIDs(t *testing.T) {
	a := newTestApp(t)
	_, mb := defaultAdminUserAndMailbox(t, a)
	folder := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	for i, header := range []string{"unknown", "<broken@example.test", "<a@example.test> <b@example.test>"} {
		id := fmt.Sprintf("unrelated%d", i)
		insertBulkTestMessage(t, a, mb.ID, folder, id, i+9001, false, false)
		if _, err := a.db.Exec("UPDATE messages SET message_id=? WHERE id=?", header, id); err != nil {
			t.Fatal(err)
		}
		a.applyMessageDeleteTwins(t.Context(), &MailMessage{ID: "imported", MailboxID: mb.ID, MessageID: header}, map[string]bool{"account_a": true})
		state, err := a.maildirMessageState(t.Context(), id)
		if err != nil || state.FolderID != folder {
			t.Errorf("local mail moved for %q: %+v, err=%v", header, state, err)
		}
	}
}
