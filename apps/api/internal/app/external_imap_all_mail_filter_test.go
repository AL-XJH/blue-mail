package app

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

// Gmail 的「所有邮件」不含回收站与垃圾邮件。外部账号的镜像文件夹名是
// 「外部 · Gmail · 已删除邮件」「… · 垃圾邮件」，列表若只排除系统名
// Trash/Spam，用户删掉的信会继续留在「所有邮件」里；而侧栏计数又是按
// folder_id 算的，列表与计数对不上。这个用例锁住列表侧的排除。
func TestExternalIMAPAllMailHidesMirrorTrashAndSpam(t *testing.T) {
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
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_all_mail_filter"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	folder := func(name string) string {
		id, err := a.ensureFolder(t.Context(), mailbox.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	inboxMirror := folder("外部 · Gmail · 收件箱")
	trashMirror := folder("外部 · Gmail · 已删除邮件")
	spamMirror := folder("外部 · Gmail · 垃圾邮件")
	allMailMirror := folder("外部 · Gmail · 所有邮件")
	for remote, local := range map[string]string{
		"INBOX":         inboxMirror,
		"[Gmail]/已删除邮件": trashMirror,
		"[Gmail]/垃圾邮件":  spamMirror,
		"[Gmail]/所有邮件":  allMailMirror,
	} {
		if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?)`, accountID, remote, local, 1, 0, now, now, now); err != nil {
			t.Fatal(err)
		}
	}
	insertMessage := func(id, folderID, subject, messageID string) {
		if _, err := a.db.Exec(`INSERT INTO messages(id,mailbox_id,folder_id,recipient_addr,message_uid,message_id,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,sent_at,received_at,snippet,body_text,body_html,is_read,is_starred,has_attachments,size_bytes,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, mailbox.ID, folderID, "remote@example.test", "uid-"+id, messageID, subject,
			"sender@example.test", "", "[]", "[]", "[]", now, now, subject, subject, "", 0, 0, 0, 1, now, now); err != nil {
			t.Fatal(err)
		}
	}
	mapMessage := func(localID, rfcMessageID, remote string, uid int) {
		if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, accountID, remote, 1, uid, rfcMessageID, localID, 0, now, now); err != nil {
			t.Fatal(err)
		}
	}
	insertMessage("msg_all_mail_inbox", inboxMirror, "kept in inbox", "<all-mail-inbox@example.test>")
	mapMessage("msg_all_mail_inbox", "<all-mail-inbox@example.test>", "INBOX", 1)
	mapMessage("msg_all_mail_inbox", "<all-mail-inbox@example.test>", "[Gmail]/所有邮件", 11)
	insertMessage("msg_all_mail_trash", trashMirror, "deleted to trash", "<all-mail-trash@example.test>")
	mapMessage("msg_all_mail_trash", "<all-mail-trash@example.test>", "[Gmail]/已删除邮件", 2)
	insertMessage("msg_all_mail_spam", spamMirror, "moved to spam", "<all-mail-spam@example.test>")
	mapMessage("msg_all_mail_spam", "<all-mail-spam@example.test>", "[Gmail]/垃圾邮件", 3)

	listSubjects := func(remoteFolder string) (map[string]bool, int) {
		var payload struct {
			Items      []MailMessage `json:"items"`
			TotalCount int           `json:"totalCount"`
		}
		code := admin.do("GET", "/api/mail/external-accounts/"+accountID+"/messages?folder="+url.QueryEscape(remoteFolder), nil, &payload)
		if code != http.StatusOK {
			t.Fatalf("list %s code=%d", remoteFolder, code)
		}
		subjects := map[string]bool{}
		for _, item := range payload.Items {
			subjects[item.Subject] = true
		}
		return subjects, payload.TotalCount
	}

	allMail, total := listSubjects("[Gmail]/所有邮件")
	if total != 1 || len(allMail) != 1 {
		t.Fatalf("all mail total=%d subjects=%v, want only the inbox message", total, allMail)
	}
	if !allMail["kept in inbox"] || allMail["deleted to trash"] || allMail["moved to spam"] {
		t.Fatalf("all mail leaked trashed/spam messages: %v", allMail)
	}
	for remoteFolder, want := range map[string]string{
		"[Gmail]/已删除邮件": "deleted to trash",
		"[Gmail]/垃圾邮件":  "moved to spam",
		"INBOX":         "kept in inbox",
	} {
		subjects, total := listSubjects(remoteFolder)
		if total != 1 || len(subjects) != 1 || !subjects[want] {
			t.Fatalf("folder %s total=%d subjects=%v, want only %q", remoteFolder, total, subjects, want)
		}
	}

	// UIDVALIDITY 重建后同一封邮件会留下两条映射；文件夹计数必须按邮件去重，
	// 「所有邮件」的计数还必须走列表那套「本账号映射 + 排除回收站/垃圾邮件」口径。
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 2, 21, "<all-mail-inbox@example.test>", "msg_all_mail_inbox", 0, now, now); err != nil {
		t.Fatal(err)
	}
	a.saveExternalIMAPFolderSnapshot(t.Context(), accountID, []externalIMAPRemoteFolder{
		{Name: "INBOX"},
		{Name: "[Gmail]/已删除邮件"},
		{Name: "[Gmail]/垃圾邮件"},
		{Name: "[Gmail]/所有邮件"},
	})
	var folderPayload struct {
		Items []ExternalIMAPFolder `json:"items"`
	}
	if code := admin.do("GET", "/api/mail/external-accounts/"+accountID+"/folders", nil, &folderPayload); code != http.StatusOK {
		t.Fatalf("folders code=%d", code)
	}
	counts := map[string][2]int{}
	for _, item := range folderPayload.Items {
		counts[item.Name] = [2]int{item.TotalCount, item.UnreadCount}
	}
	for name, want := range map[string][2]int{
		"INBOX":         {1, 1},
		"[Gmail]/所有邮件":  {1, 1},
		"[Gmail]/已删除邮件": {1, 1},
		"[Gmail]/垃圾邮件":  {1, 1},
	} {
		if counts[name] != want {
			t.Fatalf("folder %s counts=%v, want %v (all=%v)", name, counts[name], want, counts)
		}
	}
}

