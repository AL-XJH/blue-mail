package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	imap "github.com/emersion/go-imap/v2"
	smtpserver "github.com/emersion/go-smtp"
)

// 收件人上限是确定性策略上限，必须回 5xx。回 452 会让客户端把一封永远发不
// 出去的信反复重试，前 100 个收件人一直收不到，最后只剩一封延迟退信。
func TestSubmissionRecipientCapIsPermanent(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	for i := 0; i < maxRecipientsPerMessage; i++ {
		if err := s.Rcpt(fmt.Sprintf("person%d@example.test", i), nil); err != nil {
			t.Fatalf("RCPT #%d: %v", i+1, err)
		}
	}
	err := s.Rcpt("overflow@example.test", nil)
	var smtpErr *smtpserver.SMTPError
	if !errors.As(err, &smtpErr) {
		t.Fatalf("101st RCPT error = %v, want SMTPError", err)
	}
	if smtpErr.Code != 552 {
		t.Fatalf("101st RCPT code = %d, want 552 (permanent policy limit)", smtpErr.Code)
	}
	if smtpErr.EnhancedCode != (smtpserver.EnhancedCode{5, 5, 3}) {
		t.Fatalf("101st RCPT enhanced code = %v, want 5.5.3", smtpErr.EnhancedCode)
	}
}

