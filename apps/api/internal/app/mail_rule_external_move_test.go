package app

import (
	"context"
	"testing"
	"time"
)

func seedMirrorAccount(t *testing.T, a *App, userID, mailboxID string) (string, string, string) {
	t.Helper()
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_rule_" + newID("acc")
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, userID, mailboxID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	inboxMirror, err := a.ensureFolder(ctx, mailboxID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	spamMirror, err := a.ensureFolder(ctx, mailboxID, "外部 · Gmail · 垃圾邮件")
	if err != nil {
		t.Fatal(err)
	}
	for remote, local := range map[string]string{"INBOX": inboxMirror, "Junk": spamMirror} {
		if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?)`, accountID, remote, local, 1, 0, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_snapshots(account_id,payload,fetched_at) VALUES(?,?,?)`,
		accountID, `[{"name":"INBOX","role":"Inbox"},{"name":"Junk","role":"Spam"}]`, now); err != nil {
		t.Fatal(err)
	}
	return accountID, inboxMirror, spamMirror
}

func insertExternalMappedMessage(t *testing.T, a *App, mailboxID, folderID, accountID, remoteFolder, subject string) string {
	t.Helper()
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	id, err := a.insertMessage(ctx, storedMessage{
		MailboxID:  mailboxID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  "<" + subject + "@example.test>",
		Subject:    subject,
		From:       "sender@example.test",
		To:         []string{"owner@example.test"},
		SentAt:     a.now(),
		ReceivedAt: a.now(),
		Snippet:    subject,
		BodyText:   subject,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, remoteFolder, 1, 1, "<"+subject+"@example.test>", id, 0, now, now); err != nil {
		t.Fatal(err)
	}
	return id
}

func messageFolderID(t *testing.T, a *App, messageID string) string {
	t.Helper()
	var folderID string
	if err := a.db.QueryRow(`SELECT folder_id FROM messages WHERE id=?`, messageID).Scan(&folderID); err != nil {
		t.Fatal(err)
	}
	return folderID
}

func TestApplyRuleToExistingRespectsExternalFolderRoles(t *testing.T) {
	a := newExternalOAuthTestApp(t)
	stopTestWorkers(a)
	server, admin := loginTelegramTestAdmin(t, a)
	defer server.Close()
	user, box := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec("DELETE FROM messages"); err != nil {
		t.Fatal(err)
	}
	first := insertExternalIMAPPendingTestAccount(t, a, "ximap_first", user.ID, box.ID)
	second := insertExternalIMAPPendingTestAccount(t, a, "ximap_second", user.ID, box.ID)
	a.saveExternalIMAPFolderSnapshot(t.Context(), first.ID, []externalIMAPRemoteFolder{
		{Name: "Corbeille", Role: "Trash"}, {Name: "Indésirables", Role: "Spam"},
		{Name: "Deleted", Role: "Archive"}, {Name: "INBOX", Role: "Inbox"},
	})
	a.saveExternalIMAPFolderSnapshot(t.Context(), second.ID, []externalIMAPRemoteFolder{
		{Name: "Corbeille", Role: "Archive"}, {Name: "Old archive", Role: "Archive"},
	})
	cases := []struct {
		account, remote, local, id string
		wantRead                   int
	}{
		{first.ID, "Corbeille", "外部 · A · Corbeille", "trash", 0},
		{first.ID, "Indésirables", "外部 · A · Indésirables", "junk", 0},
		{first.ID, "Deleted Messages", "外部 · A · Deleted Messages", "fallback", 0},
		{first.ID, "Deleted", "外部 · A · 已删除邮件", "archive", 1},
		{first.ID, "INBOX", "外部 · A · 收件箱", "inbox", 1},
		{second.ID, "Corbeille", "外部 · B · Corbeille", "other", 1},
		{second.ID, "Old archive", "Trash", "legacy", 0},
	}
	for _, tc := range cases {
		folder := reconcileTestFolder(t, a, box.ID, tc.local, "")
		reconcileTestState(t, a, tc.account, tc.remote, folder, 1)
		reconcileTestMessage(t, a, box.ID, folder, tc.id)
		reconcileTestMapping(t, a, tc.account, tc.remote, 1, 1, tc.id)
	}
	// An additional mapping must neither override the current folder nor duplicate an action.
	reconcileTestMapping(t, a, first.ID, "INBOX", 1, 2, "trash")
	reconcileTestMapping(t, a, first.ID, "Corbeille", 1, 2, "inbox")
	for _, scope := range []string{box.ID, "all"} {
		if _, err := a.db.Exec("UPDATE messages SET is_read=0"); err != nil {
			t.Fatal(err)
		}
		var rule MailRule
		code := admin.do("POST", "/api/me/rules", map[string]any{
			"mailboxId": scope, "name": "Mark existing mail read", "applyToExisting": true,
			"conditions": []MailRuleCondition{{Field: "all"}}, "actions": []MailRuleAction{{Type: "mark-read"}},
		}, &rule)
		if code != 201 || rule.AppliedExistingCount != 3 || rule.AppliedExistingFailed != 0 {
			t.Errorf("scope=%s status=%d applied=%d failed=%d, want 201/3/0", scope, code, rule.AppliedExistingCount, rule.AppliedExistingFailed)
		}
		for _, tc := range cases {
			var read int
			if err := a.db.QueryRow("SELECT is_read FROM messages WHERE id=?", "mail_"+tc.id).Scan(&read); err != nil {
				t.Fatal(err)
			}
			if read != tc.wantRead {
				t.Errorf("scope=%s %s read=%d, want %d", scope, tc.id, read, tc.wantRead)
			}
		}
	}
}

func TestApplyRuleToExistingReusesMirrorRolesAcrossBatches(t *testing.T) {
	a, ctx, box := benchSeed(t, 2*ruleApplyScanBatch+1)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	bin := reconcileTestFolder(t, a, box, "外部 · A · Corbeille", "")
	reconcileTestState(t, a, account.ID, "Corbeille", bin, 1)
	a.saveExternalIMAPFolderSnapshot(ctx, account.ID, []externalIMAPRemoteFolder{{Name: "Corbeille", Role: "Trash"}})
	if _, err := a.db.Exec("DELETE FROM messages WHERE id NOT LIKE 'bench-msg-%'"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET folder_id=?,is_read=0", bin); err != nil {
		t.Fatal(err)
	}
	// The remote mapping may still be INBOX after a local move to the bin.
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at)
 SELECT ?,'INBOX',1,rowid,id,created_at,updated_at FROM messages`, account.ID); err != nil {
		t.Fatal(err)
	}
	reads := countMailQueries(t, a)
	rule := MailRule{Conditions: []MailRuleCondition{{Field: "all"}}, Actions: []MailRuleAction{{Type: "mark-read"}}}
	n, failed, err := a.applyRuleToExistingMessages(ctx, account.UserID, box, rule)
	// One ID lookup, three batches, one snapshot and one mirror lookup.
	if err != nil || n != 0 || failed != 0 || reads.Load() > 6 {
		t.Fatalf("applied=%d failed=%d reads=%d err=%v", n, failed, reads.Load(), err)
	}
}

// 规则把导入件搬出镜像文件夹后，外部视图按 folder_id 过滤会看不到这封信，
// 映射还在、同步不会重导。规则动作必须保留原位。
func TestRuleFolderMoveKeepsExternalImportInMirrorFolder(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	accountID, inboxMirror, _ := seedMirrorAccount(t, a, user.ID, mailbox.ID)
	messageID := insertExternalMappedMessage(t, a, mailbox.ID, inboxMirror, accountID, "INBOX", "rule-imported")
	for _, action := range []MailRuleAction{{Type: "archive"}, {Type: "move", Value: "Receipts"}, {Type: "trash"}} {
		if err := a.applyRuleActions(ctx, mailbox.ID, messageID, "rule-x", []MailRuleAction{action}, false); err != nil {
			t.Fatalf("applyRuleActions %s: %v", action.Type, err)
		}
		if got := messageFolderID(t, a, messageID); got != inboxMirror {
			t.Fatalf("rule %s moved external import to %q, want it to stay in mirror inbox %q", action.Type, got, inboxMirror)
		}
	}
}

// 本地邮件（没有外部映射）的规则行为不能跟着变。
func TestRuleFolderMoveStillMovesLocalMessages(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	inboxID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mailbox.ID, FolderID: inboxID, MessageUID: newID("uid"),
		MessageID: "<rule-local@example.test>", Subject: "rule-local",
		From: "sender@example.test", To: []string{mailbox.Address},
		SentAt: a.now(), ReceivedAt: a.now(), Snippet: "local", BodyText: "local",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.applyRuleActions(ctx, mailbox.ID, id, "rule-y", []MailRuleAction{{Type: "archive"}}, false); err != nil {
		t.Fatalf("applyRuleActions archive: %v", err)
	}
	archive, err := a.ensureFolder(ctx, mailbox.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	if got := messageFolderID(t, a, id); got != archive {
		t.Fatalf("local message moved to %q, want archive %q", got, archive)
	}
}

// 白名单/黑名单同理：映射件要落到该账号的镜像收件箱/垃圾邮件，而不是本地系统文件夹。
func TestInboundControlsMoveMappedMessagesIntoMirrorFolders(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	accountID, inboxMirror, spamMirror := seedMirrorAccount(t, a, user.ID, mailbox.ID)
	whitelisted := insertExternalMappedMessage(t, a, mailbox.ID, spamMirror, accountID, "Junk", "whitelisted-import")
	a.moveAllowedMessageToInbox(ctx, whitelisted, mailbox.ID)
	if got := messageFolderID(t, a, whitelisted); got != inboxMirror {
		t.Fatalf("whitelisted import moved to %q, want mirror inbox %q", got, inboxMirror)
	}
	blocked := insertExternalMappedMessage(t, a, mailbox.ID, inboxMirror, accountID, "INBOX", "blocked-import")
	a.moveBlockedMessageToSpam(ctx, blocked, mailbox.ID)
	if got := messageFolderID(t, a, blocked); got != spamMirror {
		t.Fatalf("blocked import moved to %q, want mirror spam %q", got, spamMirror)
	}
}
