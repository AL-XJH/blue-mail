package app

import (
	"net/http"
	"testing"
)

func TestCreateRuleRejectsMismatchedConditions(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	const path = "/api/me/rules"
	create := func(c MailRuleCondition, want int) MailRule {
		t.Helper()
		var rule MailRule
		got := admin.do("POST", path, map[string]any{"mailboxId": box.ID, "conditions": []MailRuleCondition{c}, "actions": []MailRuleAction{{Type: "star"}}, "applyToExisting": true}, &rule)
		if got != want {
			t.Errorf("condition %+v: status %d, want %d", c, got, want)
		}
		return rule
	}
	leaf := MailRuleCondition{Field: "subject", Value: "report"}
	for _, c := range []MailRuleCondition{
		{Field: "subject", Operator: "gte", Value: "report"},
		{Field: "attachment", Operator: "before", Value: "note"},
		{Field: "size", Operator: "contains", Value: "10"},
		{Field: "size", Operator: "gte", Value: "9223372036854775807kb"},
		{Field: "size", Operator: "lt", Value: "-1"},
		{Field: "date", Operator: "on", Value: "2026-02-29"},
		{Field: "date", Operator: "gte", Value: "2026-01-01"},
		{Field: "all", Operator: "equals", Value: "false"},
		{Field: "all", Operator: "not-equals", Value: "true"},
		{MatchMode: "xor", Conditions: []MailRuleCondition{leaf}},
		{MatchMode: "any", Conditions: []MailRuleCondition{leaf, {Field: "date", Operator: "before", Value: "invalid"}}},
		{Field: "subject", Operator: "equals", Value: "report", Conditions: []MailRuleCondition{{Field: "all"}}},
	} {
		create(c, http.StatusBadRequest)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM mail_rules").Scan(&n); err != nil || n != 0 {
		t.Errorf("invalid rules persisted=%d err=%v", n, err)
	}
	rule := create(MailRuleCondition{MatchMode: "OR", Conditions: []MailRuleCondition{leaf, {Field: "size", Operator: "gte", Value: "2 KB"}, {Field: "date", Operator: "lt", Value: "2024-02-29"}}}, http.StatusCreated)
	if !ruleMatches(rule, ruleMessage{SizeBytes: 2048}) || ruleMatches(rule, ruleMessage{SizeBytes: 2047}) {
		t.Error("unexpected size comparison")
	}
	create(MailRuleCondition{Field: "all"}, http.StatusCreated)
}

func TestRuleTextDoesNotTreatNumericComparisonAsContains(t *testing.T) {
	msg := ruleMessage{Subject: "report"}
	c := MailRuleCondition{Field: "subject", Operator: "gte", Value: "port"}
	if ruleConditionMatches(c, msg) {
		t.Fatal("invalid comparison matched a substring")
	}
	c.Operator = ""
	if !ruleConditionMatches(c, msg) {
		t.Fatal("legacy default contains stopped matching")
	}
}

func TestRuleCorruptStoredPlanCannotApplyPartialActions(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	inbox, err := a.ensureFolder(t.Context(), box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	const id = "stored-rule-message"
	insertBulkTestMessage(t, a, box.ID, inbox, id, 21, false, false)
	const path = "/api/me/rules"
	var rule MailRule
	if code := client.do("POST", path, map[string]any{"mailboxId": box.ID, "subjectContains": "subject", "action": "star"}, &rule); code != 201 {
		t.Fatal(code)
	}
	for _, tc := range []struct{ conditions, actions string }{
		{"null", "[]"},
		{"[]", "null"},
		{`[broken`, "[]"},
		{`[{"field":"subject","value":"subject"},{"field":"from","value":42}]`, "[]"},
		{`[{"matchMode":"all","conditions":[{"field":"all"},{"field":"unknown","value":"x"}]}]`, "[]"},
		{"[]", `[{"type":"star"},{"type":42}]`},
		{"[]", `[{"type":"star"},{"type":"move"}]`},
	} {
		if _, err := a.db.Exec("UPDATE mail_rules SET conditions_json=?,actions_json=? WHERE id=?", tc.conditions, tc.actions, rule.ID); err != nil {
			t.Fatal(err)
		}
		a.applyInboundControls(t.Context(), id, box.ID, "a@example.com", "subject")
		var star int
		if err := a.db.QueryRow("SELECT is_starred FROM messages WHERE id=?", id).Scan(&star); err != nil || star != 0 {
			t.Fatalf("broken rule executed: star=%d err=%v", star, err)
		}
		var list struct{ Items []MailRule }
		if code := client.do("GET", path, nil, &list); code != 200 || len(list.Items) != 1 || list.Items[0].ID != rule.ID || list.Items[0].Enabled {
			t.Fatal("broken rule must remain visible and inactive", code)
		}
	}
	if _, err := a.db.Exec("UPDATE mail_rules SET conditions_json='[]',actions_json='[]' WHERE id=?", rule.ID); err != nil {
		t.Fatal(err)
	}
	a.applyInboundControls(t.Context(), id, box.ID, "a@example.com", "subject")
	var star int
	if err := a.db.QueryRow("SELECT is_starred FROM messages WHERE id=?", id).Scan(&star); err != nil || star != 1 {
		t.Fatal("legacy rule did not execute", star, err)
	}
}

func TestRuleEmptyStoredPlanCannotStopLaterRules(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	inbox, err := a.ensureFolder(t.Context(), box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	const id = "empty-rule-message"
	insertBulkTestMessage(t, a, box.ID, inbox, id, 21, false, false)
	const path = "/api/me/rules"
	var broken MailRule
	if code := client.do("POST", path, map[string]any{"mailboxId": box.ID, "subjectContains": "subject", "action": "mark-read", "stopProcessing": true}, &broken); code != 201 {
		t.Fatal(code)
	}
	if _, err := a.db.Exec("UPDATE mail_rules SET actions_json='[]', action='',created_at='2000-01-01T00:00:00Z' WHERE id=?", broken.ID); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", path, map[string]any{"mailboxId": box.ID, "subjectContains": "subject", "action": "star"}, nil); code != 201 {
		t.Fatal(code)
	}
	a.applyInboundControls(t.Context(), id, box.ID, "a@example.com", "subject")
	var star int
	if err := a.db.QueryRow("SELECT is_starred FROM messages WHERE id=?", id).Scan(&star); err != nil || star != 1 {
		t.Fatalf("valid rule skipped: star=%d err=%v", star, err)
	}
	var list struct{ Items []MailRule }
	if code := client.do("GET", path, nil, &list); code != 200 || len(list.Items) != 2 || list.Items[0].ID != broken.ID || list.Items[0].Enabled || !list.Items[1].Enabled {
		t.Fatal("expected inactive empty rule followed by active rule", code)
	}
}
