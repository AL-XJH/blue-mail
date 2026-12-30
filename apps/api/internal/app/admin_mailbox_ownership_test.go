package app

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 邮箱换主人时，旧主人挂在这个邮箱上的外部 IMAP 账号（存着第三方邮箱凭据）
// 和共享授权都必须一起失效，否则等于把别人的邮箱交给新主人。
func TestAdminMailboxOwnershipChangeRevokesAttachments(t *testing.T) {
	a, admin, _, owner, domain := setupQuotaTest(t)
	userID := createHandoverUser(t, admin)
	adminID := testUserIDByEmail(t, a, "admin@blue-mail.local")
	mailbox := createTestMailbox(t, admin, domain.ID, "handover", "Handover", "", map[string]any{
		"userId": owner.ID,
	})

	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,created_at,updated_at)
		VALUES('ext_handover',?,?,'gmail','imap.gmail.com',993,'tls','someone@gmail.com','cipher','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		owner.ID, mailbox.ID); err != nil {
		t.Fatalf("insert external account: %v", err)
	}
	if _, err := a.db.Exec(`INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at)
		VALUES('shr_handover',?,?,?,'all','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		mailbox.ID, owner.ID, adminID); err != nil {
		t.Fatalf("insert share: %v", err)
	}

	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{
		"displayName": "Handover",
		"quotaMb":     1024,
		"status":      "active",
		"userId":      userID,
	}, nil); code != http.StatusOK {
		t.Fatalf("update mailbox code=%d", code)
	}

	var external int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_accounts WHERE mailbox_id=?`, mailbox.ID).Scan(&external); err != nil {
		t.Fatalf("count external accounts: %v", err)
	}
	if external != 0 {
		t.Fatalf("external imap accounts still attached after ownership change: %d", external)
	}
	var revoked string
	if err := a.db.QueryRow(`SELECT COALESCE(revoked_at,'') FROM mailbox_shares WHERE id='shr_handover'`).Scan(&revoked); err != nil {
		t.Fatalf("load share: %v", err)
	}
	if revoked == "" {
		t.Fatal("share was not revoked after ownership change")
	}
}

const (
	transferRawMessage = "Subject: old owner\r\n\r\nbody"
	transferAttachment = "%PDF-synthetic"
)

type mailboxTransferFixture struct {
	app        *App
	admin      *testClient
	box        Mailbox
	newOwner   string
	messageID  string
	rawPath    string
	attachPath string
}

