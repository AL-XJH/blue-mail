package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestCreateRuleLabelNamesMatchAppliedLabels(t *testing.T) {
	for _, allMailboxes := range []bool{false, true} {
		scope := "mailbox"
		if allMailboxes {
			scope = "all"
		}
		t.Run(scope, func(t *testing.T) {
			a, client, box := newAdminPaginationTest(t)
			a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
			inbox, err := a.ensureFolder(t.Context(), box.ID, "Inbox")
			if err != nil {
				t.Fatal(err)
			}
			id := seedRuleMessage(t, a, box.ID, inbox, "sender@example.test", "Sender")
			mailboxID := box.ID
			if allMailboxes {
				mailboxID = "all"
			}
			count := func(query string) int {
				t.Helper()
				var n int
				if err := a.db.QueryRow(query).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			create := func(actions []MailRuleAction) (int, MailRule, string) {
				t.Helper()
				var out struct {
					MailRule
					Error string `json:"error"`
				}
				status := client.do("POST", "/api/me/rules", map[string]any{
					"mailboxId": mailboxID, "name": "label names",
					"conditions": []MailRuleCondition{{Field: "subject", Operator: "equals", Value: "hello"}},
					"actions":    actions, "applyToExisting": true,
				}, &out)
				return status, out.MailRule, out.Error
			}
			prefix := strings.Repeat("x", 32)
			if _, err := a.ensureLabel(t.Context(), box.ID, prefix, ""); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				names   []string
				problem string
			}{
				{[]string{prefix + "A", prefix + "B"}, "32"},
				{[]string{strings.Repeat("测", 33)}, "32"},
				{[]string{strings.Repeat("📬", 33)}, "32"},
				{[]string{"Team receipts", "Team\t receipts"}, "distinct"},
				{[]string{"BILLS", "bills"}, "distinct"},
			} {
				beforeRules := count("SELECT COUNT(*) FROM mail_rules")
				beforeLabels := count("SELECT COUNT(*) FROM mail_labels")
				beforeLinks := count("SELECT COUNT(*) FROM message_labels")
				actions := []MailRuleAction{{Type: "star"}}
				for _, name := range tc.names {
					actions = append(actions, MailRuleAction{Type: "label", Value: name})
				}
				status, _, problem := create(actions)
				if status != http.StatusBadRequest || !strings.Contains(problem, tc.problem) {
					t.Errorf("invalid label status=%d error=%q, want 400 with %q", status, problem, tc.problem)
				}
				if count("SELECT COUNT(*) FROM mail_rules") != beforeRules || count("SELECT COUNT(*) FROM mail_labels") != beforeLabels ||
					count("SELECT COUNT(*) FROM message_labels") != beforeLinks || count("SELECT COUNT(*) FROM messages WHERE is_starred=1") != 0 {
					t.Error("rejected label rule changed rules, labels, associations or message flags")
				}
			}
			for _, tc := range []struct{ input, want string }{
				{prefix, prefix},
				{strings.Repeat("测", 32), strings.Repeat("测", 32)},
				{strings.Repeat("📬", 32), strings.Repeat("📬", 32)},
				{"  Team\t  receipts\n  ", "Team receipts"},
				{"Receipts" + strings.Repeat(" ", 40) + "archive", "Receipts archive"},
			} {
				status, rule, problem := create([]MailRuleAction{{Type: "label", Value: tc.input}})
				if status != http.StatusCreated || len(rule.Actions) != 1 || rule.Actions[0].Value != tc.want || rule.AppliedExistingCount != 1 || rule.AppliedExistingFailed != 0 {
					t.Errorf("valid label status=%d actions=%+v applied=%d failed=%d error=%q", status, rule.Actions, rule.AppliedExistingCount, rule.AppliedExistingFailed, problem)
				}
				var storedJSON string
				if err := a.db.QueryRow("SELECT actions_json FROM mail_rules WHERE id=?", rule.ID).Scan(&storedJSON); err != nil {
					t.Fatal(err)
				}
				var stored []MailRuleAction
				if err := json.Unmarshal([]byte(storedJSON), &stored); err != nil || len(stored) != 1 || stored[0].Value != tc.want {
					t.Fatalf("stored label rule differs: %v", err)
				}
				var actual string
				if err := a.db.QueryRow(`SELECT l.name FROM mail_labels l JOIN message_labels ml ON ml.label_id=l.id WHERE ml.message_id=? AND l.name=?`, id, tc.want).Scan(&actual); err != nil || actual != stored[0].Value {
					t.Errorf("applied label=%q differs from saved target=%q, err=%v", actual, stored[0].Value, err)
				}
			}
		})
	}
}
