package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// 排程接口没有幂等键：响应丢失后前端重试会插出两条一模一样的排期，
// 到点各发一封。相同 (邮箱, sendAt, payload) 应当复用已有 pending 行。
func TestScheduleSendDedupesIdenticalRetry(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login code=%d", code)
	}
	var domains struct {
		Items []Domain `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/domains", nil, &domains); code != http.StatusOK || len(domains.Items) == 0 {
		t.Fatalf("domains code=%d", code)
	}
	sender := createTestMailbox(t, admin, domains.Items[0].ID, "dedupe-sender", "Dedupe", "Password123!", nil)
	alice := &testClient{t: t, server: ts}
	if code := alice.do("POST", "/api/auth/login", map[string]string{"email": sender.Address, "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("sender login code=%d", code)
	}
	sendAt := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339Nano)
	payload := map[string]any{
		"mailboxId": sender.ID,
		"to":        []string{"recipient@example.test"},
		"subject":   "retry once",
		"text":      "body",
		"html":      "<p>body</p>",
		"sendAt":    sendAt,
	}
	var first, second ScheduledSend
	if code := alice.do("POST", "/api/mail/schedule-send", payload, &first); code != http.StatusCreated {
		t.Fatalf("first schedule code=%d", code)
	}
	if code := alice.do("POST", "/api/mail/schedule-send", payload, &second); code != http.StatusOK {
		t.Fatalf("retry schedule code=%d, want 200 with existing row", code)
	}
	if second.ID != first.ID {
		t.Fatalf("retry created a second schedule: %s != %s", second.ID, first.ID)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM scheduled_sends WHERE mailbox_id=? AND status='pending'`, sender.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("pending scheduled sends=%d, want 1", count)
	}
}

// web 写信窗口的 SendPayload 始终带 clientToken（幂等键）。排程接口如果不认这个
// 字段，decodeComposeJSON 的 DisallowUnknownFields 会把每一次定时发送打成 400，
// 界面只显示「定时发送失败 / 请检查输入内容后重试」。这里锁住「带 clientToken 也能排程」。
func TestScheduleSendAcceptsClientToken(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login code=%d", code)
	}
	var domains struct {
		Items []Domain `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/domains", nil, &domains); code != http.StatusOK || len(domains.Items) == 0 {
		t.Fatalf("domains code=%d", code)
	}
	sender := createTestMailbox(t, admin, domains.Items[0].ID, "token-sender", "Token", "Password123!", nil)
	alice := &testClient{t: t, server: ts}
	if code := alice.do("POST", "/api/auth/login", map[string]string{"email": sender.Address, "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("sender login code=%d", code)
	}
	var created ScheduledSend
	code := alice.do("POST", "/api/mail/schedule-send", map[string]any{
		"mailboxId":   sender.ID,
		"to":          []string{"recipient@example.test"},
		"subject":     "scheduled with token",
		"text":        "body",
		"html":        "<p>body</p>",
		"clientToken": "token-from-composer",
		"sendAt":      time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339Nano),
	}, &created)
	if code != http.StatusCreated {
		t.Fatalf("schedule with clientToken code=%d, want 201", code)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM scheduled_sends WHERE mailbox_id=? AND status='pending'`, sender.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("pending scheduled sends=%d, want 1", count)
	}
}

// 排程到点会直接走 sendMailNow；收件人上限必须在这里挡，否则排上了到点才失败。
func TestScheduleSendRejectsTooManyRecipients(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login code=%d", code)
	}
	var domains struct {
		Items []Domain `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/domains", nil, &domains); code != http.StatusOK || len(domains.Items) == 0 {
		t.Fatalf("domains code=%d", code)
	}
	sender := createTestMailbox(t, admin, domains.Items[0].ID, "crowd-sender", "Crowd", "Password123!", nil)
	alice := &testClient{t: t, server: ts}
	if code := alice.do("POST", "/api/auth/login", map[string]string{"email": sender.Address, "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("sender login code=%d", code)
	}
	to := make([]string, 0, maxRecipientsPerMessage+1)
	for i := 0; i <= maxRecipientsPerMessage; i++ {
		to = append(to, fmt.Sprintf("r%d@example.test", i))
	}
	var failure map[string]any
	code := alice.do("POST", "/api/mail/schedule-send", map[string]any{
		"mailboxId": sender.ID,
		"to":        to,
		"subject":   "too many",
		"text":      "body",
		"sendAt":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339Nano),
	}, &failure)
	if code != http.StatusBadRequest {
		t.Fatalf("schedule with %d recipients code=%d, want 400", len(to), code)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM scheduled_sends WHERE mailbox_id=?`, sender.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rejected schedule still created %d rows", count)
	}
}

func TestScheduledBatchCapSerializesConcurrentInsertions(t *testing.T) {
	a := newTestApp(t)
	ctx := t.Context()
	var userID string
	if err := a.db.QueryRowContext(ctx, "SELECT id FROM users WHERE email=?", a.config().AdminEmail).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	mailboxID := adminMailboxIDForTest(t, a)
	const batchID = "concurrent-batch-cap"
	now := a.now().UTC().Format(time.RFC3339Nano)
	for i := 0; i < maxScheduledBatchRows-1; i++ {
		if _, err := a.db.ExecContext(ctx, "INSERT INTO scheduled_sends(id,user_id,mailbox_id,batch_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,?,?,?,'pending',?,?)",
			newID("sched"), userID, mailboxID, batchID, "{}", now, now, now); err != nil {
			t.Fatal(err)
		}
	}

	const contenders = 8
	type outcome struct {
		inserted bool
		capped   bool
		err      error
	}
	results := make(chan outcome, contenders)
	var start sync.WaitGroup
	start.Add(1)
	var workers sync.WaitGroup
	for i := 0; i < contenders; i++ {
		workers.Add(1)
		go func(i int) {
			defer workers.Done()
			start.Wait()
			item := ScheduledSend{MailboxID: mailboxID, SendAt: a.now().UTC(), Status: "pending"}
			inserted, capped, err := a.insertScheduledSend(ctx, userID, &item, scheduledSendPayload{BatchID: batchID, To: []string{fmt.Sprintf("r%d@example.test", i)}}, now, nil)
			results <- outcome{inserted: inserted, capped: capped, err: err}
		}(i)
	}
	start.Done()
	workers.Wait()
	close(results)
	inserted, capped := 0, 0
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent insert failed: %v", result.err)
		}
		if result.inserted {
			inserted++
		}
		if result.capped {
			capped++
		}
	}
	if inserted != 1 || capped != contenders-1 {
		t.Fatalf("inserted=%d capped=%d, want 1 insertion and %d cap rejections", inserted, capped, contenders-1)
	}
	var count int
	if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduled_sends WHERE user_id=? AND batch_id=? AND status IN ('pending','sending')", userID, batchID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != maxScheduledBatchRows {
		t.Fatalf("active batch rows=%d, want cap %d", count, maxScheduledBatchRows)
	}
}