// isUniqueViolation 曾经把 CHECK / NOT NULL / FOREIGN KEY 失败也判成唯一冲突，
// 调用方于是返回「地址已被占用」或把通知静默丢掉。
func TestIsUniqueViolationOnlyMatchesUniqueConstraints(t *testing.T) {
	a := newTestApp(t)
	if _, err := a.db.Exec(`CREATE TABLE fix_unique(v INTEGER UNIQUE, c INTEGER CHECK (c > 0), n TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TABLE fix_fk(id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TABLE fix_child(ref TEXT REFERENCES fix_fk(id))`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO fix_unique(v,c,n) VALUES(1,1,'x')`); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		stmt string
		want bool
	}{
		{"unique", `INSERT INTO fix_unique(v,c,n) VALUES(1,1,'y')`, true},
		{"check", `INSERT INTO fix_unique(v,c,n) VALUES(2,0,'z')`, false},
		{"not-null", `INSERT INTO fix_unique(v,c,n) VALUES(3,1,NULL)`, false},
		{"foreign-key", `INSERT INTO fix_child(ref) VALUES('missing')`, false},
	}
	for _, tc := range cases {
		_, err := a.db.Exec(tc.stmt)
		if err == nil {
			t.Fatalf("%s: expected constraint failure", tc.name)
		}
		if got := isUniqueViolation(err); got != tc.want {
			t.Fatalf("%s: isUniqueViolation=%v want %v (err=%v)", tc.name, got, tc.want, err)
		}
	}
	if isUniqueViolation(errors.New("constraint failed: CHECK constraint failed: v>0")) {
		t.Fatal("generic 'constraint failed' string must not be treated as a unique violation")
	}
}

// 远端文件夹名直接拼进 Maildir 路径：`../` 段会被写成根外目录，邮件之后既不
// 能从网页移动/删除，也不会被 cleanup 清理。
func TestSanitizeRemoteFolderLocalNameDropsTraversal(t *testing.T) {
	cases := map[string]string{
		"../../../../m08-escape":    "m08-escape",
		"Projects":                  "Projects",
		"[Gmail]/All Mail":          "[Gmail]/All Mail",
		"a/../b":                    "a/b",
		"a/./b":                     "a/b",
		"..":                        "",
		"/":                         "",
		"  spaced  / name ":         "spaced/name",
		"control\x00\x01chars":      "controlchars",
		"windows\\path\\..\\escape": "windows_path_.._escape",
	}
	for input, want := range cases {
		if got := sanitizeRemoteFolderLocalName(input); got != want {
			t.Fatalf("sanitizeRemoteFolderLocalName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestEnsureMaildirFolderDirsRejectsEscape(t *testing.T) {
	a := newTestApp(t)
	base := t.TempDir()
	if err := a.ensureMaildirFolderDirs(base, filepath.Join(base, "Inbox")); err != nil {
		t.Fatalf("in-root folder rejected: %v", err)
	}
	outside := filepath.Join(filepath.Dir(base), "fix-escape-"+filepath.Base(base))
	if err := a.ensureMaildirFolderDirs(base, outside); err == nil {
		t.Fatal("folder outside the maildir root was accepted")
	}
	if _, err := os.Stat(outside); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("escape directory was created: %v", err)
	}
}

// 远端直连的 BODYSTRUCTURE 不带 Content-ID 时，前端建不出 cid→URL 映射，
// 带 logo/签名的邮件内嵌图永远显示不出来。
func TestRemoteAttachmentPartsKeepContentID(t *testing.T) {
	body := &imap.BodyStructureMultiPart{Subtype: "related", Children: []imap.BodyStructure{
		&imap.BodyStructureSinglePart{Type: "text", Subtype: "html", Size: 10},
		&imap.BodyStructureSinglePart{Type: "image", Subtype: "png", ID: "<logo@example.test>", Size: 5, Encoding: "base64"},
	}}
	parts := externalIMAPAttachmentPartsFromBodyStructure(body)
	if len(parts) != 1 {
		t.Fatalf("parts = %d, want 1 (unnamed inline image with Content-ID)", len(parts))
	}
	if parts[0].ContentID != "logo@example.test" {
		t.Fatalf("ContentID = %q, want logo@example.test", parts[0].ContentID)
	}
	if parts[0].Filename != "attachment.bin" {
		t.Fatalf("Filename = %q, want attachment.bin fallback", parts[0].Filename)
	}

	// 普通正文部件不能被当成附件：没有文件名、没有 Content-ID 的 text/html。
	plain := &imap.BodyStructureMultiPart{Subtype: "alternative", Children: []imap.BodyStructure{
		&imap.BodyStructureSinglePart{Type: "text", Subtype: "plain", Size: 10},
		&imap.BodyStructureSinglePart{Type: "text", Subtype: "html", Size: 10},
	}}
	if got := externalIMAPAttachmentPartsFromBodyStructure(plain); len(got) != 0 {
		t.Fatalf("body parts listed as attachments: %+v", got)
	}
}

// 停用/收权只影响「之后入队」是不够的：已经排队的正文在 worker 发送前必须
// 重新校验账号状态与权限，否则管理员刚停用账号，Telegram 里仍会收到旧邮件。
func TestTelegramQueuedNotificationNotSentAfterUserDisabled(t *testing.T) {
	a := newTelegramTestApp(t)
	var mu sync.Mutex
	sent := 0
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = io.WriteString(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/setWebhook") || strings.HasSuffix(r.URL.Path, "/setChatMenuButton") {
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			return
		}
		mu.Lock()
		sent++
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL
	_, client := loginTelegramTestAdmin(t, a)
	if code := client.do("POST", "/api/me/telegram", map[string]any{"botToken": testTelegramBotToken, "chatId": "123456789", "enabled": true, "currentPassword": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("save Telegram code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	inboxID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	insert := func(subject string) string {
		t.Helper()
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID: mailbox.ID, FolderID: inboxID, MessageUID: newID("uid"),
			MessageID: "<" + subject + "@example.test>", Subject: subject,
			From: "sender@example.test", To: []string{mailbox.Address},
			SentAt: a.now(), ReceivedAt: a.now(), Snippet: subject, BodyText: subject,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := insert("queued-before-disable")
	if err := a.applyRuleActions(ctx, mailbox.ID, first, newID("rule"), []MailRuleAction{{Type: "telegram"}}, true); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_outbox WHERE user_id=?`, user.ID).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("queued=%d err=%v, want 1", queued, err)
	}
	if _, err := a.db.Exec(`UPDATE users SET disabled=1 WHERE id=?`, user.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueTelegramNotifications(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	afterDisable := sent
	mu.Unlock()
	if afterDisable != 0 {
		t.Fatalf("disabled user still received %d queued notification(s)", afterDisable)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_outbox WHERE user_id=?`, user.ID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("queued after disable=%d err=%v, want 0 (cancelled)", queued, err)
	}

	// 正对照：重新启用后新入队的通知照常投递，证明拦截只针对失效状态。
	if _, err := a.db.Exec(`UPDATE users SET disabled=0 WHERE id=?`, user.ID); err != nil {
		t.Fatal(err)
	}
	second := insert("after-reenable")
	if err := a.applyRuleActions(ctx, mailbox.ID, second, newID("rule"), []MailRuleAction{{Type: "telegram"}}, true); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueTelegramNotifications(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	afterReenable := sent
	mu.Unlock()
	if afterReenable != 1 {
		t.Fatalf("enabled user deliveries=%d, want 1", afterReenable)
	}
}

// 200 字预算是「消息头 + 正文」的总量：超长主题必须一起截断，否则整条推送
// 可能超过 Telegram 4096 上限被判永久失败，通知直接丢掉。
func TestTelegramHeaderFitsBudget(t *testing.T) {
	long := strings.Repeat("S", 5000)
	card := telegramCardText(long, "PayPal <service@paypal.example>", "", "", "")
	if got := telegramVisibleRuneLen(card); got > 4096 {
		t.Fatalf("visible length=%d, want <= 4096", got)
	}
	normal := telegramCardText("账单通知", "PayPal <service@paypal.example>", "", "", "")
	if !strings.Contains(normal, "账单通知") || !strings.Contains(normal, "PayPal") {
		t.Fatalf("normal header lost: %q", normal)
	}
}

// 状态 webhook 的永久 4xx 曾经被写成 delivered_at：管理端显示「已投递」，
// 又因为没有 delivered_at IS NULL 的行而失去重试入口。
func TestStatusWebhookPermanentFailureIsFailedNotDelivered(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "bad request")
	}))
	defer receiver.Close()
	a.updateConfig(func(cfg *Config) {
		cfg.StatusWebhookURL = receiver.URL
		cfg.StatusWebhookSecret = "permanent-failure-test-secret"
		cfg.StatusWebhookAllowPrivateHosts = true
	})
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"whk_perm", "evt-perm", "send.failed", "", `{"synthetic":true}`, now, now, now); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueStatusWebhooks(context.Background()); err != nil {
		t.Fatal(err)
	}
	var delivered sql.NullString
	var attempts int
	var lastError string
	if err := a.db.QueryRow(`SELECT delivered_at,attempt_count,last_error FROM status_webhook_outbox WHERE id=?`, "whk_perm").Scan(&delivered, &attempts, &lastError); err != nil {
		t.Fatal(err)
	}
	if delivered.Valid {
		t.Fatalf("permanent 4xx wrote delivered_at=%q", delivered.String)
	}
	if attempts != statusWebhookMaxAttempts {
		t.Fatalf("attempts=%d, want %d (stop auto-retry)", attempts, statusWebhookMaxAttempts)
	}
	if !strings.Contains(lastError, "HTTP 400") {
		t.Fatalf("last_error=%q, want HTTP status", lastError)
	}
	var status string
	if err := a.db.QueryRow(`SELECT CASE WHEN delivered_at IS NOT NULL THEN 'delivered' WHEN attempt_count>=10 THEN 'failed' ELSE 'pending' END FROM status_webhook_outbox WHERE id=?`, "whk_perm").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "failed" {
		t.Fatalf("queue_status=%q, want failed", status)
	}
}

// 隐藏文件夹列表读失败不能当成「没有隐藏项」：那会把用户明确隐藏的文件夹重新
// 导入本地镜像并占用配额。函数必须把错误交给调用方（同步路径 fail-closed）。
func TestHiddenFolderReadFailureReturnsError(t *testing.T) {
	a := newTestApp(t)
	if _, err := a.db.Exec(`ALTER TABLE external_imap_hidden_folders RENAME TO external_imap_hidden_folders_broken`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.externalIMAPHiddenFolderSet(context.Background(), "ximap_missing"); err == nil {
		t.Fatal("hidden folder read failure was reported as an empty set (fail-open)")
	}
}

// 投递超过 15 分钟时必须续租：否则 recoverStaleSendQueueItems 把仍在发信的行
// 重置成 queued，同一封邮件被二次投递，收件人收到两封一样的信。
func TestSendQueueLeaseRenewalKeepsActiveDelivery(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	queueID, err := a.enqueueSend(context.Background(), sendQueueInput{
		UserID: user.ID, MailboxID: mb.ID, Source: sendSourceWebmail,
		MailFrom: mb.Address, HeaderFrom: mb.Address,
		Recipients: []string{"person@example.com"},
		MIMEBytes:  []byte("From: admin@blue-mail.local\r\nTo: person@example.com\r\nSubject: slow\r\n\r\nbody"),
		Now:        now,
	})
	if err != nil {
		t.Fatal(err)
	}
	item, err := a.claimSendQueueItem(context.Background(), queueID)
	if err != nil {
		t.Fatal(err)
	}
	if item.LeaseToken == "" {
		t.Fatal("claim did not set a lease token")
	}
	// 14 分钟后续租一次（真实场景里续租由 goroutine 每分钟做）。
	a.setNow(func() time.Time { return now.Add(14 * time.Minute) })
	renewed, err := a.renewSendQueueLease(item)
	if err != nil || !renewed {
		t.Fatalf("renew=%v err=%v, want renewed", renewed, err)
	}
	if err := a.recoverStaleSendQueueItems(context.Background()); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := a.db.QueryRow(`SELECT status FROM send_queue WHERE id=?`, queueID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != sendQueueStatusSending {
		t.Fatalf("status=%q after renewal, want still sending (must not be re-queued)", status)
	}

	// 租约被别的 worker 接管后，原投递方不能再续租。
	if _, err := a.db.Exec(`UPDATE send_queue SET lease_token='lease_taken_over' WHERE id=?`, queueID); err != nil {
		t.Fatal(err)
	}
	renewed, err = a.renewSendQueueLease(item)
	if err != nil {
		t.Fatal(err)
	}
	if renewed {
		t.Fatal("renewal succeeded after the lease was taken over")
	}
}

// 两个标签页同时替换草稿附件时，CAS 冲突失败方只能删自己本次写下的附件。
// 旧实现按「旧快照的补集」回滚，会把胜者刚写入的附件一起删掉（草稿仍标记有
// 附件，附件列表却是空的）。
func TestDraftConflictRollbackKeepsWinnerAttachments(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	draftsID, err := a.ensureFolder(ctx, mb.ID, "Drafts")
	if err != nil {
		t.Fatal(err)
	}
	now := a.now()
	draftID, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mb.ID, FolderID: draftsID, MessageUID: newID("uid"),
		MessageID: "<draft-conflict@example.test>", Subject: "draft",
		From: mb.Address, To: []string{"person@example.test"},
		SentAt: now, ReceivedAt: now, Snippet: "hi", BodyText: "hi", BodyHTML: "<p>hi</p>", IsRead: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := func(name, body string) string {
		t.Helper()
		path, err := a.storeAttachmentWithDB(ctx, a.db, draftID, AttachmentInput{
			Filename: name, ContentType: "text/plain",
			ContentBase64: base64.StdEncoding.EncodeToString([]byte(body)),
		})
		if err != nil || path == "" {
			t.Fatalf("store %s: path=%q err=%v", name, path, err)
		}
		return path
	}
	ourPath := store("stale.txt", "stale")
	winnerPath := store("winner.txt", "winner")

	a.deleteWrittenDraftAttachments(ctx, draftID, []string{ourPath})

	var winnerRows int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM attachments WHERE message_id=? AND storage_path=?`, draftID, winnerPath).Scan(&winnerRows); err != nil {
		t.Fatal(err)
	}
	if winnerRows != 1 {
		t.Fatalf("winner attachment rows=%d, want 1 (conflict rollback must not touch it)", winnerRows)
	}
	if _, err := os.Stat(winnerPath); err != nil {
		t.Fatalf("winner attachment file was removed: %v", err)
	}
	var staleRows int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM attachments WHERE message_id=? AND storage_path=?`, draftID, ourPath).Scan(&staleRows); err != nil {
		t.Fatal(err)
	}
	if staleRows != 0 {
		t.Fatalf("stale attachment rows=%d, want 0", staleRows)
	}
	if _, err := os.Stat(ourPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale attachment file still present: %v", err)
	}
}

// 「分别发送 + 定时」每行都带一份完整附件 payload；单批没有上限时 N 个收件人
// 就是 N 份附件常驻，草稿每次自动保存还要整批读进内存。超过上限要明确拒绝。
func TestScheduledBatchRowCapRejectsOversizedBatch(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	for i := 0; i < maxScheduledBatchRows; i++ {
		if _, err := a.db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,batch_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			newID("sched"), user.ID, mb.ID, nil, "batch_cap_test", `{"to":["queued@example.test"]}`, now.Add(time.Hour).Format(time.RFC3339Nano), "pending", stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	body := map[string]any{
		"mailboxId": mb.ID, "to": []string{"next@example.test"}, "subject": "batch cap",
		"text": "hello", "sendAt": now.Add(2 * time.Hour).Format(time.RFC3339Nano),
		"batchId": "batch_cap_test",
	}
	if code := admin.do("POST", "/api/mail/schedule-send", body, nil); code != http.StatusBadRequest {
		t.Fatalf("oversized scheduled batch code=%d, want 400", code)
	}
	// 同一批次未达上限时仍可继续添加。
	if _, err := a.db.Exec(`DELETE FROM scheduled_sends WHERE batch_id='batch_cap_test' AND id=(SELECT id FROM scheduled_sends WHERE batch_id='batch_cap_test' LIMIT 1)`); err != nil {
		t.Fatal(err)
	}
	if code := admin.do("POST", "/api/mail/schedule-send", body, nil); code != http.StatusCreated {
		t.Fatalf("batch below cap code=%d, want 201", code)
	}
}

// 删除用户是不可逆操作：只凭一个未锁屏的管理员会话就能清空账号，必须要求
// 操作者当前密码，与创建用户/重置密码同一门槛。
func TestAdminDeleteUserRequiresCurrentPassword(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	var target AdminUser
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "reauth-target@example.net", "displayName": "Reauth Target", "role": "user",
		"password": "Password123!", "currentPassword": "ChangeMe123!",
	}, &target); code != http.StatusCreated {
		t.Fatalf("create target=%d", code)
	}
	var body map[string]any
	if code := admin.do("DELETE", "/api/admin/users/"+target.ID, nil, &body); code != http.StatusUnauthorized {
		t.Fatalf("delete without password=%d, want 401", code)
	}
	if code := admin.do("DELETE", "/api/admin/users/"+target.ID, map[string]string{"currentPassword": "wrong-password"}, &body); code != http.StatusUnauthorized {
		t.Fatalf("delete with wrong password=%d, want 401", code)
	}
	var exists int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM users WHERE id=?`, target.ID).Scan(&exists); err != nil || exists != 1 {
		t.Fatalf("user survived rejected deletes: exists=%d err=%v", exists, err)
	}
	if code := admin.do("DELETE", "/api/admin/users/"+target.ID, map[string]string{"currentPassword": "ChangeMe123!"}, &body); code != http.StatusOK {
		t.Fatalf("delete with password=%d, want 200", code)
	}
}

