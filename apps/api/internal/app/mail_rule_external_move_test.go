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
