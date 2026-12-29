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

// 换主人只删 messages 行不删文件时，下一轮 maildir 扫描会把旧主人外部邮箱的
// 邮件重新导入到新主人名下（文件夹还在、账号没了，文件就是孤儿）。
func TestAdminMailboxOwnershipChangeRemovesExternalMaildirAndAttachmentFiles(t *testing.T) {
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
	if err := os.WriteFile(rawPath, []byte("Subject: old owner\r\n\r\nbody"), 0o600); err != nil {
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
	if err := os.WriteFile(attachPath, []byte("%PDF-synthetic"), 0o600); err != nil {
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

	// Failed transfer attempts must keep both the import mapping and the
	// files. Retry through the other route to exercise the shared handler.
	api := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "transfer", []string{"mailboxes:write"})}
	if _, err := a.db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,payload_json,send_at,status,created_at,updated_at)
  VALUES('handover',?,?,'{}','2099-01-01','pending','','')`, owner.ID, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at)
  VALUES('handover',?,?,?,'all','','')`, mailbox.ID, owner.ID, newOwnerID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, trigger string }{
		{"message", `BEFORE DELETE ON messages BEGIN SELECT RAISE(IGNORE); END`},
		{"mapping", `BEFORE DELETE ON external_imap_accounts BEGIN SELECT RAISE(IGNORE); END`},
		{"schedule", `BEFORE UPDATE ON scheduled_sends BEGIN SELECT RAISE(IGNORE); END`},
		{"grant", `BEFORE UPDATE ON mailbox_shares BEGIN SELECT RAISE(IGNORE); END`},
		{"credentials", `AFTER UPDATE OF user_id ON mailboxes BEGIN UPDATE mailboxes SET password_hash=OLD.password_hash || 'changed' WHERE id=NEW.id; END`},
		{"readback", `AFTER UPDATE OF user_id ON mailboxes BEGIN UPDATE mailboxes SET quota_mb='invalid' WHERE id=NEW.id; END`},
	} {
		if _, err := a.db.Exec("CREATE TRIGGER partial_transfer " + tc.trigger); err != nil {
			t.Fatal(err)
		}
		code := api.do("POST", "/api/open/v1/mailboxes/"+mailbox.ID, map[string]string{"userId": newOwnerID}, nil)
		if _, err := a.db.Exec("DROP TRIGGER partial_transfer"); err != nil {
			t.Fatal(err)
		}
		var intact int
		err := a.db.QueryRow(`SELECT COUNT(*) FROM mailboxes mb JOIN messages m ON m.mailbox_id=mb.id JOIN attachments att ON att.message_id=m.id
    JOIN external_imap_messages em ON em.local_message_id=m.id JOIN external_imap_accounts ea ON ea.id=em.account_id
    JOIN scheduled_sends ss ON ss.mailbox_id=mb.id JOIN mailbox_shares ms ON ms.mailbox_id=mb.id
    WHERE mb.id=? AND mb.user_id=? AND ss.status='pending' AND ms.revoked_at IS NULL`, mailbox.ID, owner.ID).Scan(&intact)
		if code != 500 || err != nil || intact != 1 {
			t.Fatalf("%s: status=%d intact=%d err=%v", tc.name, code, intact, err)
		}
		for _, path := range []string{rawPath, attachPath} {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("%s lost file: %v", tc.name, err)
			}
		}
	}

	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{
		"displayName": "Ext files",
		"quotaMb":     1024,
		"status":      "active",
		"userId":      newOwnerID,
	}, nil); code != http.StatusOK {
		t.Fatalf("update mailbox code=%d", code)
	}

	for _, path := range []string{rawPath, attachPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("file %s still exists after ownership change (err=%v)", path, err)
		}
	}
	var messages, attachments int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, msgID).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM attachments WHERE message_id=?`, msgID).Scan(&attachments); err != nil {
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