// 同一封信同时投到两个外部账号时，删 A 的副本不能把 B 的远端信一起 EXPUNGE。
// 旧实现删完主行才去查映射（已被摘掉 → 空集），twin 判定把 B 的副本当成
// 「本地邮件」处理。修复点是删除前的账号快照。
func TestDeleteTwinsScopeUsesSnapshotBeforeMappingRemoval(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	inboxID, err := a.ensureFolder(ctx, mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	archiveID, err := a.ensureFolder(ctx, mb.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	stamp := a.now().UTC().Format(time.RFC3339Nano)
	for _, id := range []string{"ximap_a", "ximap_b"} {
		if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,created_at,updated_at)
			VALUES(?,?,?,?, 'imap.example.test',993,'tls','someone@example.test','cipher',?,?)`, id, user.ID, mb.ID, id, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	const messageID = "<twin-scope@example.test>"
	insert := func(folderID, uid string) string {
		t.Helper()
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID: mb.ID, FolderID: folderID, MessageUID: uid, MessageID: messageID,
			Subject: "twin", From: "sender@example.test", To: []string{mb.Address},
			SentAt: a.now(), ReceivedAt: a.now(), Snippet: "twin", BodyText: "twin", IsRead: true,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	msgA := insert(inboxID, newID("uid"))
	msgB := insert(archiveID, newID("uid"))
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES('ximap_a','INBOX',1,1,?,?,0,?,?)`, messageID, msgA, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES('ximap_b','INBOX',1,2,?,?,0,?,?)`, messageID, msgB, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	snapshot, err := a.externalIMAPAccountIDsForMessage(ctx, msgA)
	if err != nil || !snapshot["ximap_a"] || snapshot["ximap_b"] {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	// 模拟主删除已经摘掉 msgA 的映射与本地行。
	if _, err := a.db.Exec(`DELETE FROM external_imap_messages WHERE local_message_id=?`, msgA); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`DELETE FROM messages WHERE id=?`, msgA); err != nil {
		t.Fatal(err)
	}
	a.applyMessageDeleteTwins(ctx, &MailMessage{ID: msgA, MailboxID: mb.ID, FolderID: inboxID, Folder: "Inbox", MessageID: messageID}, snapshot)
	var alive int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, msgB).Scan(&alive); err != nil {
		t.Fatal(err)
	}
	if alive != 1 {
		t.Fatal("same Message-ID copy from another external account was deleted")
	}
}

// 入库时不能用「本系统邮箱名」的清洗规则处理外部地址：normalizeEmail 会删掉
// RFC 5322 合法的 local part 字符（o'brien → obrien），回复就发给另一个人。
func TestMailParsePreservesExternalLocalPart(t *testing.T) {
	a := newTestApp(t)
	raw := strings.Join([]string{
		"From: O'Brien <o'brien@Example.COM>",
		`To: "john doe"@Example.COM`,
		"Subject: local part",
		"Message-ID: <localpart@example.test>",
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=utf-8",
		"",
		"body",
	}, "\r\n")
	msg, _, err := a.parseMaildirMessage([]byte(raw), "")
	if err != nil {
		t.Fatal(err)
	}
	if msg.From != "o'brien@example.com" {
		t.Fatalf("From=%q, want o'brien@example.com", msg.From)
	}
	// net/mail 解引号后 local part 里的空格保留；旧逻辑会把它删成 johndoe。
	if len(msg.To) != 1 || msg.To[0] != "john doe@example.com" {
		t.Fatalf("To=%v, want local part characters preserved", msg.To)
	}
}

// 营销邮件常给 text/html 部件带 name= 或 inline; filename=：不能因此当附件，
// 否则正文为空、附件列表里多一个 .html。
func TestMailParseTreatsNamedHTMLAsBody(t *testing.T) {
	a := newTestApp(t)
	raw := strings.Join([]string{
		"From: sender@example.test",
		"To: admin@blue-mail.local",
		"Subject: named body",
		"Message-ID: <named-body@example.test>",
		"MIME-Version: 1.0",
		`Content-Type: multipart/alternative; boundary="b1"`,
		"",
		"--b1",
		`Content-Type: text/html; name="promo.html"`,
		"Content-Disposition: inline",
		"",
		"<p>hello promo</p>",
		"--b1--",
		"",
	}, "\r\n")
	msg, attachments, err := a.parseMaildirMessage([]byte(raw), "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg.BodyHTML, "hello promo") {
		t.Fatalf("HTML body lost: %q", msg.BodyHTML)
	}
	if len(attachments) != 0 {
		t.Fatalf("named html body listed as attachment: %+v", attachments)
	}
}

// 单个部件 base64 坏掉不能让整封邮件永不入库；正文可读部分保留，坏附件跳过。
func TestMailParseSurvivesBrokenPartEncoding(t *testing.T) {
	a := newTestApp(t)
	raw := strings.Join([]string{
		"From: sender@example.test",
		"To: admin@blue-mail.local",
		"Subject: broken part",
		"Message-ID: <broken-part@example.test>",
		"MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="b1"`,
		"",
		"--b1",
		"Content-Type: text/plain; charset=utf-8",
		"",
		"readable body",
		"--b1",
		"Content-Type: application/octet-stream",
		`Content-Disposition: attachment; filename="bad.bin"`,
		"Content-Transfer-Encoding: base64",
		"",
		"!!!!not-base64!!!!",
		"--b1--",
		"",
	}, "\r\n")
	msg, attachments, err := a.parseMaildirMessage([]byte(raw), "")
	if err != nil {
		t.Fatalf("broken part failed the whole message: %v", err)
	}
	if !strings.Contains(msg.BodyText, "readable body") {
		t.Fatalf("readable body lost: %q", msg.BodyText)
	}
	if len(attachments) != 0 {
		t.Fatalf("corrupt attachment stored: %+v", attachments)
	}
}

