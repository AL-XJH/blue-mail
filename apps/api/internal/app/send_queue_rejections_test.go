package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 5xx 拒收只写进 delivery_events，旧队列接口不返回它：整封被标成「已投递」，
// 用户永远不知道某个地址被永久拒收。这里锁住「按 queue_id 带出拒收人」，
// 同时证明空 sent_message_id 的其它行不会串进来。
func TestSendQueueListsRejectedRecipients(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1"; cfg.SMTPPort = "1" })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	mb := createTestMailbox(t, admin, domainID, "reject-owner", "Reject Owner", "Password123!", nil)

	owner := &testClient{t: t, server: ts}
	if code := owner.do("POST", "/api/auth/login", map[string]string{"email": mb.Address, "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("owner login=%d", code)
	}
	var sent MailMessage
	if code := owner.do("POST", "/api/mail/send", map[string]any{
		"mailboxId": mb.ID, "to": []string{"good@example.test", "bad@example.test"},
		"subject": "partial reject", "text": "body", "html": "",
	}, &sent); code != http.StatusCreated {
		t.Fatalf("send=%d", code)
	}
	var queueID string
	if err := a.db.QueryRow(`SELECT id FROM send_queue WHERE sent_message_id=?`, sent.ID).Scan(&queueID); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, newID("dev"), "smtp-reject:"+queueID+":bad", "smtp", queueID, sent.ID, sent.MessageID, "bad@example.test", "rejected", "550 5.1.1 recipient address rejected", now, now); err != nil {
		t.Fatal(err)
	}
	// 另一条没有 Sent 副本的拒收（规则转发行）：不能因为 sent_message_id 为空就串过来。
	if _, err := a.db.Exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, newID("dev"), "smtp-reject:other:foreign", "smtp", "snd_foreign", "", "", "foreign@example.test", "rejected", "550 no such user", now, now); err != nil {
		t.Fatal(err)
	}

	var list struct {
		Items []SendQueueEntry `json:"items"`
	}
	if code := owner.do("GET", "/api/mail/send-queue", nil, &list); code != http.StatusOK {
		t.Fatalf("send queue=%d", code)
	}
	var found *SendQueueEntry
	for i := range list.Items {
		if list.Items[i].ID == queueID {
			found = &list.Items[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("queue row %s missing from %+v", queueID, list.Items)
	}
	if len(found.RejectedRecipients) != 1 {
		t.Fatalf("rejected recipients=%+v, want exactly the bad address", found.RejectedRecipients)
	}
	if got := found.RejectedRecipients[0]; got.Recipient != "bad@example.test" || got.Reason == "" || got.OccurredAt.IsZero() {
		t.Fatalf("rejected recipient not filled: %+v", got)
	}
	for _, item := range list.Items {
		if item.ID != queueID && len(item.RejectedRecipients) != 0 {
			t.Fatalf("foreign rejected events leaked into %s: %+v", item.ID, item.RejectedRecipients)
		}
	}

	// 单封读取路径（重试/取消的响应体）也要带同样的信息。
	retried, err := a.loadSendQueueEntryForUser(t.Context(), queueID, mb.UserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(retried.RejectedRecipients) != 1 || retried.RejectedRecipients[0].Recipient != "bad@example.test" {
		t.Fatalf("single queue load lost rejections: %+v", retried.RejectedRecipients)
	}
}

func TestSendQueueManualRetryReplacesOnlyRetriedRejections(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	const first = "permanent@example.test"
	const retry = "later@example.test"
	if _, err := a.db.Exec("UPDATE send_queue SET recipients_json=? WHERE id=?", jsonEncode([]string{first, retry}), id); err != nil {
		t.Fatal(err)
	}
	smtp.setRcptCode(first, 550)
	smtp.setRcptCode(retry, 451)
	a.processSendQueueItem(t.Context(), id)
	smtp.setRcptCode(retry, 550)
	if _, err := a.db.Exec("UPDATE send_queue SET next_attempt_at='' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	a.processSendQueueItem(t.Context(), id)
	check := func(want int) {
		t.Helper()
		var count, kept int
		if err := a.db.QueryRow(`SELECT COUNT(*),COUNT(CASE WHEN recipient=? THEN 1 END) FROM delivery_events
 WHERE queue_id=? AND provider='smtp' AND status='rejected'`, first, id).Scan(&count, &kept); err != nil || count != want || kept != 1 {
			t.Fatalf("rejections=%d want=%d kept=%d err=%v", count, want, kept, err)
		}
	}
	check(2)
	retryRequest := func(want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		a.handleAdminDeliveryQueueRetry(rec, adminSendRetryRequest(id))
		if rec.Code != want {
			t.Fatalf("retry status=%d want=%d body=%s", rec.Code, want, rec.Body.String())
		}
	}
	retryRequest(http.StatusOK)
	if _, err := a.db.Exec(`CREATE TRIGGER reject_cleanup BEFORE DELETE ON delivery_events BEGIN SELECT RAISE(ABORT,'unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.claimSendQueueItem(t.Context(), id); err == nil {
		t.Fatal("claim succeeded without retiring stale rejection")
	}
	if status, attempts, _, _ := queueRow(t, a, id); status != "queued" || attempts != 0 {
		t.Fatalf("failed cleanup consumed claim: %s %d", status, attempts)
	}
	check(2)
	if _, err := a.db.Exec("DROP TRIGGER reject_cleanup"); err != nil {
		t.Fatal(err)
	}
	smtp.setRcptCode(retry, 250)
	a.processSendQueueItem(t.Context(), id)
	if status, _, _, _ := queueRow(t, a, id); status != "delivered" {
		t.Fatalf("status=%s", status)
	}
	check(1)
}
