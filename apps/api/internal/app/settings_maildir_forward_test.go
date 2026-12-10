package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 显式 null 不能当成「关掉」：以前 {"twoFactorEnabled":null} 会被当作已提交，
// 把安全开关静默写成 false、把 maildirRoot 清空。
func TestSettingsNullValuesAreTreatedAsOmitted(t *testing.T) {
	a := newTestApp(t)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) {
		cfg.TwoFactorEnabled = true
		cfg.MaildirRoot = root
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	body := json.RawMessage(`{"siteTitle":"Null Test","twoFactorEnabled":null,"maildirRoot":null}`)
	if code := admin.do("POST", "/api/admin/settings", body, nil); code != http.StatusOK {
		t.Fatalf("null settings update=%d", code)
	}
	cfg := a.config()
	if cfg.SiteTitle != "Null Test" {
		t.Fatalf("siteTitle=%q", cfg.SiteTitle)
	}
	if !cfg.TwoFactorEnabled {
		t.Fatal("explicit null disabled twoFactorEnabled")
	}
	if cfg.MaildirRoot != root {
		t.Fatalf("explicit null changed maildirRoot: %q", cfg.MaildirRoot)
	}
}

// maildirRoot 写空或写成不可用目录会让 maildir 同步静默停摆，而 /readyz 空值
// 分支仍报 ready。保存时就必须挡住。
func TestSettingsRejectsUnusableMaildirRoot(t *testing.T) {
	a := newTestApp(t)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}

	if code := admin.do("POST", "/api/admin/settings", map[string]any{"maildirRoot": ""}, nil); code != http.StatusBadRequest {
		t.Fatalf("empty maildirRoot=%d, want 400", code)
	}
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if code := admin.do("POST", "/api/admin/settings", map[string]any{"maildirRoot": missing}, nil); code != http.StatusBadRequest {
		t.Fatalf("missing maildirRoot=%d, want 400", code)
	}
	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := admin.do("POST", "/api/admin/settings", map[string]any{"maildirRoot": filePath}, nil); code != http.StatusBadRequest {
		t.Fatalf("file maildirRoot=%d, want 400", code)
	}
	if got := a.config().MaildirRoot; got != root {
		t.Fatalf("rejected saves changed maildirRoot: %q", got)
	}

	// 不带该字段的部分更新不受影响；可写但不是投递目录的新路径要被拒。
	if code := admin.do("POST", "/api/admin/settings", map[string]any{"siteTitle": "Partial"}, nil); code != http.StatusOK {
		t.Fatalf("partial update=%d", code)
	}
	notTree := t.TempDir()
	if code := admin.do("POST", "/api/admin/settings", map[string]any{"maildirRoot": notTree}, nil); code != http.StatusBadRequest {
		t.Fatalf("writable non-delivery maildirRoot=%d, want 400", code)
	}
	if got := a.config().MaildirRoot; got != root {
		t.Fatalf("non-delivery root was saved: %q", got)
	}

	// 真正的投递树（含 <domain>/<localpart>/Maildir）可以保存。
	mb, err := a.mailboxByID(context.Background(), adminMailboxIDForTest(t, a))
	if err != nil {
		t.Fatal(err)
	}
	domain := strings.SplitN(mb.Address, "@", 2)[1]
	next := t.TempDir()
	if err := os.MkdirAll(filepath.Join(next, domain, mb.LocalPart, "Maildir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code := admin.do("POST", "/api/admin/settings", map[string]any{"maildirRoot": next}, nil); code != http.StatusOK {
		t.Fatalf("valid maildirRoot=%d", code)
	}
	if got := a.config().MaildirRoot; got != next {
		t.Fatalf("maildirRoot=%q, want %q", got, next)
	}
}

