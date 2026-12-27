package app

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCreateDraftClientTokenIsIdempotent(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	payload := map[string]any{
		"mailboxId":   mailboxID,
		"subject":     "idempotent draft",
		"text":        "same body",
		"html":        "<p>same body</p>",
		"clientToken": "compose-token-1",
	}
	var first, second MailMessage
	if code := client.do("POST", "/api/mail/drafts", payload, &first); code != http.StatusCreated {
		t.Fatalf("first create code=%d", code)
	}
	if code := client.do("POST", "/api/mail/drafts", payload, &second); code != http.StatusOK {
		t.Fatalf("retry create code=%d", code)
	}
	if first.ID == "" || first.ID != second.ID {
		t.Fatalf("duplicate drafts: first=%q second=%q", first.ID, second.ID)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND draft_token=?`, mailboxID, "compose-token-1").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("draft rows=%d, want 1", count)
	}
}

// 首次保存的响应丢失/超时后，客户端仍会用同一个 clientToken 继续自动保存。
// 这种「重试」里往往已经带上新正文和新附件：必须写进去，不能把旧草稿原样返回，
// 否则用户后续输入与附件会被静默丢弃（客户端还会把新内容标记成已保存）。
func TestCreateDraftClientTokenRetryAppliesNewContent(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	token := "compose-token-retry"
	first := map[string]any{
		"mailboxId":   mailboxID,
		"subject":     "draft before timeout",
		"text":        "first body",
		"html":        "<p>first body</p>",
		"clientToken": token,
	}
	var created MailMessage
	if code := client.do("POST", "/api/mail/drafts", first, &created); code != http.StatusCreated {
		t.Fatalf("first create code=%d", code)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("attachment added after the lost response"))
	second := map[string]any{
		"mailboxId":   mailboxID,
		"subject":     "draft after timeout",
		"text":        "second body",
		"html":        "<p>second body</p>",
		"clientToken": token,
		"attachments": []map[string]any{{
			"filename": "late.txt", "contentType": "text/plain", "contentBase64": encoded,
		}},
	}
	var updated MailMessage
	if code := client.do("POST", "/api/mail/drafts", second, &updated); code != http.StatusOK {
		t.Fatalf("retry create code=%d", code)
	}
	if updated.ID != created.ID {
		t.Fatalf("retry created a second draft: first=%q retry=%q", created.ID, updated.ID)
	}
	if updated.BodyText != "second body" || updated.Subject != "draft after timeout" {
		t.Fatalf("retry dropped the new content: subject=%q body=%q", updated.Subject, updated.BodyText)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM attachments WHERE message_id=? AND filename='late.txt'`, created.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("retry attachments=%d, want 1", count)
	}
	var drafts int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND draft_token=?`, mailboxID, token).Scan(&drafts); err != nil {
		t.Fatal(err)
	}
	if drafts != 1 {
		t.Fatalf("draft rows=%d, want 1", drafts)
	}
}

// 超长附件名来自发件人，会让 os.WriteFile 报 ENAMETOOLONG，整封邮件入库回滚。
func TestSanitizeAttachmentFilenameCapsFilesystemLength(t *testing.T) {
	longASCII := strings.Repeat("a", 240) + ".txt"
	got := sanitizeAttachmentFilename(longASCII)
	if len(got) > maxAttachmentFilenameBytes {
		t.Fatalf("ascii filename length=%d, want <=%d", len(got), maxAttachmentFilenameBytes)
	}
	if !strings.HasSuffix(got, ".txt") {
		t.Fatalf("extension lost: %q", got)
	}
	longCJK := strings.Repeat("长", 120) + ".pdf"
	got = sanitizeAttachmentFilename(longCJK)
	if len(got) > maxAttachmentFilenameBytes {
		t.Fatalf("cjk filename length=%d, want <=%d", len(got), maxAttachmentFilenameBytes)
	}
	if !utf8.ValidString(got) || !strings.HasSuffix(got, ".pdf") {
		t.Fatalf("cjk filename corrupted: %q", got)
	}
	if got := sanitizeAttachmentFilename("note.txt"); got != "note.txt" {
		t.Fatalf("short filename changed: %q", got)
	}
}

// 端到端：带超长文件名的草稿必须能落盘，而不是整封保存失败。
func TestDraftAttachmentWithLongFilenameIsStored(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	filename := strings.Repeat("x", 240) + ".txt"
	payload := map[string]any{
		"mailboxId": mailboxID,
		"subject":   "long attachment name",
		"text":      "body",
		"attachments": []map[string]any{{
			"filename": filename, "contentType": "text/plain", "contentBase64": base64.StdEncoding.EncodeToString([]byte("hi")),
		}},
	}
	var draft MailMessage
	if code := client.do("POST", "/api/mail/drafts", payload, &draft); code != http.StatusCreated {
		t.Fatalf("create draft with long filename code=%d", code)
	}
	var storedName, storagePath string
	if err := a.db.QueryRow(`SELECT filename,storage_path FROM attachments WHERE message_id=?`, draft.ID).Scan(&storedName, &storagePath); err != nil {
		t.Fatal(err)
	}
	if len(storedName) > maxAttachmentFilenameBytes || !strings.HasSuffix(storedName, ".txt") {
		t.Fatalf("stored filename=%q (len %d)", storedName, len(storedName))
	}
	if _, err := os.Stat(storagePath); err != nil {
		t.Fatalf("attachment not on disk: %v", err)
	}
}

func TestCreateDraftConcurrentTokenRetriesPersistEachEdit(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, client := testServerClient(t, a)
	mb := adminMailboxIDForTest(t, a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	// A crash between INSERT and assigning the token used to leave an unfindable duplicate.
	if _, err := a.db.Exec("CREATE TRIGGER require_draft_token BEFORE INSERT ON messages WHEN NEW.draft_token='' BEGIN SELECT RAISE(ABORT,'missing token'); END"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		code    int
		msg     MailMessage
		subject string
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for _, subject := range []string{"first edit", "second edit"} {
		c := *client
		go func() {
			r := result{subject: subject}
			defer func() { results <- r }()
			<-start
			r.code = c.do("POST", "/api/mail/drafts", map[string]string{"mailboxId": mb, "clientToken": "same-window", "subject": subject, "text": subject}, &r.msg)
		}()
	}
	close(start)
	var created, updated MailMessage
	for range 2 {
		r := <-results
		if r.msg.Subject != r.subject {
			t.Errorf("response for %q got %q", r.subject, r.msg.Subject)
		}
		switch r.code {
		case http.StatusCreated:
			created = r.msg
		case http.StatusOK:
			updated = r.msg
		default:
			t.Errorf("save status=%d", r.code)
		}
	}
	if created.ID == "" || created.ID != updated.ID {
		t.Fatalf("created=%q updated=%q", created.ID, updated.ID)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND draft_token='same-window' AND subject=?", mb, updated.Subject).Scan(&count); err != nil || count != 1 {
		t.Fatalf("latest draft count=%d err=%v", count, err)
	}
	raw, err := os.ReadFile(trackedRawPath(t, a, updated.ID))
	if err != nil {
		t.Fatal(err)
	}
	parsed, _, err := a.parseMaildirMessage(raw, "")
	if err != nil || parsed.Subject != updated.Subject {
		t.Fatalf("maildir subject=%q want %q err=%v", parsed.Subject, updated.Subject, err)
	}
}
