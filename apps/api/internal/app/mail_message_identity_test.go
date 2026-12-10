package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

// 搜索的 FTS 分支对附件名用的 LIKE 以前没有 ESCAPE，escapeLike() 加进去的
// 反斜杠被当成普通字符，文件名里带 `_`/`%` 的附件永远搜不到（少字符的 LIKE
// 分支反而是对的）。IMG_1234.jpg、发票_2026.pdf 这类名字很常见。
func TestMailSearchMatchesAttachmentFilenameWithEscapedCharacters(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	server := httptest.NewServer(a.Router())
	defer server.Close()
	client := &testClient{t: t, server: server}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id := insertSearchTestMessage(t, a, mailbox, folderID, "正文里没有这个文件名")
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES(?,?,?,?,?,?,?)`,
		newID("att"), id, "report_2026 100%.pdf", "application/pdf", 12,
		filepath.Join(a.config().DataDir, "attachments", id, "report.pdf"),
		time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"report_2026", "100%"} {
		var page mailMessagePage
		if code := client.do("GET", "/api/mail/messages?folder=Inbox&q="+url.QueryEscape(query), nil, &page); code != http.StatusOK {
			t.Fatalf("search %q code=%d", query, code)
		}
		if !mailPageContains(page.Items, id) {
			t.Fatalf("search %q did not match attachment filename", query)
		}
	}
}

// 回复/全部回复靠 MailMessage.mailboxAddress 判断「自己」，但 webmail 的详情
// 扫描器以前只填 recipientAddress，mailboxAddress 永远为空：全部回复会把本人
// 地址留在收件人里，回复自己 Sent 里的邮件还会发给自己。
func TestMessageDetailIncludesMailboxAddress(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	server := httptest.NewServer(a.Router())
	defer server.Close()
	client := &testClient{t: t, server: server}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id := insertSearchTestMessage(t, a, mailbox, folderID, "mailbox address payload")
	var msg MailMessage
	if code := client.do("GET", "/api/mail/messages/"+id, nil, &msg); code != http.StatusOK {
		t.Fatalf("detail code=%d", code)
	}
	if msg.MailboxAddress != mailbox.Address {
		t.Fatalf("mailboxAddress=%q, want %q", msg.MailboxAddress, mailbox.Address)
	}
}

// `__unregistered__` 是 catch-all 的固定目录名。允许建同名真实邮箱会让它的
// 主人直接读到该域名所有未注册地址的来信，删邮箱时还会把整个目录删掉。
func TestMailboxCreationRejectsInternalCatchAllLocalPart(t *testing.T) {
	a, admin, _, owner, domain := setupQuotaTest(t)
	if code := admin.do("POST", "/api/admin/mailboxes", map[string]any{
		"domainId":    domain.ID,
		"localPart":   "__unregistered__",
		"displayName": "Catch-all",
		"quotaMb":     1024,
		"userId":      owner.ID,
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("create reserved mailbox code=%d, want 400", code)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM mailboxes WHERE local_part=?`, "__unregistered__").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("reserved local part created %d mailbox rows", count)
	}
}
