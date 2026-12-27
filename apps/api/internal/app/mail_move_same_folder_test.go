package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// 移动到「当前文件夹」以前整条链都是 no-op：ensureFolder 命中已有行、远端 MOVE
// 看到目标等于源就 return、maildir rename 同样早退，接口返回 200，界面弹
// 「已移动」，邮件却原地不动。外部镜像里按角色解析后尤其容易撞上（在 Gmail
// 收件箱镜像里选「移动到 → 收件箱」）。现在必须明确返回 409。
func TestMoveMessageToItsCurrentFolderIsRejected(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	// sendMailNow 把副本落到 Sent；再把它「移到 Sent」就是从源文件夹移到自身。
	msg, err := a.sendMailNow(context.Background(), user, mailbox, mailComposeInput{
		MailboxID: mailbox.ID,
		To:        []string{"recipient@example.test"},
		Subject:   "move to self",
		Text:      "body",
		HTML:      "<p>body</p>",
	})
	if err != nil {
		t.Fatal(err)
	}
	var before string
	if err := a.db.QueryRow(`SELECT folder_id FROM messages WHERE id=?`, msg.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/mail/messages/"+msg.ID+"/move", map[string]string{"folder": "Sent"}, nil); code != http.StatusConflict {
		t.Fatalf("move to current folder code=%d, want 409", code)
	}
	var after string
	if err := a.db.QueryRow(`SELECT folder_id FROM messages WHERE id=?`, msg.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("folder changed from %q to %q on a rejected move", before, after)
	}
}

// 外部导入件带 externalAccountId 移动时，角色名会先解析成镜像文件夹；
// 解析结果等于当前文件夹时也必须拒绝，而不是 200 + 「已移动」。
func TestMoveExternalImportToItsCurrentMirrorFolderIsRejected(t *testing.T) {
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
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_same_folder"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	mirrorID, err := a.ensureFolder(context.Background(), mailbox.ID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, accountID, "INBOX", mirrorID, 1, 1, now, now, now); err != nil {
		t.Fatal(err)
	}
	// 角色解析读文件夹快照；没有快照时 "Inbox" 解析不到镜像，会落到 400。
	a.saveExternalIMAPFolderSnapshot(context.Background(), accountID, []externalIMAPRemoteFolder{{Name: "INBOX", Role: "Inbox"}})
	messageID, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   mirrorID,
		MessageUID: newID("uid"),
		MessageID:  "<same-folder@example.test>",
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
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 1, 1, "<same-folder@example.test>", messageID, 0, now, now); err != nil {
		t.Fatal(err)
	}

	code := admin.do("POST", "/api/mail/messages/"+messageID+"/move", map[string]string{
		"folder":            "Inbox",
		"externalAccountId": accountID,
	}, nil)
	if code != http.StatusConflict {
		t.Fatalf("move to current mirror folder code=%d, want 409", code)
	}
	var folderID string
	if err := a.db.QueryRow(`SELECT folder_id FROM messages WHERE id=?`, messageID).Scan(&folderID); err != nil {
		t.Fatal(err)
	}
	if folderID != mirrorID {
		t.Fatalf("message moved to %q, want it to stay in the mirror folder %q", folderID, mirrorID)
	}
}

func TestMoveCustomFolderCaseAndMirrorGuards(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	custom := reconcileTestFolder(t, a, mb.ID, "Client Notes", "custom")
	id := insertSearchProbeMessage(t, a, mb.ID, custom, "<move-case@example.test>", "test", nil, nil)
	account, mirror, _ := seedMirrorAccount(t, a, user.ID, mb.ID)
	imported := insertExternalMappedMessage(t, a, mb.ID, mirror, account, "INBOX", "move-ambiguous")
	insertExternalIMAPPendingTestAccount(t, a, "second_move", user.ID, mb.ID)
	if _, err := a.db.Exec("INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at) SELECT 'second_move',remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at FROM external_imap_messages WHERE local_message_id=?", imported); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, folder string
		code       int
	}{
		{id, " client   NOTES ", 409}, {id, "外部 · Gmail · 收件箱", 400}, {id, "外部 · Unknown · Drafts", 400},
		{imported, "外部 · Gmail · 垃圾邮件", 409},
	} {
		if code := client.do("POST", "/api/mail/messages/"+tc.id+"/move", map[string]string{"folder": tc.folder}, nil); code != tc.code {
			t.Errorf("%q: code=%d want %d", tc.folder, code, tc.code)
		}
	}
	if messageFolderID(t, a, id) != custom || messageFolderID(t, a, imported) != mirror {
		t.Fatal("rejected move changed a folder")
	}
	if code := client.do("POST", "/api/mail/messages/"+id+"/move", map[string]string{"folder": "New Project"}, nil); code != 200 {
		t.Fatal(code)
	}
	if name, err := a.folderNameByID(t.Context(), messageFolderID(t, a, id)); err != nil || name != "New Project" {
		t.Fatalf("folder=%q err=%v", name, err)
	}
}
