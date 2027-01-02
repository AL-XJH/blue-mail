package app

import (
	"bytes"
	"database/sql"
	"errors"
	"net/mail"
	"os"
	"path/filepath"
	"testing"
)

func forwardRebuildFixture(t *testing.T, a *App) (string, storedMessage) {
	t.Helper()
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox, err := a.ensureFolder(t.Context(), mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	msg := storedMessage{MailboxID: mb.ID, FolderID: inbox, MessageID: "<forward-rebuild@example.test>",
		MessageUID: newID("uid"), From: "sender@example.test", To: []string{mb.Address}, Subject: "Conversation",
		BodyText: "Reply to the conversation", ReceivedAt: a.now(), SentAt: a.now()}
	id, err := a.insertMessage(t.Context(), msg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET reply_to=?,in_reply_to=?,msg_references=? WHERE id=?",
		"replies@example.test", "<parent@example.test>", "<root@example.test> <parent@example.test>", id); err != nil {
		t.Fatal(err)
	}
	return id, msg
}

func TestRuleForwardRebuildKeepsConversationHeaders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	id, msg := forwardRebuildFixture(t, a)
	for _, missingRaw := range []bool{false, true} {
		if missingRaw {
			root := t.TempDir()
			a.updateConfig(func(c *Config) { c.MaildirRoot = root })
			msg.RawPath = filepath.Join(root, "missing-message")
		}
		wire, skipped, err := a.ruleForwardMIME(t.Context(), id, msg, "forwarder@example.test")
		if err != nil || skipped {
			t.Fatalf("missingRaw=%v: skipped=%v err=%v", missingRaw, skipped, err)
		}
		parsed, err := mail.ReadMessage(bytes.NewReader(wire))
		if err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]string{"Reply-To": "replies@example.test", "In-Reply-To": "<parent@example.test>", "References": "<root@example.test> <parent@example.test>"} {
			if got := parsed.Header.Get(key); got != want {
				t.Errorf("missingRaw=%v %s=%q, want %q", missingRaw, key, got, want)
			}
		}
	}
}

func TestRuleForwardReadableRawKeepsOriginalConversationHeaders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	id, msg := forwardRebuildFixture(t, a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	msg.RawPath = filepath.Join(root, "original-message")
	const raw = "From: sender@example.test\r\nReply-To: original@example.test\r\nIn-Reply-To: <original@example.test>\r\nReferences: <original-root@example.test>\r\nSubject: Original\r\n\r\nOriginal body"
	if err := os.WriteFile(msg.RawPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	wire, skipped, err := a.ruleForwardMIME(t.Context(), id, msg, "forwarder@example.test")
	if err != nil || skipped {
		t.Fatalf("skipped=%v err=%v", skipped, err)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"Reply-To": "original@example.test", "In-Reply-To": "<original@example.test>", "References": "<original-root@example.test>"} {
		if got := parsed.Header.Get(key); got != want {
			t.Errorf("%s=%q, want %q", key, got, want)
		}
	}
}

func TestRuleForwardRebuildThreadingQueryResults(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	id, msg := forwardRebuildFixture(t, a)
	if _, _, err := a.ruleForwardMIME(t.Context(), id+"-missing", msg, "forwarder@example.test"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("missing record err=%v, want no rows", err)
	}
	original := a.db
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	a.db = db
	t.Cleanup(func() { a.db = original; db.Close() })
	if _, err := db.Exec("CREATE TABLE messages(id TEXT); CREATE TABLE attachments(message_id TEXT,filename TEXT,content_type TEXT,storage_path TEXT,content_id TEXT,size_bytes INTEGER)"); err != nil {
		t.Fatal(err)
	}
	wire, skipped, err := a.ruleForwardMIME(t.Context(), id, msg, "forwarder@example.test")
	if err != nil || skipped {
		t.Fatalf("legacy columns: skipped=%v err=%v", skipped, err)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(wire))
	if err != nil || parsed.Header.Get("Subject") != msg.Subject {
		t.Fatalf("legacy rebuild: parsed=%v err=%v", parsed, err)
	}
}
