package app

import (
	"context"
	"strings"
	"testing"
	"time"
)

func reconcileTestFolder(t *testing.T, a *App, mailboxID, name, role string) string {
	t.Helper()
	id, err := a.ensureFolder(context.Background(), mailboxID, name)
	if err != nil {
		t.Fatalf("ensure folder %s: %v", name, err)
	}
	return id
}

func reconcileTestState(t *testing.T, a *App, accountID, remoteFolder, localFolderID string, uidValidity uint32) {
	t.Helper()
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(context.Background(), `INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, accountID, remoteFolder, localFolderID, uidValidity, 0, now, now); err != nil {
		t.Fatalf("insert folder state %s: %v", remoteFolder, err)
	}
}

func reconcileTestMapping(t *testing.T, a *App, accountID, remoteFolder string, uidValidity, uid uint32, messageID string) {
	t.Helper()
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(context.Background(), `INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,is_starred,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, accountID, remoteFolder, uidValidity, uid, messageID, "mail_"+messageID, 0, 0, now, now); err != nil {
		t.Fatalf("insert mapping %s: %v", messageID, err)
	}
}

func reconcileTestMessage(t *testing.T, a *App, mailboxID, folderID, messageID string) {
	t.Helper()
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(context.Background(), `INSERT INTO messages(id,mailbox_id,recipient_addr,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,raw_path,folder_id,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "mail_"+messageID, mailboxID, "user@example.test", newID("uid"), "<"+messageID+">", "s", "a@example.test", "[]", now, now, "", "body", "", "", folderID, now, now); err != nil {
		t.Fatalf("insert message %s: %v", messageID, err)
	}
}

// 远端把 Sent 改名成 Sent Items：状态行和映射必须跟着挪到新名字上，
// 本地镜像文件夹还是同一个，不能变成「旧文件夹冻结 + 新空文件夹」。
func TestReconcileExternalIMAPFoldersFollowsRename(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_rename"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "rename", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	localID := reconcileTestFolder(t, a, mailbox.ID, "外部 · Sent", "sent")
	reconcileTestState(t, a, accountID, "Sent", localID, 42)
	reconcileTestMessage(t, a, mailbox.ID, localID, "renamed@example.test")
	reconcileTestMapping(t, a, accountID, "Sent", 42, 5, "renamed@example.test")

	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: accountID, MailboxID: mailbox.ID, StorageMode: externalIMAPStorageLocal}}
	a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{
		{Name: "INBOX", UIDValidity: 1},
		{Name: "Sent Items", UIDValidity: 42},
	})

	var stateFolder, stateLocal string
	if err := a.db.QueryRowContext(ctx, `SELECT remote_folder, local_folder_id FROM external_imap_folder_states WHERE account_id=?`, accountID).Scan(&stateFolder, &stateLocal); err != nil {
		t.Fatalf("folder state missing after rename: %v", err)
	}
	if stateFolder != "Sent Items" || stateLocal != localID {
		t.Fatalf("state must follow the rename and keep the local mirror: folder=%q local=%q", stateFolder, stateLocal)
	}
	var mappingFolder string
	if err := a.db.QueryRowContext(ctx, `SELECT remote_folder FROM external_imap_messages WHERE account_id=? AND uid=5`, accountID).Scan(&mappingFolder); err != nil {
		t.Fatalf("mapping missing after rename: %v", err)
	}
	if mappingFolder != "Sent Items" {
		t.Fatalf("mapping must point at the new remote name, got %q", mappingFolder)
	}
	// 本地文件夹名由下一轮 syncExternalIMAPFolder 就地改；这里它不能被删。
	var folderCount int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE id=?`, localID).Scan(&folderCount); err != nil || folderCount != 1 {
		t.Fatalf("local mirror folder must survive the rename: count=%d err=%v", folderCount, err)
	}
}

// 远端删掉 Archive：状态行与映射必须清掉（否则之后每次移动/删除都打向不存在的
// 文件夹），但本地邮件和本地文件夹是用户数据，必须留下，并标记成已断开。
func TestReconcileExternalIMAPFoldersDetachesDeletedFolder(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_delete"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "delete", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	localID := reconcileTestFolder(t, a, mailbox.ID, "外部 · Archive", "archive")
	reconcileTestState(t, a, accountID, "Archive", localID, 9)
	reconcileTestMessage(t, a, mailbox.ID, localID, "archived@example.test")
	reconcileTestMapping(t, a, accountID, "Archive", 9, 7, "archived@example.test")

	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: accountID, MailboxID: mailbox.ID, StorageMode: externalIMAPStorageLocal}}
	a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{{Name: "INBOX", UIDValidity: 1}})

	var states, mappings, messages int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_folder_states WHERE account_id=?`, accountID).Scan(&states); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?`, accountID).Scan(&mappings); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE folder_id=?`, localID).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if states != 0 || mappings != 0 {
		t.Fatalf("a deleted remote folder must drop its state and mappings: states=%d mappings=%d", states, mappings)
	}
	if messages != 1 {
		t.Fatalf("local copies must be preserved when the remote folder disappears: %d", messages)
	}
	var name string
	if err := a.db.QueryRowContext(ctx, `SELECT name FROM folders WHERE id=?`, localID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(name, externalIMAPDetachedFolderSuffix) {
		t.Fatalf("detached mirror folder must be marked, got %q", name)
	}
}

// LIST 返回空列表多半是服务器抽风，不是「文件夹全被删了」：这时必须一个都不动。
func TestReconcileExternalIMAPFoldersIgnoresEmptyListing(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_empty_list"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "empty", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	localID := reconcileTestFolder(t, a, mailbox.ID, "外部 · INBOX", "inbox")
	reconcileTestState(t, a, accountID, "INBOX", localID, 3)
	reconcileTestMapping(t, a, accountID, "INBOX", 3, 1, "keep@example.test")

	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: accountID, MailboxID: mailbox.ID, StorageMode: externalIMAPStorageLocal}}
	a.reconcileExternalIMAPFolders(ctx, account, nil)

	var states, mappings int
	_ = a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_folder_states WHERE account_id=?`, accountID).Scan(&states)
	_ = a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?`, accountID).Scan(&mappings)
	if states != 1 || mappings != 1 {
		t.Fatalf("empty listing must not delete anything: states=%d mappings=%d", states, mappings)
	}
}
