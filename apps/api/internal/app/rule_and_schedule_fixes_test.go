package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func insertRuleTestMessage(t *testing.T, a *App, mailboxID, inboxID, from, fromName string) string {
	t.Helper()
	now := a.now().UTC()
	id, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  mailboxID,
		FolderID:   inboxID,
		MessageUID: newID("uid"),
		MessageID:  "<rule-" + newID("x") + "@example.test>",
		Subject:    "rule test",
		From:       from,
		FromName:   fromName,
		To:         []string{"me@example.test", "Boss <boss@example.test>"},
		CC:         []string{"cc@example.test"},
		SentAt:     now,
		ReceivedAt: now,
		Snippet:    "body",
		BodyText:   "body",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// 发件人「等于/开头是/结尾是」必须针对地址本身。旧实现用 "addr display-name"
// 拼串，正常带显示名的来信 equals 永远不命中，not-equals 会命中所有来信。
func TestRuleFromExactOperatorsUseAddressNotCombinedText(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id := insertRuleTestMessage(t, a, mailboxID, inboxID, "alice@example.test", "Alice Wonder")
	msg, ok := a.ruleMessageByID(ctx, id)
	if !ok {
		t.Fatal("ruleMessageByID failed")
	}
	match := func(field, operator, value string) bool {
		return ruleConditionMatches(MailRuleCondition{Field: field, Operator: operator, Value: value}, msg)
	}
	for _, tc := range []struct {
		name                   string
		field, operator, value string
		want                   bool
	}{
		{"equals address", "from", "equals", "alice@example.test", true},
		{"equals address with case", "from", "equals", "ALICE@example.test", true},
		{"not-equals same address", "from", "not-equals", "alice@example.test", false},
		{"ends-with domain", "from", "ends-with", "@example.test", true},
		{"starts-with local part", "from", "starts-with", "alice@", true},
		{"contains display name still works", "from", "contains", "alice wonder", true},
		{"to equals one of several", "to", "equals", "boss@example.test", true},
		{"to not-equals listed recipient", "to", "not-equals", "boss@example.test", false},
		{"cc ends-with", "cc", "ends-with", "@example.test", true},
	} {
		if got := match(tc.field, tc.operator, tc.value); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
	other := ruleMessage{From: "bob@example.test Bob"}
	if !ruleConditionMatches(MailRuleCondition{Field: "from", Operator: "not-equals", Value: "alice@example.test"}, other) {
		t.Fatal("not-equals must still match a different sender")
	}
}

// 单独锁字段填充：上面的主用例要保持能在旧代码上编译（用来做红绿对照），
// 不能直接引用新字段。
func TestRuleMessageByIDPopulatesAddressFields(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id := insertRuleTestMessage(t, a, mailboxID, inboxID, "alice@example.test", "Alice Wonder")
	msg, ok := a.ruleMessageByID(ctx, id)
	if !ok {
		t.Fatal("ruleMessageByID failed")
	}
	if msg.FromAddress != "alice@example.test" || msg.FromName != "Alice Wonder" {
		t.Fatalf("from address=%q name=%q", msg.FromAddress, msg.FromName)
	}
	if len(msg.ToAddrs) < 3 {
		t.Fatalf("to candidates=%v", msg.ToAddrs)
	}
}

func TestScheduledSendSkipsDisabledUser(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE users SET disabled=1 WHERE id=?`, mb.UserID); err != nil {
		t.Fatal(err)
	}
	payload := scheduledSendPayload{MailboxID: mailboxID, To: []string{"recipient@example.test"}, Subject: "disabled user", Text: "body"}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	id := newID("sched")
	if _, err := a.db.ExecContext(ctx, `INSERT INTO scheduled_sends (id,user_id,mailbox_id,draft_id,payload_json,send_at,status,created_at,updated_at) VALUES (?,?,?,NULL,?,?,'pending',?,?)`, id, mb.UserID, mailboxID, string(raw), now, now, now); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM send_queue`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	a.processScheduledSend(ctx, id, mailboxID, "", string(raw))
	var status, message string
	if err := a.db.QueryRowContext(ctx, `SELECT status,error FROM scheduled_sends WHERE id=?`, id).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || !strings.Contains(message, "permission revoked") {
		t.Fatalf("disabled user schedule status=%q error=%q", status, message)
	}
	var after int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM send_queue`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("disabled user still enqueued mail: %d -> %d", before, after)
	}
}

func createDraftAndSchedule(t *testing.T, a *App, client *testClient, mailboxID string) (ScheduledSend, string, string) {
	t.Helper()
	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", map[string]any{"mailboxId": mailboxID, "subject": "cancel me", "text": "body"}, &draft); code != http.StatusCreated {
		t.Fatalf("create draft code=%d", code)
	}
	var schedule ScheduledSend
	sendAt := a.now().Add(2 * time.Hour).UTC().Format(time.RFC3339Nano)
	if code := client.do("POST", "/api/mail/schedule-send", map[string]any{
		"mailboxId": mailboxID,
		"draftId":   draft.ID,
		"to":        []string{"recipient@example.test"},
		"subject":   "cancel me",
		"text":      "body",
		"sendAt":    sendAt,
	}, &schedule); code != http.StatusCreated {
		t.Fatalf("schedule code=%d", code)
	}
	var payload string
	if err := a.db.QueryRow(`SELECT payload_json FROM scheduled_sends WHERE id=?`, schedule.ID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	return schedule, draft.ID, payload
}

// 删除草稿必须取消它的定时发送：payload 是整封快照，到点仍会发出。
func TestDeletingDraftCancelsScheduledSend(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	schedule, draftID, payload := createDraftAndSchedule(t, a, client, mailboxID)
	if code := client.do("DELETE", "/api/mail/drafts/"+draftID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete draft code=%d", code)
	}
	var status, storedPayload, message string
	if err := a.db.QueryRow(`SELECT status,payload_json,error FROM scheduled_sends WHERE id=?`, schedule.ID).Scan(&status, &storedPayload, &message); err != nil {
		t.Fatal(err)
	}
	if status != "canceled" || storedPayload != "" || !strings.Contains(message, "草稿已删除") {
		t.Fatalf("after deleting draft status=%q payload=%d bytes error=%q", status, len(storedPayload), message)
	}
	var before int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_queue`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	a.processScheduledSend(context.Background(), schedule.ID, mailboxID, draftID, payload)
	var after int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_queue`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("canceled schedule still enqueued mail: %d -> %d", before, after)
	}
}

// 列表里「删除」草稿实际是移进回收站，draft_id 还在；到点前必须重新确认
// 草稿仍在草稿箱，否则照样会发。
func TestScheduledSendCancelsWhenDraftMovedOutOfDrafts(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	schedule, draftID, payload := createDraftAndSchedule(t, a, client, mailboxID)
	if code := client.do("POST", "/api/mail/messages/"+draftID+"/move", map[string]any{"folder": "Trash"}, nil); code != http.StatusOK {
		t.Fatalf("move draft code=%d", code)
	}
	a.processScheduledSend(context.Background(), schedule.ID, mailboxID, draftID, payload)
	var status, message string
	if err := a.db.QueryRow(`SELECT status,error FROM scheduled_sends WHERE id=?`, schedule.ID).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != "canceled" || !strings.Contains(message, "草稿已删除或移出草稿箱") {
		t.Fatalf("moved draft schedule status=%q error=%q", status, message)
	}
}

// OpenAPI 与 webmail 对「整封超过发送上限」必须给同一个 413；500 会让 API
// 客户端把它当服务端故障并带整份附件重试。
func TestOpenAPIOversizeSendReturns413(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1"; c.SubmissionMaxMessageMB = 1 })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	token := createTestAPIToken(t, admin, "oversize-open-api")
	open := &testClient{t: t, server: ts, bearer: token}
	mailboxID := adminMailboxIDForTest(t, a)
	code := open.do("POST", "/api/open/send", map[string]any{
		"mailboxId": mailboxID,
		"to":        []string{"recipient@example.test"},
		"subject":   "too large",
		"text":      strings.Repeat("x", (1<<20)+1),
	}, &map[string]any{})
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize open api send code=%d, want 413", code)
	}
}
