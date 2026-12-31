package app

import (
	"context"
	"testing"
	"time"
)

// 附件条件的精确运算符必须逐个附件比较。旧实现把「文件名 MIME」拼成一个
// 字符串：attachment equals invoice.pdf 永远不命中；attachment not-equals
// invoice.pdf 对带该附件的邮件也为 true——配上 move Trash 与「应用到现有邮件」
// 会把整个邮箱搬进回收站。
func TestRuleAttachmentExactOperatorsUsePerAttachmentValues(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	withAttachment := insertRuleTestMessage(t, a, mailboxID, inboxID, "billing@example.test", "Billing")
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES(?,?,?,?,?,?,?)`,
		newID("att"), withAttachment, "invoice-2026.pdf", "application/pdf", 1024, "", a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	withoutAttachment := insertRuleTestMessage(t, a, mailboxID, inboxID, "friend@example.test", "Friend")

	assertMatch := func(label string, msg ruleMessage, operator, value string, want bool) {
		t.Helper()
		condition := MailRuleCondition{Field: "attachment", Operator: operator, Value: value}
		if got := ruleConditionMatches(condition, msg); got != want {
			t.Errorf("%s: attachment %s %q = %v, want %v", label, operator, value, got, want)
		}
		batch, err := a.matchingRuleMessagesByIDs(ctx, []string{msg.ID}, MailRule{Conditions: []MailRuleCondition{condition}})
		if err != nil || (len(batch) == 1) != want {
			t.Errorf("batch: attachment %s %q matches=%d want=%v err=%v", operator, value, len(batch), want, err)
		}
	}
	check := func(label string, msg ruleMessage) {
		t.Helper()
		assertMatch(label, msg, "equals", "invoice-2026.pdf", true)
		assertMatch(label, msg, "equals", "INVOICE-2026.PDF", true)
		assertMatch(label, msg, "equals", "application/pdf", true)
		assertMatch(label, msg, "not-equals", "invoice-2026.pdf", false)
		assertMatch(label, msg, "not-equals", "receipt.pdf", true)
		assertMatch(label, msg, "starts-with", "invoice", true)
		assertMatch(label, msg, "ends-with", ".pdf", true)
		assertMatch(label, msg, "contains", "invoice", true)
	}

	single, ok := a.ruleMessageByID(ctx, withAttachment)
	if !ok {
		t.Fatal("ruleMessageByID failed")
	}
	check("single", single)

	empty, ok := a.ruleMessageByID(ctx, withoutAttachment)
	if !ok {
		t.Fatal("ruleMessageByID failed for message without attachments")
	}
	assertMatch("no attachment", empty, "not-equals", "invoice-2026.pdf", true)
	assertMatch("no attachment", empty, "equals", "invoice-2026.pdf", false)
}
