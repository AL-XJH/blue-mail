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

	// 聚合文件夹：多个邮箱各自的收件箱合并成一项，自定义文件夹也按名字合并进来。
	var foldersAll struct {
		Items []MailFolder `json:"items"`
	}
	if code := admin.do("GET", "/api/mail/folders-all", nil, &foldersAll); code != http.StatusOK {
		t.Fatalf("folders-all code=%d", code)
	}
	inboxFound := false
	for _, f := range foldersAll.Items {
		if f.Name == "Inbox" {
			inboxFound = true
			if f.UnreadCount < 2 {
				t.Fatalf("aggregated inbox unread=%d want >=2", f.UnreadCount)
			}
		}
	}
	if !inboxFound {
		t.Fatalf("folders-all missing Inbox: %+v", foldersAll.Items)
	}
	// 星标聚合（跨邮箱、跨文件夹）。
	if _, err := a.db.Exec(`UPDATE messages SET is_starred=1 WHERE id=?`, idSecond); err != nil {
		t.Fatal(err)
	}
	var starredAll struct {
		Items []MailMessage `json:"items"`
	}
	if code := admin.do("GET", "/api/mail/starred-all", nil, &starredAll); code != http.StatusOK || len(starredAll.Items) != 1 || starredAll.Items[0].ID != idSecond {
		t.Fatalf("starred-all code=%d items=%+v", code, starredAll.Items)
	}
	// 同名标签在多个邮箱里聚合为一条；按标签名查全部邮箱。
	var labelA, labelB MailLabel
	if code := admin.do("POST", "/api/mail/labels?mailboxId="+primaryID, map[string]any{"name": "VIP", "color": "#f00"}, &labelA); code != http.StatusCreated {
		t.Fatalf("create primary label code=%d", code)
	}
	if code := admin.do("POST", "/api/mail/labels?mailboxId="+second.ID, map[string]any{"name": "vip", "color": "#0f0"}, &labelB); code != http.StatusCreated {
		t.Fatalf("create second label code=%d", code)
	}
	if _, err := a.db.Exec(`INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,?)`, idSecond, labelB.ID, a.now().UTC().Format("2006-01-02T15:04:05Z")); err != nil {
		t.Fatal(err)
	}
	var labelsAll struct {
		Items []MailLabel `json:"items"`
	}
	if code := admin.do("GET", "/api/mail/labels-all", nil, &labelsAll); code != http.StatusOK || len(labelsAll.Items) != 1 || labelsAll.Items[0].MessageCount != 1 {
		t.Fatalf("labels-all code=%d items=%+v", code, labelsAll.Items)
	}
	var labeledAll struct {
		Items []MailMessage `json:"items"`
	}
	if code := admin.do("GET", "/api/mail/messages-all?label=VIP", nil, &labeledAll); code != http.StatusOK || len(labeledAll.Items) != 1 || labeledAll.Items[0].ID != idSecond {
		t.Fatalf("messages-all label code=%d items=%+v", code, labeledAll.Items)
	}
}
