package app

import (
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestSMTPTestTemplateReadFailureCanRetry(t *testing.T) {
	for _, mode := range []string{"query", "scan"} {
		t.Run(mode, func(t *testing.T) {
			a, client, _ := newAdminPaginationTest(t)
			const path = "/api/admin/mail-templates/smtp_test"
			const to = "recipient@example.test"
			draft := mailTemplateUpdate{
				Subject:  "Custom SMTP check for {{to}}",
				BodyText: "Saved plain text from {{from}} to {{to}}",
				BodyHTML: "<p>Saved HTML from {{from}} to {{to}}</p>",
			}
			if status := client.do(http.MethodPost, path, draft, nil); status != http.StatusOK {
				t.Fatalf("save status=%d", status)
			}
			var preview struct{ Subject, BodyText, BodyHTML string }
			if status := client.do(http.MethodPost, path+"/preview", map[string]string{"to": to}, &preview); status != http.StatusOK {
				t.Fatalf("preview status=%d", status)
			}
			before, err := a.mailTemplate(t.Context(), smtpTestTemplateKey)
			if err != nil {
				t.Fatal(err)
			}
			host, port, received := startFakeSMTP(t)
			a.updateConfig(func(cfg *Config) {
				cfg.SMTPHost, cfg.SMTPPort = host, port
			})
			exec := func(query string) {
				t.Helper()
				if _, err := a.db.Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			// Keep the saved row intact while making the query or Scan fail.
			exec("ALTER TABLE mail_templates RENAME TO smtp_test_saved_templates")
			if mode == "scan" {
				exec(`CREATE VIEW mail_templates AS
					SELECT key,name,subject,NULL AS body_text,body_html,updated_at FROM smtp_test_saved_templates`)
			}
			if _, err := a.mailTemplate(t.Context(), smtpTestTemplateKey); err == nil || errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("expected a template %s error, got %v", mode, err)
			}
			var result struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			}
			status := client.do(http.MethodPost, "/api/admin/settings/test-smtp", map[string]string{"to": to}, &result)
			if status != http.StatusInternalServerError || result.OK || result.Error != "failed to load template" {
				t.Errorf("template %s failure: status=%d ok=%t error=%q", mode, status, result.OK, result.Error)
			}
			select {
			case <-received:
				t.Error("SMTP message sent after template read failure")
			default:
			}
			if inUse := a.db.Stats().InUse; inUse != 0 {
				t.Errorf("database connections in use=%d", inUse)
			}
			if mode == "scan" {
				exec("DROP VIEW mail_templates")
			}
			exec("ALTER TABLE smtp_test_saved_templates RENAME TO mail_templates")
			if status := client.do(http.MethodPost, "/api/admin/settings/test-smtp", map[string]string{"to": to}, nil); status != http.StatusOK {
				t.Fatalf("retry status=%d", status)
			}
			select {
			case raw := <-received:
				msg, _, err := a.parseMaildirMessage([]byte(raw), "")
				if err != nil {
					t.Fatal(err)
				}
				if msg.Subject != preview.Subject || msg.BodyText != preview.BodyText || msg.BodyHTML != preview.BodyHTML {
					t.Error("retry did not deliver the saved template preview")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("missing SMTP message after retry")
			}
			after, err := a.mailTemplate(t.Context(), smtpTestTemplateKey)
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("saved template changed: err=%v", err)
			}
		})
	}
}
