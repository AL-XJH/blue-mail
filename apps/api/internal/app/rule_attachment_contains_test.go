package app

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestRuleAttachmentContainsUsesIndividualValues(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		values      []string
		want        bool
	}{
		{"filename to type", "pdf app", []string{"report.pdf", "application/pdf"}, false},
		{"type to filename", "plain report", []string{"note.txt", "text/plain", "report.pdf", "application/pdf"}, false},
		{"filename substring", "PORT.P", []string{"report.pdf", "application/pdf"}, true},
		{"type substring", "CATION/PDF", []string{"report.pdf", "application/pdf"}, true},
		{"internal filename space", "预算 表格", []string{"预算 表格.csv", "text/csv"}, true},
		{"later attachment", "photo", []string{"report.pdf", "application/pdf", "PHOTO.jpg", "image/jpeg"}, true},
		{"no attachments", "pdf", nil, false},
	} {
		for _, operator := range []string{"", "contains", "not-contains"} {
			t.Run(tc.name+"/"+operator, func(t *testing.T) {
				want := tc.want
				if operator == "not-contains" {
					want = !want
				}
				msg := ruleMessage{AttachmentNames: strings.Join(tc.values, " "), AttachmentValues: tc.values}
				condition := MailRuleCondition{Field: "attachment", Operator: operator, Value: tc.query}
				if got := ruleConditionMatches(condition, msg); got != want {
					t.Errorf("match=%t want=%t values=%v query=%q", got, want, tc.values, tc.query)
				}
			})
		}
	}
}

func TestAttachmentContainsRuleInboundAndExisting(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	user, box := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, box.ID, "Inbox", "inbox")
	ids := make([]string, 2)
	for i := range ids {
		ids[i] = insertSearchProbeMessage(t, a, box.ID, inbox, fmt.Sprintf("<attachment-rule-%d@example.test>", i), "Report", nil, nil)
		if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
			VALUES(?,?,'report.pdf','application/pdf',12,'','')`, newID("att"), ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		operator, query string
		want            bool
	}{
		{"contains", "pdf app", false},
		{"not-contains", "pdf app", true},
		{"contains", "report.pdf", true},
		{"not-contains", "application/pdf", false},
	} {
		t.Run(tc.operator+"/"+tc.query, func(t *testing.T) {
			if _, err := a.db.Exec(`DELETE FROM mail_rules; UPDATE messages SET is_starred=0`); err != nil {
				t.Fatal(err)
			}
			var rule MailRule
			if status := client.do(http.MethodPost, "/api/me/rules", map[string]any{
				"mailboxId": box.ID, "name": "Attachment match",
				"conditions": []MailRuleCondition{{Field: "attachment", Operator: tc.operator, Value: tc.query}},
				"actions":    []MailRuleAction{{Type: "star"}},
			}, &rule); status != http.StatusCreated {
				t.Fatalf("create rule status=%d", status)
			}
			check := func(id string) {
				t.Helper()
				var starred int
				if err := a.db.QueryRow(`SELECT is_starred FROM messages WHERE id=?`, id).Scan(&starred); err != nil || intBool(starred) != tc.want {
					t.Errorf("message %s starred=%d want=%t err=%v", id, starred, tc.want, err)
				}
			}
			a.applyInboundControls(t.Context(), ids[0], box.ID, "sender@example.test", "Report")
			check(ids[0])
			if _, failed, err := a.applyRuleToExistingMessages(t.Context(), user.ID, box.ID, rule); err != nil || failed != 0 {
				t.Fatalf("existing rule failed=%d err=%v", failed, err)
			}
			for _, id := range ids {
				check(id)
			}
		})
	}
}