func setupMailboxTransferFiles(t *testing.T) mailboxTransferFixture {
	t.Helper()
	a, admin, _, owner, domain := setupQuotaTest(t)
	newOwnerID := createHandoverUser(t, admin)
	maildirRoot := filepath.Join(t.TempDir(), "vhosts")
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = maildirRoot })

	mailbox := createTestMailbox(t, admin, domain.ID, "extfiles", "Ext files", "", map[string]any{
		"userId": owner.ID,
	})
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	rawPath := filepath.Join(maildirRoot, domain.Name, "extfiles", "Maildir", "new", "external-message")
	if err := os.MkdirAll(filepath.Dir(rawPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rawPath, []byte(transferRawMessage), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	msgID, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  "<ext-files@example.test>",
		Subject:    "old owner external mail",
		From:       "someone@example.test",
		To:         []string{mailbox.Address},
		SentAt:     now,
		ReceivedAt: now,
		Snippet:    "body",
		BodyText:   "body",
		RawPath:    rawPath,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	attachPath := filepath.Join(a.config().DataDir, "attachments", msgID, "invoice.pdf")
	if err := os.MkdirAll(filepath.Dir(attachPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(attachPath, []byte(transferAttachment), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
		VALUES('att_extfiles',?,'invoice.pdf','application/pdf',13,?,?)`, msgID, attachPath, now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,created_at,updated_at)
		VALUES('ext_files',?,?,'gmail','imap.gmail.com',993,'tls','someone@gmail.com','cipher','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		owner.ID, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES('ext_files','INBOX',1,7,'<ext-files@example.test>',?,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, msgID); err != nil {
		t.Fatal(err)
	}
	return mailboxTransferFixture{
		app: a, admin: admin, box: mailbox, newOwner: newOwnerID,
		messageID: msgID, rawPath: rawPath, attachPath: attachPath,
	}
}

func TestMailboxTransferRollsBackIncompleteUpdate(t *testing.T) {
	for _, tc := range []struct{ name, prefix, trigger string }{
		{"message", "/api/admin", "BEFORE DELETE ON messages BEGIN SELECT RAISE(IGNORE); END"},
		{"account", "/api/open/v1", "BEFORE DELETE ON external_imap_accounts BEGIN SELECT RAISE(IGNORE); END"},
		{"share", "/api/open", "BEFORE UPDATE OF revoked_at ON mailbox_shares BEGIN SELECT RAISE(IGNORE); END"},
		{"pending", "/api/admin", "BEFORE UPDATE OF status ON scheduled_sends WHEN OLD.status='pending' BEGIN SELECT RAISE(IGNORE); END"},
		{"failed", "/api/open", "BEFORE UPDATE OF status ON scheduled_sends WHEN OLD.status='failed' BEGIN SELECT RAISE(IGNORE); END"},
		{"owner", "/api/open/v1", "AFTER UPDATE OF user_id ON mailboxes BEGIN UPDATE mailboxes SET user_id=OLD.user_id WHERE id=NEW.id; END"},
		{"password", "/api/open", "AFTER UPDATE OF user_id ON mailboxes BEGIN UPDATE mailboxes SET password_hash='' WHERE id=NEW.id; END"},
		{"metadata", "/api/admin", "AFTER UPDATE OF quota_mb ON mailboxes BEGIN UPDATE mailboxes SET quota_mb=OLD.quota_mb WHERE id=NEW.id; END"},
		{"readback", "/api/open/v1", "AFTER UPDATE OF quota_mb ON mailboxes BEGIN UPDATE mailboxes SET quota_mb='invalid' WHERE id=NEW.id; END"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupMailboxTransferFiles(t)
			db := f.app.db
			client := f.admin
			if tc.prefix != "/api/admin" {
				client = &testClient{t: t, server: f.admin.server, bearer: createTestAPITokenWithScopes(t, f.admin, "transfer", []string{"mailboxes:write"})}
			}
			if _, err := db.Exec(`INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at)
				VALUES('share',?,?,?,'all','','')`, f.box.ID, f.box.UserID, f.newOwner); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,payload_json,send_at,status,created_at,updated_at)
				VALUES('retry',?,?,'{}','2099-01-01','failed','',''),
				      ('later',?,?,'{}','2099-01-01','pending','','')`, f.box.UserID, f.box.ID, f.box.UserID, f.box.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("CREATE TRIGGER interrupt_transfer " + tc.trigger); err != nil {
				t.Fatal(err)
			}
			path := tc.prefix + "/mailboxes/" + f.box.ID
			change := map[string]any{"userId": f.newOwner, "quotaMb": f.box.QuotaMB + 1}
			code := client.do(http.MethodPost, path, change, nil)
			if code != http.StatusInternalServerError {
				t.Errorf("incomplete transfer returned %d, want 500", code)
			}
			var intact int
			err := db.QueryRow(`SELECT COUNT(*) FROM mailboxes mb
				JOIN messages m ON m.mailbox_id=mb.id JOIN attachments att ON att.message_id=m.id
				JOIN external_imap_messages em ON em.local_message_id=m.id
				JOIN external_imap_accounts ea ON ea.id=em.account_id AND ea.mailbox_id=mb.id
				JOIN mailbox_shares sh ON sh.mailbox_id=mb.id JOIN scheduled_sends ss ON ss.mailbox_id=mb.id
				WHERE mb.id=? AND mb.user_id=? AND mb.quota_mb=? AND m.id=?
				AND sh.revoked_at IS NULL AND sh.version=1 AND ss.payload_json='{}'
				AND ((ss.id='retry' AND ss.status='failed') OR (ss.id='later' AND ss.status='pending'))`,
				f.box.ID, f.box.UserID, f.box.QuotaMB, f.messageID).Scan(&intact)
			if err != nil || intact != 2 {
				t.Errorf("expected original mailbox and related rows, matches=%d err=%v", intact, err)
			}
			for path, want := range map[string]string{f.rawPath: transferRawMessage, f.attachPath: transferAttachment} {
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Error("failed transfer changed or removed a file")
				}
			}
			if t.Failed() {
				return
			}
			if _, err := db.Exec("DROP TRIGGER interrupt_transfer"); err != nil {
				t.Fatal(err)
			}
			var after Mailbox
			if code := client.do(http.MethodPost, path, change, &after); code != http.StatusOK || after.ID != f.box.ID || after.UserID != f.newOwner || after.QuotaMB != f.box.QuotaMB+1 {
				t.Fatalf("unexpected mailbox after retry, status=%d", code)
			}
			var cleaned int
			err = db.QueryRow(`SELECT COUNT(*) FROM mailbox_shares sh JOIN scheduled_sends ss ON ss.mailbox_id=sh.mailbox_id
				WHERE sh.mailbox_id=? AND sh.revoked_at IS NOT NULL AND sh.version=2
				AND ss.status='canceled' AND ss.payload_json=''`, f.box.ID).Scan(&cleaned)
			if err != nil || cleaned != 2 {
				t.Fatalf("retry did not revoke share and cancel send, matches=%d err=%v", cleaned, err)
			}
			for _, path := range []string{f.rawPath, f.attachPath} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Error("successful retry did not remove detached file")
				}
			}
		})
	}
}

