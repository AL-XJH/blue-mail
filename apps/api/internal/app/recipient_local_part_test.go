package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 外域 local part 是大小写与符号敏感的。旧 dedupeEmails 对整串跑
// normalizeEmail，o'brien@example.com 会变成 obrien@example.com（投给陌生人），
// 带引号的 local part 直接变非法被丢掉。
func TestDedupeEmailsPreservesExternalLocalPart(t *testing.T) {
	got := dedupeEmails([]string{
		"o'brien@Example.com",
		"O'Brien@example.com",
		"user&tag@example.test",
		"John.Doe@example.test",
	})
	want := []string{"o'brien@example.com", "user&tag@example.test", "John.Doe@example.test"}
	if len(got) != len(want) {
		t.Fatalf("dedupeEmails = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("dedupeEmails[%d] = %q, want %q (all: %+v)", i, got[i], want[i], got)
		}
	}
}

func TestNormalizeRuleForwardAddressPreservesLocalPart(t *testing.T) {
	for _, address := range []string{"o'brien@example.test", "user&tag@example.test"} {
		if got := normalizeRuleForwardAddress(address); got != address {
			t.Fatalf("normalizeRuleForwardAddress(%q) = %q", address, got)
		}
	}
}

func TestWebmailSendKeepsAtextLocalPart(t *testing.T) {
	a := newTestApp(t)
	// 没有 SMTP 中继时 enqueueSend 直接返回、不落队列行（纯本地投递）；这里只
	// 验证队列里的 envelope 收件人，所以给一个不可达的中继让队列行落库。
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1:1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)

	var sent MailMessage
	if code := client.do("POST", "/api/mail/send", map[string]any{
		"mailboxId":   mailbox.ID,
		"to":          []string{"o'brien@example.test"},
		"subject":     "apostrophe recipient",
		"text":        "hello",
		"clientToken": "compose-apostrophe-1",
	}, &sent); code != http.StatusCreated {
		t.Fatalf("send=%d", code)
	}
	var recipientsJSON string
	if err := a.db.QueryRow(`SELECT recipients_json FROM send_queue ORDER BY created_at DESC LIMIT 1`).Scan(&recipientsJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(recipientsJSON, "o'brien@example.test") {
		t.Fatalf("envelope recipients = %s, want the apostrophe preserved", recipientsJSON)
	}
	var toJSON string
	if err := a.db.QueryRow(`SELECT to_addrs FROM messages WHERE id=?`, sent.ID).Scan(&toJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toJSON, "o'brien@example.test") {
		t.Fatalf("stored To = %s, want the apostrophe preserved", toJSON)
	}
}

func TestDraftAndScheduleKeepExternalLocalPart(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)

	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", map[string]any{
		"mailboxId": mailbox.ID,
		"to":        []string{"o'brien@example.test"},
		"subject":   "draft recipient",
		"text":      "hello",
	}, &draft); code != http.StatusCreated {
		t.Fatalf("draft=%d", code)
	}
	if len(draft.To) != 1 || draft.To[0] != "o'brien@example.test" {
		t.Fatalf("draft To = %+v", draft.To)
	}

	if code := client.do("POST", "/api/mail/schedule-send", map[string]any{
		"mailboxId": mailbox.ID,
		"to":        []string{"o'brien@example.test"},
		"subject":   "scheduled recipient",
		"text":      "hello",
		"sendAt":    a.now().UTC().Add(time.Hour).Format(time.RFC3339Nano),
	}, nil); code != http.StatusCreated {
		t.Fatalf("schedule=%d", code)
	}
	var payload string
	if err := a.db.QueryRow(`SELECT payload_json FROM scheduled_sends ORDER BY created_at DESC LIMIT 1`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		To []string `json:"to"`
	}
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.To) != 1 || decoded.To[0] != "o'brien@example.test" {
		t.Fatalf("scheduled To = %+v", decoded.To)
	}
}
