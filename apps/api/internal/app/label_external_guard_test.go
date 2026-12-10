package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 外部邮箱导入件只在外部视图里出现，标签视图按设计排除导入件。以前单封
// 「添加标签」接口不拦导入件：右键菜单给导入件打了标签会返回 200，行上有色点、
// 侧栏计数也算进去，点标签视图却是 0 封。详情接口对导入件早就 404，这里用同一
// 口径拒绝，本地邮件仍照常可打标签。
func TestLabelingExternalImportIsRejected(t *testing.T) {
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
	accountID := "ximap_label_guard"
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
	importedID, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   mirrorID,
		MessageUID: newID("uid"),
		MessageID:  "<label-guard@example.test>",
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
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "INBOX", 1, 7, "<label-guard@example.test>", importedID, 0, now, now); err != nil {
		t.Fatal(err)
	}

	var errBody struct {
		Error string `json:"error"`
	}
	if code := admin.do("POST", "/api/mail/messages/"+importedID+"/labels", map[string]string{"name": "发票"}, &errBody); code != http.StatusNotFound {
		t.Fatalf("label external import code=%d body=%q, want 404", code, errBody.Error)
	}
	if code := admin.do("DELETE", "/api/mail/messages/"+importedID+"/labels/lbl_missing", nil, nil); code != http.StatusNotFound {
		t.Fatalf("remove label from external import code=%d, want 404", code)
	}
	var importedLabels int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM message_labels WHERE message_id=?`, importedID).Scan(&importedLabels); err != nil {
		t.Fatal(err)
	}
	if importedLabels != 0 {
		t.Fatalf("external import got %d label rows, want 0", importedLabels)
	}

	// 本地邮件照常可打标签（守卫不能误伤普通邮件）。
	inboxID, err := a.ensureFolder(context.Background(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	localID, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   inboxID,
		MessageUID: newID("uid"),
		MessageID:  "<label-local@example.test>",
		Subject:    "local",
		From:       "sender@example.test",
		To:         []string{mailbox.Address},
		SentAt:     a.now(),
		ReceivedAt: a.now(),
		Snippet:    "local",
		BodyText:   "local",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if code := admin.do("POST", "/api/mail/messages/"+localID+"/labels", map[string]string{"name": "发票"}, nil); code != http.StatusOK {
		t.Fatalf("label local message code=%d, want 200", code)
	}
	var localLabels int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM message_labels WHERE message_id=?`, localID).Scan(&localLabels); err != nil {
		t.Fatal(err)
	}
	if localLabels != 1 {
		t.Fatalf("local message has %d label rows, want 1", localLabels)
	}
}

// 写信窗口整个生命周期只用一个 clientToken。响应丢失后用户改了正文再点发送，
// 幂等键就会与上次内容冲突；旧实现把英文 "Idempotency-Key was already used with a
// different request" 交给前端，前端再按 409 吞成「数据已变化，请刷新后重试」，
// 用户无论怎么点都发不出去。这里锁住：同内容重放回同一封、改内容给一条可照着做
// 的中文提示。
func TestWebmailSendIdempotencyConflictIsActionable(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	payload := map[string]any{
		"mailboxId":   mb.ID,
		"to":          []string{"boss@example.test"},
		"subject":     "first subject",
		"text":        "hello",
		"clientToken": "compose-window-1",
	}
	var first MailMessage
	if code := client.do("POST", "/api/mail/send", payload, &first); code != http.StatusCreated {
		t.Fatalf("first send code=%d", code)
	}
	var replay MailMessage
	if code := client.do("POST", "/api/mail/send", payload, &replay); code != http.StatusOK {
		t.Fatalf("same-payload replay code=%d, want 200", code)
	}
	if replay.ID != first.ID {
		t.Fatalf("replay returned message %q, want %q", replay.ID, first.ID)
	}
	changed := map[string]any{
		"mailboxId":   mb.ID,
		"to":          []string{"boss@example.test"},
		"subject":     "edited subject",
		"text":        "hello",
		"clientToken": "compose-window-1",
	}
	var errBody struct {
		Error string `json:"error"`
	}
	if code := client.do("POST", "/api/mail/send", changed, &errBody); code != http.StatusConflict {
		t.Fatalf("edited resend code=%d, want 409", code)
	}
	if !strings.Contains(errBody.Error, "写信窗口") {
		t.Fatalf("conflict message %q is not actionable", errBody.Error)
	}
	if strings.Contains(errBody.Error, "Idempotency-Key") {
		t.Fatalf("conflict message %q leaked the raw protocol error", errBody.Error)
	}
	var keys, sent int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_idempotency_keys WHERE idempotency_key=?`, "compose-window-1").Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if keys != 1 {
		t.Fatalf("idempotency rows=%d, want 1", keys)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND subject IN ('first subject','edited subject')`, mb.ID).Scan(&sent); err != nil {
		t.Fatal(err)
	}
	if sent != 1 {
		t.Fatalf("sent copies=%d, want 1", sent)
	}
}
