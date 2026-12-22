package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Reply-To headers are stored verbatim, so a reply target often arrives as
// `"Support" <support@example.com>`. normalizeEmail alone turned that into an
// invalid local part and dedupeEmails dropped the only recipient.
func TestDedupeEmailsAcceptsDisplayNameRecipients(t *testing.T) {
	got := dedupeEmails([]string{
		`"Support" <support@example.com>`,
		`张三 <zhang@example.com>`,
		`plain@example.com`,
		`"Support" <support@example.com>`,
	})
	want := []string{"support@example.com", "zhang@example.com", "plain@example.com"}
	if len(got) != len(want) {
		t.Fatalf("dedupeEmails = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("dedupeEmails[%d] = %q, want %q (all: %+v)", i, got[i], want[i], got)
		}
	}
}

func TestSendAcceptsDisplayNameRecipient(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "relay.example.test" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	alice := createTestMailbox(t, admin, domainID, "display-sender", "Display Sender", "Password123!", nil)
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": alice.Address, "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("alice login=%d", code)
	}
	payload := map[string]any{
		"to":          []string{`"Support" <support@example.test>`},
		"subject":     "display name recipient",
		"text":        "hello",
		"html":        "<p>hello</p>",
		"clientToken": "compose-display-name-1",
	}
	var sent MailMessage
	if code := client.do("POST", "/api/mail/send", payload, &sent); code != http.StatusCreated {
		t.Fatalf("send=%d", code)
	}
	var toAddrs string
	if err := a.db.QueryRow(`SELECT to_addrs FROM messages WHERE id=?`, sent.ID).Scan(&toAddrs); err != nil {
		t.Fatal(err)
	}
	var storedTo []string
	if err := json.Unmarshal([]byte(toAddrs), &storedTo); err != nil {
		t.Fatalf("to_addrs %q: %v", toAddrs, err)
	}
	if len(storedTo) != 1 || storedTo[0] != "support@example.test" {
		t.Fatalf("stored to_addrs = %+v, want [support@example.test]", storedTo)
	}
}
