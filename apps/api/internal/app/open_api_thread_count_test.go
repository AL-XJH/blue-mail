package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// OpenAPI 的列表以前用无条件 `COUNT(*) ... thread_id=m.thread_id`：thread_id 为空
// 的行会把整箱无会话邮件数成「会话 N 封」，还会把外部导入件算进来。
// 这里锁住与 webmail 同一个口径（空会话計 0、只数本地自有邮件）。
func TestOpenAPIMessageListThreadCountMatchesWebmailRule(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()

	plainID, _, _ := insertInboxMessage(t, a, ctx, mailbox.ID, "<plain-1@example.test>", false)
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET thread_id='' WHERE id=?`, plainID); err != nil {
		t.Fatal(err)
	}
	t1, _, _ := insertInboxMessage(t, a, ctx, mailbox.ID, "<conv-1@example.test>", false)
	t2, _, _ := insertInboxMessage(t, a, ctx, mailbox.ID, "<conv-2@example.test>", true)
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET thread_id='thr_open_api' WHERE id IN (?,?)`, t1, t2); err != nil {
		t.Fatal(err)
	}

	token := createTestAPITokenWithScopes(t, admin, "openapi-threadcount", []string{"messages:read"})
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/open/v1/mailboxes/"+mailbox.ID+"/messages?folder=Inbox", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("open api list status=%d", resp.StatusCode)
	}
	var listed struct {
		Items []MailMessage `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byThread := map[string]int{}
	for _, item := range listed.Items {
		byThread[item.ThreadID] = item.ThreadCount
	}
	if got, ok := byThread[""]; !ok || got != 0 {
		t.Fatalf("message with empty thread_id reported threadCount=%d (found=%v), want 0", got, ok)
	}
	if got := byThread["thr_open_api"]; got != 2 {
		t.Fatalf("thread conversation reported threadCount=%d, want 2", got)
	}
}