// 规则转发要与 Telegram 推送同口径：补同步进来的历史邮件不该被整批转发出去。
func TestRuleForwardSkipsBackfilledOldMail(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) {
		cfg.MaildirRoot = t.TempDir()
		cfg.TelegramNotifyMaxAgeMinutes = 60
		cfg.SMTPHost = "127.0.0.1"
		cfg.SMTPPort = "1"
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	target := "destination@example.test"
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.saveForwardAddressState(ctx, mb.UserID, "", forwardAddressState{
		ID: forwardAddressID(target), Email: target, VerifiedAt: now, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	var rule MailRule
	if code := admin.do("POST", "/api/me/rules", map[string]any{
		"mailboxId": mailboxID, "name": "forward all", "conditions": []map[string]string{{"field": "all"}},
		"actions": []map[string]string{{"type": "forward", "value": target}},
	}, &rule); code != http.StatusCreated {
		t.Fatalf("create forward rule code=%d rule=%+v", code, rule)
	}

	insert := func(received time.Time, subject string) string {
		t.Helper()
		msg := storedMessage{
			MailboxID:  mailboxID,
			FolderID:   inboxID,
			MessageUID: newID("uid"),
			MessageID:  "<forward-age-" + newID("x") + "@example.test>",
			Subject:    subject,
			From:       "sender@example.test",
			To:         []string{mb.Address},
			SentAt:     received,
			ReceivedAt: received,
			Snippet:    "body",
			BodyText:   "body",
		}
		id, err := a.insertMessage(ctx, msg, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.writeStoredMessageToMaildir(ctx, id, msg, nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	forwardCount := func() int {
		t.Helper()
		var count int
		if err := a.db.QueryRow(`SELECT COUNT(1) FROM send_queue WHERE source LIKE 'rule_forward:%'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	oldID := insert(a.now().UTC().Add(-72*time.Hour), "backfilled history")
	a.applyInboundControls(ctx, oldID, mailboxID, "sender@example.test", "backfilled history")
	if got := forwardCount(); got != 0 {
		t.Fatalf("old message was forwarded: queue rows=%d", got)
	}

	freshID := insert(a.now().UTC(), "just arrived")
	a.applyInboundControls(ctx, freshID, mailboxID, "sender@example.test", "just arrived")
	if got := forwardCount(); got != 1 {
		t.Fatalf("fresh message queue rows=%d, want 1", got)
	}

	// 0 表示不限制：关掉年龄门后旧邮件也要转发。
	a.updateConfig(func(cfg *Config) { cfg.TelegramNotifyMaxAgeMinutes = 0 })
	olderID := insert(a.now().UTC().Add(-72*time.Hour), "history again")
	a.applyInboundControls(ctx, olderID, mailboxID, "sender@example.test", "history again")
	if got := forwardCount(); got != 2 {
		t.Fatalf("age gate 0 queue rows=%d, want 2", got)
	}
}

// 取消发信队列项要把 mime_base64 一起清掉，否则整封（含附件）在 30 天清理
// 窗口内一直躺在库和备份里。
func TestCancelSendQueueClearsStoredPayload(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	a.updateConfig(func(cfg *Config) { cfg.SMTPPort = "1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(context.Background(), mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	var sent MailMessage
	if code := admin.do("POST", "/api/mail/send", map[string]any{"to": []string{"other@example.test"}, "subject": "cancel me", "text": "payload"}, &sent); code != http.StatusCreated {
		t.Fatalf("send code=%d", code)
	}
	var queueID, payload string
	if err := a.db.QueryRow(`SELECT id, mime_base64 FROM send_queue WHERE mailbox_id=? AND sent_message_id=? ORDER BY created_at DESC, id DESC LIMIT 1`, mb.ID, sent.ID).Scan(&queueID, &payload); err != nil {
		t.Fatal(err)
	}
	if payload == "" {
		t.Fatal("queued message has no payload to clear")
	}
	if code := admin.do("DELETE", "/api/mail/send-queue/"+queueID, nil, nil); code != http.StatusOK {
		t.Fatalf("cancel code=%d", code)
	}
	var status, stored string
	if err := a.db.QueryRow(`SELECT status, mime_base64 FROM send_queue WHERE id=?`, queueID).Scan(&status, &stored); err != nil {
		t.Fatal(err)
	}
	if status != sendQueueStatusCanceled {
		t.Fatalf("status=%q, want canceled", status)
	}
	if stored != "" {
		t.Fatalf("canceled queue item still stores %d bytes of MIME", len(stored))
	}
}
