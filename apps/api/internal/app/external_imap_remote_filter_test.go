package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

type remoteFilterTestClient struct {
	externalIMAPClient
	gotFilter string
	gotQuery  string
	items     []externalIMAPRemoteMessage
}

func (c *remoteFilterTestClient) Close() error { return nil }

func (c *remoteFilterTestClient) FetchSummaries(_ context.Context, _ string, query string, _ string, _ int, filter string) ([]externalIMAPRemoteMessage, string, int, error) {
	c.gotQuery, c.gotFilter = query, filter
	return c.items, "", len(c.items), nil
}

type remoteFilterTestFactory struct{ client *remoteFilterTestClient }

func (f *remoteFilterTestFactory) openExternalIMAPClient(context.Context, externalIMAPAccountRecord) (externalIMAPClient, error) {
	return f.client, nil
}

// 远端直连列表的筛选要翻成 IMAP SEARCH 条件；以前 filter 参数被整段丢弃，
// 星标/有附件筛选永远空、未读只过滤当前页。
func TestExternalIMAPSummarySearchCriteriaMapsFilters(t *testing.T) {
	all := externalIMAPSummarySearchCriteria("", "all")
	if len(all.Flag)+len(all.NotFlag)+len(all.Text) != 0 {
		t.Fatalf("all filter should not restrict the search: %+v", all)
	}
	unread := externalIMAPSummarySearchCriteria("invoice", "unread")
	if len(unread.NotFlag) != 1 || unread.NotFlag[0] != imap.FlagSeen {
		t.Fatalf("unread criteria=%+v, want NOT \\Seen", unread.NotFlag)
	}
	if len(unread.Text) != 1 || unread.Text[0] != "invoice" {
		t.Fatalf("unread criteria dropped the query: %+v", unread.Text)
	}
	starred := externalIMAPSummarySearchCriteria("", "starred")
	if len(starred.Flag) != 1 || starred.Flag[0] != imap.FlagFlagged {
		t.Fatalf("starred criteria=%+v, want FLAGGED", starred.Flag)
	}
	// 附件数无法用 SEARCH 表达：保持不过滤，由前端在远端模式不提供该项。
	attachments := externalIMAPSummarySearchCriteria("", "attachments")
	if len(attachments.Flag)+len(attachments.NotFlag) != 0 {
		t.Fatalf("attachments filter must not be translated into flags: %+v", attachments)
	}
}

func TestExternalIMAPRemoteListForwardsFilterAndStarredFlag(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) {
		cfg.ExternalIMAPEnabled = true
		cfg.ExternalIMAPSecretKey = "test-secret"
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_remote_filter"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageRemote, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	client := &remoteFilterTestClient{items: []externalIMAPRemoteMessage{
		{UID: 12, Folder: "INBOX", Subject: "按了星标的信", From: "a@example.test", IsRead: false, IsStarred: true, ReceivedAt: time.Now().UTC()},
		{UID: 11, Folder: "INBOX", Subject: "普通信", From: "b@example.test", IsRead: true, IsStarred: false, ReceivedAt: time.Now().UTC()},
	}}
	a.externalIMAP = &remoteFilterTestFactory{client: client}

	var payload struct {
		Items      []MailMessage `json:"items"`
		TotalCount int           `json:"totalCount"`
	}
	if code := admin.do("GET", "/api/mail/external-accounts/"+accountID+"/messages?folder=INBOX&filter=starred", nil, &payload); code != http.StatusOK {
		t.Fatalf("remote list code=%d", code)
	}
	if client.gotFilter != "starred" {
		t.Fatalf("remote list forwarded filter=%q, want starred", client.gotFilter)
	}
	if payload.TotalCount != 2 || len(payload.Items) != 2 {
		t.Fatalf("remote list total=%d items=%d, want 2/2", payload.TotalCount, len(payload.Items))
	}
	if !payload.Items[0].IsStarred {
		t.Fatalf("remote list item lost \\Flagged: %+v", payload.Items[0])
	}

	if code := admin.do("GET", "/api/mail/external-accounts/"+accountID+"/messages?folder=INBOX&filter=unread&q=invoice", nil, &payload); code != http.StatusOK {
		t.Fatalf("remote list (unread) code=%d", code)
	}
	if client.gotFilter != "unread" || client.gotQuery != "invoice" {
		t.Fatalf("remote list forwarded filter=%q query=%q, want unread/invoice", client.gotFilter, client.gotQuery)
	}
	for _, query := range []string{"subject:%00", "from:%ff"} {
		client.gotQuery = "no remote call"
		if code := admin.do("GET", "/api/mail/external-accounts/"+accountID+"/messages?q="+query, nil, nil); code != http.StatusBadRequest || client.gotQuery != "no remote call" {
			t.Fatalf("invalid search status=%d query=%q", code, client.gotQuery)
		}
	}
	for _, cursor := range []string{"uid:0", "uid:bad", "4294967296", "-1", "uid:"} {
		client.gotQuery = "no remote call"
		if code := admin.do("GET", "/api/mail/external-accounts/"+accountID+"/messages?cursor="+cursor, nil, nil); code != http.StatusBadRequest || client.gotQuery != "no remote call" {
			t.Fatalf("cursor=%q status=%d query=%q", cursor, code, client.gotQuery)
		}
	}
}