// 远端 \Flagged 必须跟着导入：否则手机上已加星的邮件在网页显示未加星，maildir
// 文件名也不带 S 旗标，下一轮扫描还会按文件把库里的星标改回去。
func TestExternalImportCopiesRemoteStarFlag(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	stamp := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,created_at,updated_at)
		VALUES('ximap_star',?,?,'gmail','imap.gmail.com',993,'tls','someone@gmail.com','cipher',?,?)`, user.ID, mb.ID, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	account, err := a.externalIMAPAccountByID(ctx, "ximap_star")
	if err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(ctx, mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.Join([]string{
		"From: sender@example.test",
		"To: someone@gmail.com",
		"Subject: starred import",
		"Message-ID: <starred-import@example.test>",
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=utf-8",
		"",
		"body",
	}, "\r\n")
	item := externalIMAPRemoteMessage{UID: 7, UIDValidity: 1, IsRead: true, IsStarred: true, ReceivedAt: a.now()}
	imported, skipped, err := a.importExternalIMAPMessage(ctx, account, externalIMAPRemoteFolder{Name: "INBOX"}, inboxID, false, item, []byte(raw))
	if err != nil || skipped || !imported {
		t.Fatalf("imported=%v skipped=%v err=%v", imported, skipped, err)
	}
	var starred int
	if err := a.db.QueryRow(`SELECT is_starred FROM messages WHERE message_id=?`, "<starred-import@example.test>").Scan(&starred); err != nil {
		t.Fatal(err)
	}
	if starred != 1 {
		t.Fatal("remote \\Flagged was not copied into is_starred")
	}
}

// key 模式没有保存入口（saveBackupEncryption 只存 password），视图里那个
// 永远为 false 的 environmentKeyConfigured 已删除；这里锁住「未配密钥时接口
// 明确不可用」的契约，避免又冒出一个「看起来支持、实际没实现」的字段。
func TestBackupEncryptionUnavailableWithoutServerKey(t *testing.T) {
	_, admin, _ := newAdminPaginationTest(t)
	if code := admin.do("GET", "/api/admin/backups/encryption", nil, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("get encryption without key=%d, want 503", code)
	}
}
