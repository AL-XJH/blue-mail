package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 显示名是发件人可任意来源不符的文本，from 的精确类操作符不能拿它当候选。
func TestRuleFromExactOperatorsIgnoreDisplayName(t *testing.T) {
	msg := ruleMessage{FromAddress: "attacker@evil.test", FromName: "boss@example.com"}
	cases := []struct {
		operator string
		value    string
		want     bool
	}{
		{"equals", "boss@example.com", false},
		{"starts-with", "boss@", false},
		{"ends-with", "@example.com", false},
		{"not-equals", "boss@example.com", true},
		{"equals", "attacker@evil.test", true},
		{"ends-with", "@evil.test", true},
	}
	for _, tc := range cases {
		cond := MailRuleCondition{Field: "from", Operator: tc.operator, Value: tc.value}
		if got := ruleConditionMatches(cond, msg); got != tc.want {
			t.Errorf("from %s %q = %v, want %v", tc.operator, tc.value, got, tc.want)
		}
	}
}

// 规则给外部邮箱导入件打标签会留下「列表看不见、标签计数有」的幽灵关联。
func TestRuleLabelActionSkipsExternalImport(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	accountID, inboxMirror, _ := seedMirrorAccount(t, a, user.ID, mailbox.ID)
	messageID := insertExternalMappedMessage(t, a, mailbox.ID, inboxMirror, accountID, "INBOX", "rule-label-import")
	label, err := a.ensureLabel(ctx, mailbox.ID, "规则外部标签", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.applyRuleActions(ctx, mailbox.ID, messageID, "rule-label", []MailRuleAction{
		{Type: "label", Value: "规则外部标签", LabelID: label.ID},
	}, false); err != nil {
		t.Fatalf("applyRuleActions: %v", err)
	}
	var links int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM message_labels WHERE message_id=? AND label_id=?`, messageID, label.ID).Scan(&links); err != nil {
		t.Fatal(err)
	}
	if links != 0 {
		t.Fatalf("external import was labeled %d time(s), want 0", links)
	}
}

// 规则引用的标签被删掉后，命中新邮件时不能按名字把同名标签重建出来。
func TestRuleLabelActionDoesNotResurrectDeletedLabel(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	inboxID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	label, err := a.ensureLabel(ctx, mailbox.ID, "已删除标签", "")
	if err != nil {
		t.Fatal(err)
	}
	messageID, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mailbox.ID, FolderID: inboxID, MessageUID: newID("uid"),
		MessageID: "<rule-label-resurrect@example.test>", Subject: "resurrect",
		From: "sender@example.test", To: []string{mailbox.Address},
		SentAt: a.now(), ReceivedAt: a.now(), Snippet: "x", BodyText: "x",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`DELETE FROM mail_labels WHERE id=?`, label.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.applyRuleActions(ctx, mailbox.ID, messageID, "rule-label", []MailRuleAction{
		{Type: "label", Value: "已删除标签", LabelID: label.ID},
	}, false); err != nil {
		t.Fatalf("applyRuleActions: %v", err)
	}
	var labels int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM mail_labels WHERE mailbox_id=? AND lower(name)=lower(?)`, mailbox.ID, "已删除标签").Scan(&labels); err != nil {
		t.Fatal(err)
	}
	if labels != 0 {
		t.Fatalf("deleted label was recreated %d time(s)", labels)
	}
	var links int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM message_labels WHERE message_id=?`, messageID).Scan(&links); err != nil {
		t.Fatal(err)
	}
	if links != 0 {
		t.Fatalf("message got %d label link(s) for a deleted label", links)
	}
}

// 建规则时 labelId 必须真实存在于操作者名下。
func TestCreateRuleRejectsUnknownLabelID(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	var body map[string]any
	if code := admin.do("POST", "/api/me/rules", map[string]any{
		"mailboxId": mailbox.ID,
		"name":      "坏标签规则",
		"matchMode": "all",
		"conditions": []map[string]any{
			{"field": "subject", "operator": "contains", "value": "invoice"},
		},
		"actions": []map[string]any{
			{"type": "label", "value": "", "labelId": "lbl_does_not_exist"},
		},
	}, &body); code != http.StatusBadRequest {
		t.Fatalf("rule with unknown labelId code=%d body=%v, want 400", code, body)
	}
}

// 「应用到已有邮件」不执行 Telegram 推送，就不该报告已应用 N 封。
func TestApplyRuleToExistingTelegramOnlyReportsZero(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	inboxID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mailbox.ID, FolderID: inboxID, MessageUID: newID("uid"),
		MessageID: "<rule-telegram-existing@example.test>", Subject: "tg",
		From: "sender@example.test", To: []string{mailbox.Address},
		SentAt: a.now(), ReceivedAt: a.now(), Snippet: "x", BodyText: "x",
	}, nil); err != nil {
		t.Fatal(err)
	}
	rule := MailRule{
		ID: "rule-telegram", UserID: user.ID, MailboxID: mailbox.ID,
		Conditions: []MailRuleCondition{{Field: "all"}},
		Actions:    []MailRuleAction{{Type: "telegram"}},
	}
	applied, failed, err := a.applyRuleToExistingMessages(ctx, user.ID, mailbox.ID, rule)
	if err != nil {
		t.Fatalf("applyRuleToExistingMessages: %v", err)
	}
	if applied != 0 || failed != 0 {
		t.Fatalf("telegram-only rule reported applied=%d failed=%d, want 0/0", applied, failed)
	}
}
