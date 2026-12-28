package app

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLane9ImportedVerificationCodeInMessageSummaries(t *testing.T) {
	a, box, _, maildir, mailbox := maildirCrashFixture(t)
	stopTestWorkers(a)
	_, web := testServerClient(t, a)
	open := &testClient{t: t, server: web.server, bearer: createTestAPITokenWithScopes(t, web, "verification-summary", []string{"messages:read"})}

	const noCodeText = "Your verification code cannot be displayed."
	const bodyCode = "007314"
	fixtures := []struct{ name, subject, body, code string }{
		{"missing", "208853", noCodeText, ""},
		{"body-first", "Security code: 789012", strings.Repeat("Account sign-in notice. ", 9) + "\r\nVerification code:\r\n\r\n" + bodyCode, bodyCode},
	}
	dir := filepath.Join(maildir, "new")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	messageID := func(name string) string { return "<" + name + "@example.test>" }
	for _, f := range fixtures {
		raw := strings.Join([]string{
			"From: sender@example.test", "To: " + mailbox.Address, "Subject: " + f.subject, "Message-ID: " + messageID(f.name),
			"MIME-Version: 1.0", "Content-Type: text/plain; charset=utf-8", "", f.body, "",
		}, "\r\n")
		if err := os.WriteFile(filepath.Join(dir, f.name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if counts, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || counts.Imported != len(fixtures) || counts.FileErrors != 0 {
		t.Fatalf("Maildir import: imported=%d file errors=%d err=%v", counts.Imported, counts.FileErrors, err)
	}

	for _, endpoint := range []struct {
		name, path string
		client     *testClient
	}{
		{"webmail", "/api/mail/messages?mailboxId=" + box, web},
		{"open-api", "/api/open/v1/mailboxes/" + box + "/messages", open},
	} {
		t.Run(endpoint.name, func(t *testing.T) {
			type summary struct {
				MessageID, Subject, Snippet string
				VerificationCode            json.RawMessage
			}
			var page struct{ Items []summary }
			if status := endpoint.client.do(http.MethodGet, endpoint.path, nil, &page); status != http.StatusOK {
				t.Fatalf("list imported messages: status=%d", status)
			}
			byMessageID := make(map[string]summary, len(page.Items))
			for _, m := range page.Items {
				byMessageID[m.MessageID] = m
			}
			for _, f := range fixtures {
				m, found := byMessageID[messageID(f.name)]
				if !found || m.Subject != f.subject {
					t.Errorf("%s: found=%t subject=%q want %q", f.name, found, m.Subject, f.subject)
					continue
				}
				if f.code == "" {
					if m.Snippet != f.body || m.VerificationCode != nil {
						t.Errorf("%s: snippet=%q code=%s; want the fixture and no code field", f.name, m.Snippet, m.VerificationCode)
					}
					continue
				}
				var got string
				if err := json.Unmarshal(m.VerificationCode, &got); err != nil || got != f.code {
					t.Errorf("%s: code=%s want JSON string %q (err=%v)", f.name, m.VerificationCode, f.code, err)
				}
				if !strings.HasPrefix(m.Snippet, "Account sign-in notice.") || strings.Contains(m.Snippet, f.code) {
					t.Errorf("%s: expected code beyond the snippet, got %q", f.name, m.Snippet)
				}
			}
		})
	}
}
