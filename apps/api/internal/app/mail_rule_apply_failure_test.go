package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// blockRuleMoveTarget 在目标文件夹里预建一个同名目录，让 os.Rename 失败。
// 返回目标路径，调用方不必关心 Maildir 文件名细节。
func blockRuleMoveTarget(t *testing.T, a *App, mailboxID, folderName, messageID string) string {
	t.Helper()
	mb, err := a.maildirMailboxByID(context.Background(), mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	var rawPath string
	var read, starred int
	if err := a.db.QueryRow(`SELECT COALESCE(raw_path,''),is_read,is_starred FROM messages WHERE id=?`, messageID).Scan(&rawPath, &read, &starred); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(a.config().MaildirRoot, mb.Domain, mb.LocalPart, "Maildir")
	folderBase := maildirFolderPath(base, folderName)
	// moveMessageMaildir 按库里的已读/星标状态重建文件名，测试也要用同一套。
	target := maildirPathWithFlags(filepath.Join(folderBase, "cur", filepath.Base(rawPath)), read != 0, starred != 0)
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	return target
}

func TestApplyRuleToExistingReportsIMAPMappingReadFailure(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	mailboxID := adminMailboxIDForTest(t, a)
	inbox, err := a.ensureFolder(t.Context(), mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := a.ensureFolder(t.Context(), mailboxID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	const sender = "mapping-read@example.test"
	failed := seedRuleMessage(t, a, mailboxID, inbox, sender, "First")
	good := seedRuleMessage(t, a, mailboxID, inbox, sender, "Second")

	// The detail query reads both IDs together. Only the single-message lookup fails.
	instance := cloneTestApp(a)
	fault := errors.New("mapping read failed")
	instance.db = sql.OpenDB(backupReadFaultConnector{
		adminCountingConnector{a.db.Driver(), sqliteDSN(a.config().DBPath), &adminSQLCounts{}}, failed, fault,
	})
	defer instance.db.Close()
	instance.db.SetMaxOpenConns(1)
	server, admin := loginTelegramTestAdmin(t, instance)
	defer server.Close()
	var rule MailRule
	code := admin.do("POST", "/api/me/rules", map[string]any{
		"mailboxId": mailboxID, "name": "archive existing", "applyToExisting": true,
		"conditions": []MailRuleCondition{{Field: "from", Operator: "ends-with", Value: sender}},
		"actions":    []MailRuleAction{{Type: "archive"}},
	}, &rule)
	if code != http.StatusCreated || rule.AppliedExistingCount != 1 || rule.AppliedExistingFailed != 1 {
		t.Errorf("status=%d applied=%d failed=%d, want 201/1/1", code, rule.AppliedExistingCount, rule.AppliedExistingFailed)
	}
	if folderIDOfMessage(t, a, failed) != inbox || folderIDOfMessage(t, a, good) != archive {
		t.Error("only the message with a successful mapping lookup should move")
	}
	if err := instance.applyRuleFolderMove(t.Context(), mailboxID, failed, "Archive", nil); !errors.Is(err, fault) {
		t.Errorf("archive error=%v, want mapping read failure", err)
	}
}

func seedRuleMessage(t *testing.T, a *App, mailboxID, inboxID, from, name string) string {
	t.Helper()
	ctx := context.Background()
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	msg := storedMessage{
		MailboxID:  mailboxID,
		FolderID:   inboxID,
		MessageUID: newID("uid"),
		MessageID:  "<rule-fail-" + newID("x") + "@example.test>",
		Subject:    "hello",
		From:       from,
		FromName:   name,
		To:         []string{mb.Address},
		SentAt:     now,
		ReceivedAt: now,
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
	var rawPath string
	if err := a.db.QueryRow(`SELECT COALESCE(raw_path,'') FROM messages WHERE id=?`, id).Scan(&rawPath); err != nil {
		t.Fatal(err)
	}
	if rawPath == "" {
		t.Fatalf("message %s has no raw path", id)
	}
	return id
}

func folderIDOfMessage(t *testing.T, a *App, messageID string) string {
	t.Helper()
	var folderID string
	if err := a.db.QueryRow(`SELECT COALESCE(folder_id,'') FROM messages WHERE id=?`, messageID).Scan(&folderID); err != nil {
		t.Fatal(err)
	}
	return folderID
}

// 单封动作失败不能中止同一封的后续动作：以前 move 失败直接 return，
// 规则里配置的「标星/加标签」全部静默丢失。
func TestApplyRuleActionsContinueAfterOneActionFails(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ensureFolder(ctx, mailboxID, "Receipts"); err != nil {
		t.Fatal(err)
	}
	messageID := seedRuleMessage(t, a, mailboxID, inboxID, "alice@example.test", "Alice")
	blockRuleMoveTarget(t, a, mailboxID, "Receipts", messageID)

	err = a.applyRuleActions(ctx, mailboxID, messageID, "rule-test", []MailRuleAction{
		{Type: "move", Value: "Receipts"},
		{Type: "star"},
	}, false)
	if err == nil {
		t.Fatal("expected the blocked move to report an error")
	}
	var starred int
	if err := a.db.QueryRow(`SELECT is_starred FROM messages WHERE id=?`, messageID).Scan(&starred); err != nil {
		t.Fatal(err)
	}
	if starred != 1 {
		t.Fatalf("is_starred=%d, want 1: a failed move must not skip the following star action", starred)
	}
}

// 「应用到已有邮件」单封失败不能中止整批，响应里必须给出失败封数，
// 否则用户只看到「已应用 N 封」，不知道有一批邮件没动。
func TestApplyRuleToExistingContinuesAfterMessageFailureAndReportsFailures(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	receiptsID, err := a.ensureFolder(ctx, mailboxID, "Receipts")
	if err != nil {
		t.Fatal(err)
	}
	goodID := seedRuleMessage(t, a, mailboxID, inboxID, "alice@example.test", "Alice")
	blockedID := seedRuleMessage(t, a, mailboxID, inboxID, "bob@example.test", "Bob")
	blockRuleMoveTarget(t, a, mailboxID, "Receipts", blockedID)

	var rule MailRule
	if code := client.do("POST", "/api/me/rules", map[string]any{
		"mailboxId":       mailboxID,
		"name":            "move receipts",
		"matchMode":       "all",
		"conditions":      []map[string]string{{"field": "from", "operator": "ends-with", "value": "@example.test"}},
		"actions":         []map[string]string{{"type": "move", "value": "Receipts"}},
		"applyToExisting": true,
	}, &rule); code != http.StatusCreated {
		t.Fatalf("create rule code=%d", code)
	}
	if rule.AppliedExistingCount != 1 {
		t.Fatalf("applied existing=%d, want 1", rule.AppliedExistingCount)
	}
	if rule.AppliedExistingFailed != 1 {
		t.Fatalf("applied existing failed=%d, want 1", rule.AppliedExistingFailed)
	}
	if got := folderIDOfMessage(t, a, goodID); got != receiptsID {
		t.Fatalf("good message folder=%q, want Receipts %q", got, receiptsID)
	}
	if got := folderIDOfMessage(t, a, blockedID); got != inboxID {
		t.Fatalf("blocked message folder=%q, want Inbox %q", got, inboxID)
	}
}
