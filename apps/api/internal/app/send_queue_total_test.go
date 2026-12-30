package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// 队列页头部以前拿「本页条数」当总数，永远显示 30 / 30，看不出还有更早的发送。
// 接口现在带 total（只算筛选条件，不含游标与 limit）。
func TestSendQueueReportsFilteredTotal(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	mb := createTestMailbox(t, admin, domainID, "queue-total", "Queue Total", "Password123!", nil)

	now := a.now().UTC()
	const literal = "peer_100%!&sales@example.test"
	for i := 0; i < 32; i++ {
		recipient := "peerX100x!&sales@example.test"
		if i == 0 {
			recipient = literal
		}
		if _, err := a.enqueueSend(context.Background(), sendQueueInput{
			UserID: mb.UserID, MailboxID: mb.ID, SentMessageID: fmt.Sprintf("mail_total_%02d", i),
			MessageID: fmt.Sprintf("<total-%02d@example.test>", i), Source: sendSourceSubmission,
			MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{recipient},
			MIMEBytes: []byte("Subject: bulk\r\n\r\nbody"), Now: now,
		}); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}

	owner := &testClient{t: t, server: ts}
	if code := owner.do("POST", "/api/auth/login", map[string]string{"email": mb.Address, "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("owner login=%d", code)
	}
	var page struct {
		Items      []SendQueueEntry `json:"items"`
		Total      int              `json:"total"`
		NextCursor string           `json:"nextCursor"`
	}
	if code := owner.do("GET", "/api/mail/send-queue", nil, &page); code != http.StatusOK {
		t.Fatalf("send queue=%d", code)
	}
	if len(page.Items) != 30 {
		t.Fatalf("first page has %d items, want the 30-row cap", len(page.Items))
	}
	if page.Total != 32 {
		t.Fatalf("total=%d, want the 32 filtered rows (not the page size)", page.Total)
	}
	if page.NextCursor == "" {
		t.Fatal("nextCursor missing although 2 more rows exist")
	}

	var filtered struct {
		Items []SendQueueEntry `json:"items"`
		Total int              `json:"total"`
	}
	if code := owner.do("GET", "/api/mail/send-queue?status=delivered", nil, &filtered); code != http.StatusOK {
		t.Fatalf("filtered send queue=%d", code)
	}
	if len(filtered.Items) != 0 || filtered.Total != 0 {
		t.Fatalf("status filter did not apply to the total: items=%d total=%d", len(filtered.Items), filtered.Total)
	}
	for _, key := range []string{"recipient", "q"} {
		path := "/api/mail/send-queue?" + key + "=" + url.QueryEscape(literal)
		if code := owner.do("GET", path, nil, &filtered); code != http.StatusOK {
			t.Fatalf("%s search status=%d", key, code)
		}
		if filtered.Total != 1 || len(filtered.Items) != 1 || filtered.Items[0].MessageID != "<total-00@example.test>" {
			t.Errorf("%s literal filter: items=%d total=%d", key, len(filtered.Items), filtered.Total)
		}
	}
}
