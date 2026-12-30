package app

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/emersion/go-imap/v2/imapclient"
)

// IMAP clients store Bcc in a private draft's RFC822 headers. Preserve it when
// synchronizing that draft back into the webmail model.
func TestMaildirPrivateDraftRetainsBCCOnImport(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	_, mb := defaultAdminUserAndMailbox(t, a)
	dir := filepath.Join(root, "blue-mail.local", "admin", "Maildir", ".Drafts", "cur")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	raw := []byte("From: admin@blue-mail.local\r\nTo: visible@example.test\r\nCc: copy@example.test\r\nBcc: Hidden Person <hidden@example.test>, second@example.test\r\nMessage-ID: <private-bcc-import@example.test>\r\nSubject: private draft\r\n\r\nSynthetic private draft body.\r\n")
	if err := os.WriteFile(filepath.Join(dir, "private-bcc:2,DS"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.syncMaildirOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := a.db.QueryRow(`SELECT id FROM messages WHERE mailbox_id=? AND message_id='<private-bcc-import@example.test>'`, mb.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do(http.MethodPost, "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	var detail MailMessage
	if code := client.do(http.MethodGet, "/api/mail/messages/"+id+"?markRead=0", nil, &detail); code != http.StatusOK {
		t.Fatal(code)
	}
	if len(detail.BCC) != 2 || detail.BCC[0] != "hidden@example.test" || detail.BCC[1] != "second@example.test" {
		t.Fatalf("private RFC822 Bcc lost during import/detail API: got %v", detail.BCC)
	}
	if len(detail.To) != 1 || detail.To[0] != "visible@example.test" || len(detail.CC) != 1 || detail.CC[0] != "copy@example.test" {
		t.Fatalf("visible recipients changed: To=%v Cc=%v", detail.To, detail.CC)
	}
	// A private Bcc-only draft must not gain the owner's address as a new To.
	parsed, _, err := a.parseMaildirMessage([]byte("From: admin@blue-mail.local\r\nTo: undisclosed-recipients:;\r\nBcc: hidden@example.test\r\nSubject: private Bcc only\r\n\r\nSynthetic.\r\n"), mb.Address)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.To) != 0 || len(parsed.BCC) != 1 || parsed.BCC[0] != "hidden@example.test" {
		t.Fatalf("Bcc-only private draft changed recipients: To=%v Bcc=%v", parsed.To, parsed.BCC)
	}
}

func TestMaildirPrivateDraftRecipientRoundTrip(t *testing.T) {
	a := newTestApp(t)
	const owner = "owner@example.test"
	m := MIMEMessage{From: owner, CC: []string{"copy@example.test"}, Text: "private", Date: a.now()}
	raw, err := buildPrivateMIME(m)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _, err := a.parseMaildirMessage(raw, owner)
	if err != nil || len(parsed.To) != 0 || len(parsed.CC) != 1 || parsed.CC[0] != m.CC[0] {
		t.Fatalf("Cc-only draft To=%v Cc=%v err=%v", parsed.To, parsed.CC, err)
	}
	m.CC = nil
	for i := 0; i < 80; i++ {
		m.BCC = append(m.BCC, fmt.Sprintf("hidden-%02d@example.test", i))
	}
	raw, err = buildPrivateMIME(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(raw, []byte("\r\n")) {
		if len(line) > 998 {
			t.Fatalf("line length %d", len(line))
		}
	}
	parsed, _, err = a.parseMaildirMessage(raw, owner)
	if err != nil || len(parsed.To) != 0 || !slices.Equal(parsed.BCC, m.BCC) {
		t.Fatalf("Bcc-only draft To=%v Bcc=%v err=%v", parsed.To, parsed.BCC, err)
	}
	wire, err := BuildMIME(m)
	if err != nil || bytes.Contains(wire, []byte("hidden-")) {
		t.Fatalf("unexpected Bcc on wire or build error: %v", err)
	}
}

func TestMaildirPrivateDraftImportLeavesRecipientsEmpty(t *testing.T) {
	a, box, _, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	for _, name := range []string{"Drafts", "Inbox"} {
		folder := maildirFolder{ID: reconcileTestFolder(t, a, box, name, ""), Name: name}
		dir := filepath.Join(maildirFolderPath(base, name), "cur")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "empty-recipients"+maildirFlagSeparator()+"S")
		raw, err := buildPrivateMIME(MIMEMessage{From: mb.Address, Subject: "no recipients yet", Text: "note", MessageID: "<empty-" + name + "@example.test>", Date: a.now()})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if added, _, err := a.syncMaildirFile(ctx, mb, folder, path); err != nil || !added {
			t.Fatalf("import %s added=%t err=%v", name, added, err)
		}
		var id string
		if err := a.db.QueryRow("SELECT id FROM messages WHERE raw_path=?", path).Scan(&id); err != nil {
			t.Fatal(err)
		}
		msg, err := a.messageByID(ctx, id, true)
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		if name == "Inbox" {
			want = []string{mb.Address}
		}
		if !slices.Equal(msg.To, want) || len(msg.CC) != 0 || len(msg.BCC) != 0 {
			t.Errorf("%s To=%v Cc=%v Bcc=%v want To=%v", name, msg.To, msg.CC, msg.BCC, want)
		}
	}
}

func TestRepeatedRecipientFieldsAcrossMailReaders(t *testing.T) {
	a, box, _, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	const headers = "From: writer@example.test\r\nMessage-ID: <multiple-fields@example.test>\r\n" +
		"To: A <first@EXAMPLE.TEST>\r\ntO: second@example.test,\r\n third@example.test\r\n" +
		"Cc: broken field\r\nCC: copy@example.test\r\n" +
		"Bcc: blind@example.test\r\nbcc: other@example.test\r\n\r\n"
	wantTo := []string{"first@example.test", "second@example.test", "third@example.test"}
	wantCC := []string{"copy@example.test"}
	wantBCC := []string{"blind@example.test", "other@example.test"}
	preview := fetchBufferHeadersToExternalMessage("Drafts", 1, &imapclient.FetchMessageBuffer{UID: 1}, []byte(headers))
	if !slices.Equal(preview.To, wantTo) || !slices.Equal(preview.CC, wantCC) {
		t.Errorf("IMAP preview To=%v Cc=%v", preview.To, preview.CC)
	}
	folder := maildirFolder{ID: reconcileTestFolder(t, a, box, "Drafts", ""), Name: "Drafts"}
	dir := filepath.Join(maildirFolderPath(base, folder.Name), "cur")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "repeated-fields"+maildirFlagSeparator()+"S")
	if err := os.WriteFile(path, []byte(headers+"draft"), 0600); err != nil {
		t.Fatal(err)
	}
	if added, _, err := a.syncMaildirFile(t.Context(), mb, folder, path); err != nil || !added {
		t.Fatalf("import added=%v: %v", added, err)
	}
	var id string
	if err := a.db.QueryRow("SELECT id FROM messages WHERE raw_path=?", path).Scan(&id); err != nil {
		t.Fatal(err)
	}
	msg, err := a.messageByID(t.Context(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(msg.To, wantTo) || !slices.Equal(msg.CC, wantCC) || !slices.Equal(msg.BCC, wantBCC) {
		t.Errorf("draft To=%v Cc=%v Bcc=%v", msg.To, msg.CC, msg.BCC)
	}
}

func TestRepeatedRecipientFieldsSuppressVacation(t *testing.T) {
	a := newTestAppWithConfigValue(Config{})
	a.policy = NewHTMLPolicy()
	const owner = "owner@example.test"
	for _, key := range []string{"To", "Cc", "Bcc"} {
		h := "To: " + owner + "\r\n"
		if key != "To" {
			h += key + ":\r\n"
		}
		raw := "From: writer@example.test\r\n" + h + key + ": extra@example.test\r\n\r\nbody"
		msg, _, err := a.parseMaildirMessage([]byte(raw), owner)
		if err != nil || !msg.SuppressVacation {
			t.Errorf("duplicate %s must suppress vacation: %v", key, err)
		}
	}
	msg, _, err := a.parseMaildirMessage([]byte("From: writer@example.test\r\nBcc:\r\nBcc: private@example.test\r\n\r\nbody"), owner)
	if err != nil || len(msg.To) != 0 || !slices.Equal(msg.BCC, []string{"private@example.test"}) {
		t.Errorf("unexpected owner fallback To=%v Bcc=%v err=%v", msg.To, msg.BCC, err)
	}
}
