package app

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func createDraftForConflictTest(t *testing.T, client *testClient, mailboxID, subject, text string, attachments []map[string]any) MailMessage {
	t.Helper()
	payload := map[string]any{
		"mailboxId": mailboxID,
		"subject":   subject,
		"text":      text,
		"html":      "<p>" + text + "</p>",
	}
	if attachments != nil {
		payload["attachments"] = attachments
	}
	var created MailMessage
	if code := client.do("POST", "/api/mail/drafts", payload, &created); code != http.StatusCreated {
		t.Fatalf("create draft code=%d", code)
	}
	return created
}

// 两个标签页各拿旧快照自动保存：后写的请求必须被 CAS 拒绝，不能整封覆盖
// 先写的正文，也不能把自己的新附件留在草稿上。以前两次保存都返回 200，
// 用户两边都看到「草稿已保存」，先写的内容永久丢失。
func TestDraftStaleTabWriteIsRejected(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	created := createDraftForConflictTest(t, client, mailboxID, "shared draft", "original body", nil)

	oldAttachment := base64.StdEncoding.EncodeToString([]byte("old attachment"))
	if code := client.do("POST", "/api/mail/drafts/"+created.ID, map[string]any{
		"mailboxId":   mailboxID,
		"subject":     "shared draft",
		"text":        "original body",
		"html":        "<p>original body</p>",
		"attachments": []map[string]any{{"filename": "old.txt", "contentType": "text/plain", "contentBase64": oldAttachment}},
		"baseModseq":  created.IMAPModSeq,
	}, &MailMessage{}); code != http.StatusOK {
		t.Fatalf("seed attachment update code=%d", code)
	}
	seeded, err := a.messageByID(t.Context(), created.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	staleBase := seeded.IMAPModSeq

	var tabA MailMessage
	if code := client.do("POST", "/api/mail/drafts/"+created.ID, map[string]any{
		"mailboxId":  mailboxID,
		"subject":    "tab A edit",
		"text":       "tab A body",
		"html":       "<p>tab A body</p>",
		"baseModseq": staleBase,
	}, &tabA); code != http.StatusOK {
		t.Fatalf("tab A save code=%d", code)
	}
	if tabA.IMAPModSeq == staleBase {
		t.Fatalf("save did not advance imap_modseq: %d", tabA.IMAPModSeq)
	}

	newAttachment := base64.StdEncoding.EncodeToString([]byte("tab B attachment"))
	var conflict map[string]any
	code := client.do("POST", "/api/mail/drafts/"+created.ID, map[string]any{
		"mailboxId":   mailboxID,
		"subject":     "tab B edit",
		"text":        "tab B body",
		"html":        "<p>tab B body</p>",
		"attachments": []map[string]any{{"filename": "tab-b.txt", "contentType": "text/plain", "contentBase64": newAttachment}},
		"baseModseq":  staleBase,
	}, &conflict)
	if code != http.StatusConflict {
		t.Fatalf("stale tab save code=%d want %d (body=%v)", code, http.StatusConflict, conflict)
	}
	if message, _ := conflict["error"].(string); !strings.Contains(message, "其他窗口") {
		t.Fatalf("conflict error=%q, want actionable Chinese message", message)
	}

	after, err := a.messageByID(t.Context(), created.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if after.Subject != "tab A edit" || after.BodyText != "tab A body" {
		t.Fatalf("stale write overwrote the newer draft: subject=%q body=%q", after.Subject, after.BodyText)
	}
	var attachmentNames []string
	for _, att := range after.Attachments {
		attachmentNames = append(attachmentNames, att.Filename)
	}
	if len(attachmentNames) != 1 || attachmentNames[0] != "old.txt" {
		t.Fatalf("conflict left attachments=%v, want only old.txt", attachmentNames)
	}
}

// 没带 baseModseq 的老客户端/创建重试保持旧行为，避免升级后所有草稿保存突然 409。
func TestDraftSaveWithoutBaseModseqKeepsLegacyBehavior(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	created := createDraftForConflictTest(t, client, mailboxID, "legacy draft", "legacy body", nil)
	var updated MailMessage
	if code := client.do("POST", "/api/mail/drafts/"+created.ID, map[string]any{
		"mailboxId": mailboxID,
		"subject":   "legacy updated",
		"text":      "legacy updated body",
		"html":      "<p>legacy updated body</p>",
	}, &updated); code != http.StatusOK {
		t.Fatalf("legacy save code=%d", code)
	}
	if updated.Subject != "legacy updated" {
		t.Fatalf("legacy save subject=%q", updated.Subject)
	}
}

// 用冲突时拿到的最新 imap_modseq 重试（前端「覆盖保存」）应当成功。
func TestDraftConflictOverrideWithFreshBaseSucceeds(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	created := createDraftForConflictTest(t, client, mailboxID, "override draft", "first", nil)
	var first MailMessage
	if code := client.do("POST", "/api/mail/drafts/"+created.ID, map[string]any{
		"mailboxId":  mailboxID,
		"subject":    "override draft",
		"text":       "first edit",
		"html":       "<p>first edit</p>",
		"baseModseq": created.IMAPModSeq,
	}, &first); code != http.StatusOK {
		t.Fatalf("first save code=%d", code)
	}
	var override MailMessage
	if code := client.do("POST", "/api/mail/drafts/"+created.ID, map[string]any{
		"mailboxId":  mailboxID,
		"subject":    "override draft",
		"text":       "deliberate override",
		"html":       "<p>deliberate override</p>",
		"baseModseq": first.IMAPModSeq,
	}, &override); code != http.StatusOK {
		t.Fatalf("override save code=%d", code)
	}
	if override.BodyText != "deliberate override" {
		t.Fatalf("override body=%q", override.BodyText)
	}
}