// 换主人只删 messages 行不删文件时，下一轮 maildir 扫描会把旧主人外部邮箱的
// 邮件重新导入到新主人名下（文件夹还在、账号没了，文件就是孤儿）。
func TestAdminMailboxOwnershipChangeRemovesExternalMaildirAndAttachmentFiles(t *testing.T) {
	f := setupMailboxTransferFiles(t)

	if code := f.admin.do("POST", "/api/admin/mailboxes/"+f.box.ID, map[string]any{
		"displayName": "Ext files",
		"quotaMb":     1024,
		"status":      "active",
		"userId":      f.newOwner,
	}, nil); code != http.StatusOK {
		t.Fatalf("update mailbox code=%d", code)
	}

	for _, path := range []string{f.rawPath, f.attachPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("file %s still exists after ownership change (err=%v)", path, err)
		}
	}
	var messages, attachments int
	if err := f.app.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, f.messageID).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if err := f.app.db.QueryRow(`SELECT COUNT(*) FROM attachments WHERE message_id=?`, f.messageID).Scan(&attachments); err != nil {
		t.Fatal(err)
	}
	if messages != 0 || attachments != 0 {
		t.Fatalf("rows left after ownership change: messages=%d attachments=%d", messages, attachments)
	}
}

// 没换主人时不应该动这些数据。
func TestAdminMailboxUpdateKeepsAttachmentsForSameOwner(t *testing.T) {
	a, admin, _, owner, domain := setupQuotaTest(t)
	mailbox := createTestMailbox(t, admin, domain.ID, "sameowner", "Same owner", "", map[string]any{
		"userId": owner.ID,
	})
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,created_at,updated_at)
		VALUES('ext_keep',?,?,'gmail','imap.gmail.com',993,'tls','someone@gmail.com','cipher','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		owner.ID, mailbox.ID); err != nil {
		t.Fatalf("insert external account: %v", err)
	}
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{
		"displayName": "Renamed",
		"quotaMb":     2048,
		"status":      "active",
		"userId":      owner.ID,
	}, nil); code != http.StatusOK {
		t.Fatalf("update mailbox code=%d", code)
	}
	var external int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_accounts WHERE mailbox_id=?`, mailbox.ID).Scan(&external); err != nil {
		t.Fatalf("count external accounts: %v", err)
	}
	if external != 1 {
		t.Fatalf("external imap account count=%d, want 1 when owner is unchanged", external)
	}
}

func createHandoverUser(t *testing.T, admin *testClient) string {
	t.Helper()
	var created AdminUser
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "handover@example.net", "displayName": "Handover", "role": "user",
		"password": "Password123!", "disabled": false,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create handover user code=%d", code)
	}
	return created.ID
}

func testUserIDByEmail(t *testing.T, a *App, email string) string {
	t.Helper()
	var id string
	if err := a.db.QueryRow(`SELECT id FROM users WHERE email=?`, email).Scan(&id); err != nil {
		t.Fatalf("load user %s: %v", email, err)
	}
	return id
}

// 换主人时 external_imap_accounts 级联删掉 folder_states，但本地镜像文件夹行
// 不挂在账号上；不清就会在新主人的侧栏留下空的「外部 · 旧账号 · X」。
func TestAdminMailboxOwnershipChangeRemovesOrphanedMirrorFolders(t *testing.T) {
	a, admin, _, owner, domain := setupQuotaTest(t)
	newOwnerID := createHandoverUser(t, admin)
	mailbox := createTestMailbox(t, admin, domain.ID, "mirrorfolders", "Mirror folders", "", map[string]any{
		"userId": owner.ID,
	})
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,created_at,updated_at)
		VALUES('ext_mirror_folders',?,?,'gmail','imap.gmail.com',993,'tls','someone@gmail.com','cipher','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		owner.ID, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
		VALUES('ext_mirror_folders','INBOX',?,1,10,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, folderID); err != nil {
		t.Fatal(err)
	}

	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{
		"displayName": "Mirror folders",
		"quotaMb":     1024,
		"status":      "active",
		"userId":      newOwnerID,
	}, nil); code != http.StatusOK {
		t.Fatalf("update mailbox code=%d", code)
	}

	var folders, states int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM folders WHERE id=?`, folderID).Scan(&folders); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_folder_states WHERE local_folder_id=?`, folderID).Scan(&states); err != nil {
		t.Fatal(err)
	}
	if folders != 0 {
		t.Fatalf("orphaned mirror folder still visible to the new owner")
	}
	if states != 0 {
		t.Fatalf("folder state rows survived account deletion: %d", states)
	}
}
