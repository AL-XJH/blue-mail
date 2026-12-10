package app

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A reply used to be sent without In-Reply-To/References, so both the local Sent
// copy and every receiving client started a brand new conversation.
func TestReplySendCarriesInReplyToAndJoinsThread(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1"; cfg.SMTPPort = "1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	alice := createTestMailbox(t, admin, domainID, "thread-sender", "Thread Sender", "Password123!", nil)
	inboxID, err := a.ensureFolder(context.Background(), alice.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	originalID, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  alice.ID,
		FolderID:   inboxID,
		MessageUID: newID("uid"),
		MessageID:  "<orig-thread@example.test>",
		Subject:    "original",
		From:       "other@example.test",
		To:         []string{alice.Address},
		SentAt:     a.now(),
		ReceivedAt: a.now(),
		Snippet:    "original",
		BodyText:   "original",
		IsRead:     true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var originalThread string
	if err := a.db.QueryRow(`SELECT thread_id FROM messages WHERE id=?`, originalID).Scan(&originalThread); err != nil {
		t.Fatal(err)
	}

	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": alice.Address, "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("alice login=%d", code)
	}
	var sent MailMessage
	code := client.do("POST", "/api/mail/send", map[string]any{
		"to":          []string{"other@example.test"},
		"subject":     "Re: original",
		"text":        "reply",
		"html":        "<p>reply</p>",
		"inReplyTo":   "<orig-thread@example.test>",
		"references":  "<older@example.test> <orig-thread@example.test>",
		"clientToken": "reply-thread-1",
	}, &sent)
	if code != http.StatusCreated {
		t.Fatalf("send=%d", code)
	}
	var sentThread string
	if err := a.db.QueryRow(`SELECT thread_id FROM messages WHERE id=?`, sent.ID).Scan(&sentThread); err != nil {
		t.Fatal(err)
	}
	if sentThread != originalThread {
		t.Fatalf("sent thread_id=%q, want original %q", sentThread, originalThread)
	}

	var mimeBase64 string
	if err := a.db.QueryRow(`SELECT mime_base64 FROM send_queue WHERE sent_message_id=?`, sent.ID).Scan(&mimeBase64); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(mimeBase64)
	if err != nil {
		t.Fatal(err)
	}
	headers, _, _ := strings.Cut(string(raw), "\r\n\r\n")
	for _, want := range []string{
		"In-Reply-To: <orig-thread@example.test>",
		"References: <older@example.test> <orig-thread@example.test>",
	} {
		if !strings.Contains(headers, want) {
			t.Fatalf("outbound headers missing %q:\n%s", want, headers)
		}
	}

	detail, err := a.messageByID(context.Background(), sent.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if detail.InReplyTo != "<orig-thread@example.test>" || detail.References != "<older@example.test> <orig-thread@example.test>" {
		t.Fatalf("stored inReplyTo=%q references=%q", detail.InReplyTo, detail.References)
	}
}

func TestDraftPersistsInReplyTo(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	alice := createTestMailbox(t, admin, domainID, "thread-draft", "Thread Draft", "Password123!", nil)
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": alice.Address, "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("alice login=%d", code)
	}
	var draft MailMessage
	code := client.do("POST", "/api/mail/drafts", map[string]any{
		"mailboxId":   alice.ID,
		"to":          []string{"other@example.test"},
		"subject":     "draft reply",
		"text":        "draft",
		"html":        "<p>draft</p>",
		"inReplyTo":   "<orig-thread@example.test>",
		"references":  "<orig-thread@example.test>",
		"clientToken": "draft-thread-1",
	}, &draft)
	if code != http.StatusCreated {
		t.Fatalf("draft=%d", code)
	}
	var loaded MailMessage
	if code := client.do("GET", "/api/mail/messages/"+draft.ID, nil, &loaded); code != http.StatusOK {
		t.Fatalf("get draft=%d", code)
	}
	if loaded.InReplyTo != "<orig-thread@example.test>" || loaded.References != "<orig-thread@example.test>" {
		t.Fatalf("loaded inReplyTo=%q references=%q", loaded.InReplyTo, loaded.References)
	}
}