// isSpamFolderName 与回收站判定共用镜像名口径：全名直接是系统名，或镜像名
// 「外部 · Gmail · 垃圾邮件」的最后一段。用户自建的「垃圾邮件」「广告投放」
// 都不能误判成系统垃圾箱。
func TestIsSpamFolderName(t *testing.T) {
	spam := []string{
		"Spam",
		"Junk",
		"外部 · Gmail · 垃圾邮件",
		"外部 · Gmail · Junk",
		"外部 · Outlook（outi） · Junk Email",
	}
	for _, name := range spam {
		if !isSpamFolderName(name) {
			t.Fatalf("isSpamFolderName(%q)=false want true", name)
		}
	}
	notSpam := []string{
		"",
		"INBOX",
		"收件箱",
		"垃圾邮件",
		"垃圾箱",
		"外部 · Gmail · 收件箱",
		"外部 · Gmail · 广告投放",
		"Trash",
		"外部 · Gmail · 已删除邮件",
	}
	for _, name := range notSpam {
		if isSpamFolderName(name) {
			t.Fatalf("isSpamFolderName(%q)=true want false", name)
		}
	}
}

func TestExternalIMAPAllMailUsesServerRoleForListAndCounts(t *testing.T) {
	a := newExternalOAuthTestApp(t)
	stopTestWorkers(a)
	server, admin := loginTelegramTestAdmin(t, a)
	defer server.Close()
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_server_role", mailbox.UserID, mailbox.ID)
	const allMail = "Gesamter Posteingang"
	a.saveExternalIMAPFolderSnapshot(t.Context(), account.ID, []externalIMAPRemoteFolder{
		{Name: "INBOX", UIDValidity: 1},
		{Name: allMail, Role: externalIMAPFolderRoleAll, UIDValidity: 2},
		{Name: "Trash", Role: "Trash", UIDValidity: 3},
		{Name: "Corbeille", Role: "Trash", UIDValidity: 4},
		{Name: "Indésirables", Role: "Spam", UIDValidity: 5},
		{Name: "Deleted", Role: "Archive", UIDValidity: 6},
	})
	for _, folder := range []struct {
		remote, local, messageID string
		validity                 uint32
	}{
		{"INBOX", "外部 · Inbox", "server-role-inbox", 1},
		{allMail, "外部 · Gesamter Posteingang", "server-role-all", 2},
		{"Trash", "外部 · Trash", "server-role-trash", 3},
		{"Corbeille", "外部 · Test · Corbeille", "server-role-bin", 4},
		{"Indésirables", "外部 · Test · Indésirables", "server-role-junk", 5},
		{"Deleted", "外部 · Test · 已删除邮件", "server-role-archive", 6},
	} {
		id := reconcileTestFolder(t, a, mailbox.ID, folder.local, "")
		reconcileTestState(t, a, account.ID, folder.remote, id, folder.validity)
		reconcileTestMessage(t, a, mailbox.ID, id, folder.messageID)
		reconcileTestMapping(t, a, account.ID, folder.remote, folder.validity, 1, folder.messageID)
	}
	base := "/api/mail/external-accounts/" + account.ID
	var list struct {
		Items      []MailMessage
		TotalCount int
	}
	if code := admin.do("GET", base+"/messages?folder="+url.QueryEscape(allMail), nil, &list); code != http.StatusOK {
		t.Fatalf("messages code=%d, want 200", code)
	}
	got := map[string]bool{}
	for _, message := range list.Items {
		got[message.ID] = true
	}
	if list.TotalCount != 3 || len(list.Items) != 3 || !got["mail_server-role-inbox"] || !got["mail_server-role-all"] || !got["mail_server-role-archive"] {
		t.Errorf("all mail messages=%v total=%d, want inbox, all-mail and archive", got, list.TotalCount)
	}
	var folders struct{ Items []ExternalIMAPFolder }
	if code := admin.do("GET", base+"/folders", nil, &folders); code != http.StatusOK {
		t.Fatalf("folders code=%d, want 200", code)
	}
	found := false
	for _, folder := range folders.Items {
		if folder.Name == allMail {
			found = true
			if folder.Role != externalIMAPFolderRoleAll || folder.TotalCount != 3 || folder.UnreadCount != 3 {
				t.Errorf("all mail folder=%+v, want role All and three unread messages", folder)
			}
		} else if folder.TotalCount != 1 || folder.UnreadCount != 1 {
			t.Errorf("folder=%+v, want each mirror to keep its own unread message", folder)
		}
	}
	if !found {
		t.Fatal("missing server-designated All folder")
	}
}

