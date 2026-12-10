package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 决策5：混合收件人（本站 + 外部）按域拆分，两条投递路径都发生；任一终态失败整封 failed。
func TestSendMixedRecipientsSplitsLocalAndSMTP(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1"; cfg.SMTPPort = "25" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("admin login code=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	sender := createTestMailbox(t, admin, domainID, "split-sender", "Split Sender", "Password123!", nil)
	local := createTestMailbox(t, admin, domainID, "split-local", "Split Local", "Password123!", nil)
	senderClient := &testClient{t: t, server: ts}
	if code := senderClient.do("POST", "/api/auth/login", map[string]string{"email": sender.Address, "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("sender login code=%d", code)
	}
	open := &testClient{t: t, server: ts, bearer: createTestAPIToken(t, senderClient, "split")}
	var sent openAPISendStatus
	if code := open.do("POST", "/api/open/send", map[string]any{"mailboxId": sender.ID, "to": []string{local.Address, "split-ext@example.com"}, "subject": "split", "text": "mixed"}, &sent); code != http.StatusCreated || sent.QueueID == "" {
		t.Fatalf("send code=%d body=%+v", code, sent)
	}
	var rcpts string
	if err := a.db.QueryRow(`SELECT recipients_json FROM send_queue WHERE id=?`, sent.QueueID).Scan(&rcpts); err != nil || strings.Contains(rcpts, local.Address) || !strings.Contains(rcpts, "split-ext@example.com") {
		t.Fatalf("smtp path recipients=%s err=%v", rcpts, err)
	}
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=?`, local.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("local path messages=%d err=%v", n, err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM delivery_events WHERE provider='local' AND status='delivered' AND sent_message_id=? AND recipient=?`, sent.MessageID, local.Address).Scan(&n); err != nil || n != 1 {
		t.Fatalf("local delivered events=%d err=%v", n, err)
	}
	if _, err := a.db.Exec(`UPDATE send_queue SET status=?,attempt_count=max_attempts,last_error='test',updated_at=? WHERE id=?`, sendQueueStatusFailed, a.now().UTC().Format(time.RFC3339Nano), sent.QueueID); err != nil {
		t.Fatal(err)
	}
	var st openAPISendStatus
	if code := open.do("GET", "/api/open/send/"+sent.ID, nil, &st); code != http.StatusOK || st.Status != sendQueueStatusFailed {
		t.Fatalf("smtp terminal failure must fail whole message: code=%d status=%+v", code, st)
	}
}
