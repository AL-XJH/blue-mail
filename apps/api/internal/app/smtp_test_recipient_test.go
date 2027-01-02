package app

import (
	"slices"
	"testing"
)

func TestSMTPTestKeepsExternalRecipientAddress(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	relay := startQueueFakeSMTP(t)
	host, port := relay.addr()
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost, cfg.SMTPPort = host, port })
	const path = "/api/admin/mail-templates/smtp_test"
	if code := admin.do("POST", path, map[string]string{
		"subject": "To {{to}}", "bodyText": "Recipient {{to}}", "bodyHtml": "<p>{{to}}</p>",
	}, nil); code != 200 {
		t.Fatal("save template", code)
	}
	for i, recipient := range []string{"plain@example.test", "O'Brien@example.test", "Dev&Ops@example.test", "Mixed.Case@example.test"} {
		t.Run(recipient, func(t *testing.T) {
			request := map[string]string{"to": "  " + recipient + "  "}
			var preview struct{ Subject, BodyText string }
			if code := admin.do("POST", path+"/preview", request, &preview); code != 200 || preview.Subject != "To "+recipient || preview.BodyText != "Recipient "+recipient {
				t.Fatalf("preview: status=%d subject=%q body=%q", code, preview.Subject, preview.BodyText)
			}
			if code := admin.do("POST", "/api/admin/settings/test-smtp", request, nil); code != 200 {
				t.Fatalf("test SMTP status=%d", code)
			}
			attempts, accepted := relay.snapshot()
			if accepted != i+1 || len(attempts) != i+1 {
				t.Fatalf("attempts=%d accepted=%d, want %d", len(attempts), accepted, i+1)
			}
			if !slices.Equal(attempts[i].Rcpts, []string{recipient}) {
				t.Errorf("envelope=%v want %s", attempts[i].Rcpts, recipient)
			}
			relay.mu.Lock()
			raw := append([]byte(nil), relay.accepted[i]...)
			relay.mu.Unlock()
			message, _, err := a.parseMaildirMessage(raw, "")
			if err != nil || !slices.Equal(message.To, []string{recipient}) || message.Subject != preview.Subject || message.BodyText != preview.BodyText {
				t.Errorf("delivered To=%v subject=%q body=%q err=%v", message.To, message.Subject, message.BodyText, err)
			}
		})
	}
	for _, recipient := range []string{"not-an-address", "person@", "one@example.test,two@example.test"} {
		t.Run("invalid/"+recipient, func(t *testing.T) {
			before, accepted := relay.snapshot()
			for _, endpoint := range []string{path + "/preview", "/api/admin/settings/test-smtp"} {
				if code := admin.do("POST", endpoint, map[string]string{"to": recipient}, nil); code != 400 {
					t.Errorf("%s returned %d, want 400", endpoint, code)
				}
			}
			after, sent := relay.snapshot()
			if len(after) != len(before) || sent != accepted {
				t.Error("unparseable recipient reached the relay")
			}
		})
	}
}