func TestExternalIMAPAllMailAndRuleRolesExternalDatabases(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			ctx := t.Context()
			account := insertExternalIMAPPendingTestAccount(t, a, "remote", "u", "a")
			folders := []externalIMAPRemoteFolder{{Name: "Corbeille", Role: "Trash"}, {Name: "INBOX", Role: "Inbox"}}
			a.saveExternalIMAPFolderSnapshot(ctx, account.ID, folders)
			bin := reconcileTestFolder(t, a, "a", "外部 · A · Corbeille", "")
			reconcileTestState(t, a, account.ID, "Corbeille", bin, 1)
			reconcileTestState(t, a, account.ID, "INBOX", "f", 1)
			reconcileTestMessage(t, a, "a", bin, "bin")
			reconcileTestMapping(t, a, account.ID, "Corbeille", 1, 1, "bin")
			reconcileTestMapping(t, a, account.ID, "INBOX", 1, 2, "bin")
			reconcileTestMessage(t, a, "a", "f", "inbox")
			reconcileTestMapping(t, a, account.ID, "INBOX", 1, 1, "inbox")
			total, unread, err := a.externalIMAPAllMailCounts(ctx, account, folders)
			if err != nil || total != 1 || unread != 1 {
				t.Fatalf("all mail total=%d unread=%d err=%v", total, unread, err)
			}
			rule := MailRule{Conditions: []MailRuleCondition{{Field: "all"}}, Actions: []MailRuleAction{{Type: "mark-read"}}}
			n, failed, err := a.applyRuleToExistingMessages(ctx, account.UserID, account.MailboxID, rule)
			if err != nil || n != 2 || failed != 0 { // The fixture includes one extra local message.
				t.Fatalf("applied=%d failed=%d err=%v", n, failed, err)
			}
			var read int
			if err := a.db.QueryRow("SELECT is_read FROM messages WHERE id='mail_bin'").Scan(&read); err != nil || read != 0 {
				t.Fatalf("bin read=%d err=%v", read, err)
			}
		})
	}
}
