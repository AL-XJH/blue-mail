package app

import (
	"net/http"
	"strings"
	"testing"
)

func TestCreateRuleNameLength(t *testing.T) {
	for _, bounded := range []bool{false, true} {
		name := "SQLite"
		if bounded {
			name = "bounded column"
		}
		t.Run(name, func(t *testing.T) {
			a, client, box := newAdminPaginationTest(t)
			stopTestWorkers(a)
			if bounded {
				// Model the external VARCHAR(255) write failure without an external DB.
				if _, err := a.db.Exec(`CREATE TRIGGER bounded_rule_name BEFORE INSERT ON mail_rules
					WHEN length(NEW.name)>255 BEGIN SELECT RAISE(ABORT, 'rule name exceeds column width'); END`); err != nil {
					t.Fatal(err)
				}
			}
			count := func(query string) int {
				t.Helper()
				var n int
				if err := a.db.QueryRow(query).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			for _, tc := range []struct {
				name  string
				input string
				want  string
			}{
				{"ASCII over limit", strings.Repeat("a", 256), ""},
				{"Chinese over limit", strings.Repeat("测", 256), ""},
				{"emoji over limit", strings.Repeat("📬", 256), ""},
				{"ASCII at limit", strings.Repeat("a", 255), strings.Repeat("a", 255)},
				{"Chinese at limit", strings.Repeat("测", 255), strings.Repeat("测", 255)},
				{"emoji at limit", strings.Repeat("📬", 255), strings.Repeat("📬", 255)},
				{"trim before checking", " \t" + strings.Repeat("测", 255) + "\n ", strings.Repeat("测", 255)},
				{"default", " \t ", "收件规则"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					beforeRules := count("SELECT COUNT(*) FROM mail_rules")
					beforeStars := count("SELECT COUNT(*) FROM messages WHERE is_starred=1")
					var response struct {
						MailRule
						Error string `json:"error"`
					}
					status := client.do(http.MethodPost, "/api/me/rules", map[string]any{
						"mailboxId": box.ID, "name": tc.input,
						"conditions":      []MailRuleCondition{{Field: "all"}},
						"actions":         []MailRuleAction{{Type: "star"}},
						"applyToExisting": tc.want == "",
					}, &response)
					if tc.want == "" {
						if status != http.StatusBadRequest || !strings.Contains(response.Error, "255") {
							t.Errorf("status=%d error=%q, want 400 with character limit", status, response.Error)
						}
						if count("SELECT COUNT(*) FROM mail_rules") != beforeRules || count("SELECT COUNT(*) FROM messages WHERE is_starred=1") != beforeStars {
							t.Error("rejected rule changed stored rules or existing mail")
						}
						return
					}
					if status != http.StatusCreated || response.Name != tc.want || response.ID == "" {
						t.Fatalf("status=%d id=%q name=%q error=%q", status, response.ID, response.Name, response.Error)
					}
					var stored string
					if err := a.db.QueryRow("SELECT name FROM mail_rules WHERE id=?", response.ID).Scan(&stored); err != nil || stored != tc.want {
						t.Errorf("stored name=%q err=%v", stored, err)
					}
				})
			}
		})
	}
}
