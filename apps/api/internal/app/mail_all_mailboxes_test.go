package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 「全部邮件」聚合接口只返回当前用户自有邮箱的邮件，并按时间倒序合并多个邮箱。
func TestAllMailboxesMessagesListsOwnedMailboxes(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	var domains struct {
		Items []Domain `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/domains", nil, &domains); code != http.StatusOK || len(domains.Items) == 0 {
		t.Fatalf("domains code=%d", code)
	}
	second := createTestMailbox(t, admin, domains.Items[0].ID, "all-in-one", "All In One", "Password123!", map[string]any{"ownerEmail": "admin@blue-mail.local"})
	primaryID := adminMailboxIDForTest(t, a)
	ctx := context.Background()
	primaryInbox, err := a.ensureFolder(ctx, primaryID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	secondInbox, err := a.ensureFolder(ctx, second.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	idPrimary := seedRuleMessage(t, a, primaryID, primaryInbox, "one@example.test", "One")
	idSecond := seedRuleMessage(t, a, second.ID, secondInbox, "two@example.test", "Two")

	var list struct {
		Items      []MailMessage `json:"items"`
		TotalCount int           `json:"totalCount"`
	}
	if code := admin.do("GET", "/api/mail/messages-all?folder=Inbox", nil, &list); code != http.StatusOK {
		t.Fatalf("messages-all code=%d", code)
	}
	seen := map[string]bool{}
	for _, item := range list.Items {
		seen[item.ID] = true
	}
	if !seen[idPrimary] || !seen[idSecond] || list.TotalCount != 3 {
		t.Fatalf("expected both mailboxes' inbox messages, got total=%d ids=%v", list.TotalCount, seen)
	}
	if list.Items[0].MailboxID == list.Items[1].MailboxID {
		t.Fatalf("all-mailboxes view did not merge mailboxes: %+v", list.Items)
	}
}
