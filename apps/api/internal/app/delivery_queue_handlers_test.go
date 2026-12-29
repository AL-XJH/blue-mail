package app

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAdminDeliveryQueueListAndMutationsRedactAndGuardState(t *testing.T) {
	a := newTelegramTestApp(t)
	server, admin := loginTelegramTestAdmin(t, a)
	defer server.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var adminID string
	if err := a.db.QueryRow(`SELECT id FROM users WHERE email=?`, a.config().AdminEmail).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,last_error,created_at,updated_at,lease_owner,lease_token,lease_until)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "queue-admin-test", "event-admin-test", adminID, "mb", "msg", "rule", `{"text":"secret body https://private.example.test"}`, 10, now, "token 123456789:ABCDEFGHIJKLMNOPQRSTUVWXYZ_abcdefghijk", now, now, "", "", nil); err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Items []AdminDeliveryQueueItem `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/delivery-queue?queueType=telegram&status=failed", nil, &listed); code != http.StatusOK || len(listed.Items) != 1 {
		t.Fatalf("list code=%d items=%+v", code, listed.Items)
	}
	if listed.Items[0].LastError == "" || listed.Items[0].LastError == "token 123456789:ABCDEFGHIJKLMNOPQRSTUVWXYZ_abcdefghijk" || listed.Items[0].LastError == "secret body https://private.example.test" {
		t.Fatalf("sensitive queue error was not redacted: %q", listed.Items[0].LastError)
	}
	if code := admin.do("POST", "/api/admin/delivery-queue/telegram/queue-admin-test/retry", nil, nil); code != http.StatusOK {
		t.Fatalf("retry code=%d", code)
	}
	var attempts int
	if err := a.db.QueryRow(`SELECT attempt_count FROM telegram_notification_outbox WHERE id=?`, "queue-admin-test").Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("retry attempts=%d err=%v", attempts, err)
	}
	if code := admin.do("POST", "/api/admin/delivery-queue/telegram/queue-admin-test/retry", nil, nil); code != http.StatusConflict {
		t.Fatalf("retry pending code=%d", code)
	}
	if code := admin.do("DELETE", "/api/admin/delivery-queue/telegram/queue-admin-test", nil, nil); code != http.StatusOK {
		t.Fatalf("cancel code=%d", code)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_outbox WHERE id=?`, "queue-admin-test").Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("cancel did not remove item count=%d err=%v", attempts, err)
	}
}

func TestAdminDeliveryQueueRequiresAdmin(t *testing.T) {
	a := newTelegramTestApp(t)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	_ = admin
	unauth := (&testClient{t: t, server: ts}).do("GET", "/api/admin/delivery-queue", nil, nil)
	if unauth != http.StatusUnauthorized {
		t.Fatalf("unauthenticated code=%d", unauth)
	}
}

func TestAdminDeliveryQueueFiltersSendSource(t *testing.T) {
	a := newTelegramTestApp(t)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	var userID, mailboxID string
	if err := a.db.QueryRow(`SELECT id FROM users WHERE email=?`, a.config().AdminEmail).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT id FROM mailboxes WHERE user_id=? LIMIT 1`, userID).Scan(&mailboxID); err != nil {
		t.Fatal(err)
	}
	now := queueTimestamp(a.now())
	for _, item := range []struct{ id, source string }{
		{"source-webmail", sendSourceWebmail},
		{"source-submission", sendSourceSubmission},
		{"source-forward", sendSourceRuleForward},
		{"source-forward-a", ruleForwardSource("rule-a")},
		{"source-forward-b", ruleForwardSource("rule-b")},
		{"source-other", "ruleXforward:0123456789abcdef"},
	} {
		if _, err := a.db.Exec(`INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,attempt_count,max_attempts,next_attempt_at,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, item.id, userID, mailboxID, "", "", item.source, "a@example.test", "a@example.test", `[]`, "bWltZQ==", sendQueueStatusQueued, 0, 5, now, now, now); err != nil {
			t.Fatal(err)
		}
	}
	var result struct {
		Items      []AdminDeliveryQueueItem `json:"items"`
		TotalCount int                      `json:"totalCount"`
	}
	if code := admin.do("GET", "/api/admin/delivery-queue?source=submission", nil, &result); code != http.StatusOK {
		t.Fatalf("source filter code=%d", code)
	}
	if result.TotalCount != 1 || len(result.Items) != 1 || result.Items[0].ID != "source-submission" || result.Items[0].Source != sendSourceSubmission {
		t.Fatalf("filtered queue = %+v", result)
	}
	for _, tc := range []struct {
		query string
		count int
		id    string
	}{
		{"&status=pending&limit=1&page=2", 3, "source-forward-a"},
		{"&queueType=send&limit=1&page=3", 3, "source-forward"},
		{"&queueId=source-forward-b", 1, "source-forward-b"},
		{"&queueId=source-other", 0, ""},
		{"&status=failed", 0, ""},
	} {
		if code := admin.do("GET", "/api/admin/delivery-queue?source=rule_forward"+tc.query, nil, &result); code != http.StatusOK {
			t.Fatalf("rule forward %s code=%d", tc.query, code)
		}
		if result.TotalCount != tc.count || len(result.Items) != min(1, tc.count) || (tc.count > 0 && result.Items[0].ID != tc.id) {
			t.Fatalf("rule forward %s = %+v", tc.query, result)
		}
	}
	if code := admin.do("GET", "/api/admin/delivery-queue?queueType=webhook&source=submission", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("incompatible source filter code=%d, want 400", code)
	}
	if code := admin.do("GET", "/api/admin/delivery-queue?source=unknown", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown source filter code=%d, want 400", code)
	}
}

func TestAdminDeliveryQueueFiltersVacationReplies(t *testing.T) {
	a, ts, admin := vacationFixture(t)
	_, mb := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "relay.example.test" })
	enableVacation(t, admin)
	importVacationMail(t, a, mb, "away-sender@example.test", "")
	insertQueueRowForTest(t, a, "webmail-task", sendQueueStatusQueued, "bWltZQ==", "", a.now())

	var id string
	if err := a.db.QueryRow("SELECT id FROM send_queue WHERE source=?", sendSourceVacation).Scan(&id); err != nil {
		t.Fatal(err)
	}
	const path = "/api/admin/delivery-queue?source=vacation"
	for _, suffix := range []string{"", "&queueType=send&status=pending", "&queueId=" + id} {
		var page struct {
			Items      []AdminDeliveryQueueItem
			TotalCount int
		}
		code := admin.do("GET", path+suffix, nil, &page)
		if code != http.StatusOK || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].QueueType != "send" || page.Items[0].Source != sendSourceVacation {
			t.Fatalf("vacation list %q code=%d page=%+v", suffix, code, page)
		}
	}
	if code := admin.do("GET", path+"&queueType=webhook", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("incompatible queue type code=%d, want 400", code)
	}
	group := createPermissionGroupAsAdmin(t, admin, "mail users", []string{PermissionMailRead})
	createUserWithGroups(t, admin, "queue-reader@blue-mail.local", []string{group})
	reader := loginAs(t, ts, "queue-reader@blue-mail.local", "Password123!")
	if code := reader.do("GET", path, nil, nil); code != http.StatusForbidden {
		t.Fatalf("non-admin code=%d, want 403", code)
	}
}

// 管理端投递队列要把 send_queue / webhook / telegram 三张表按 updated_at 归并，
// 分页时不能只截断某一张表，也不能漏掉来源之间的先后顺序。
func TestAdminDeliveryQueueMergesSourcesInUpdatedOrder(t *testing.T) {
	a := newTelegramTestApp(t)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	var adminID string
	if err := a.db.QueryRow(`SELECT id FROM users WHERE email=?`, a.config().AdminEmail).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	var mailboxID string
	if err := a.db.QueryRow(`SELECT id FROM mailboxes WHERE user_id=? LIMIT 1`, adminID).Scan(&mailboxID); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stamp := func(offset int) string { return base.Add(time.Duration(offset) * time.Second).Format(time.RFC3339Nano) }
	insertSend := func(id, status, updatedAt string, deliveredAt any) {
		t.Helper()
		if _, err := a.db.Exec(`INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,attempt_count,max_attempts,next_attempt_at,last_error,created_at,updated_at,delivered_at,lease_owner,lease_token,lease_until)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, adminID, mailboxID, "", "", "webmail", "a@example.test", "a@example.test", `["a@example.test"]`, "", status, 0, 5, updatedAt, "", updatedAt, updatedAt, deliveredAt, "", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	insertSend("queue-send-old", "queued", stamp(1), nil)
	insertSend("queue-send-new", "delivered", stamp(3), stamp(3))
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,last_error,created_at,updated_at,lease_owner,lease_token,lease_until)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "queue-tg-mid", "event-tg-mid", adminID, mailboxID, "msg", "rule", `{}`, 0, stamp(2), "", stamp(2), stamp(2), "", "", nil); err != nil {
		t.Fatal(err)
	}

	var page1 struct {
		Items      []AdminDeliveryQueueItem `json:"items"`
		TotalCount int                      `json:"totalCount"`
	}
	if code := admin.do("GET", "/api/admin/delivery-queue?limit=2&page=1", nil, &page1); code != http.StatusOK {
		t.Fatalf("page1 code=%d", code)
	}
	if page1.TotalCount != 3 {
		t.Fatalf("totalCount = %d, want 3", page1.TotalCount)
	}
	if len(page1.Items) != 2 || page1.Items[0].ID != "queue-send-new" || page1.Items[1].ID != "queue-tg-mid" {
		t.Fatalf("page1 order = %+v", page1.Items)
	}

	var page2 struct {
		Items []AdminDeliveryQueueItem `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/delivery-queue?limit=2&page=2", nil, &page2); code != http.StatusOK {
		t.Fatalf("page2 code=%d", code)
	}
	if len(page2.Items) != 1 || page2.Items[0].ID != "queue-send-old" {
		t.Fatalf("page2 = %+v", page2.Items)
	}

	var delivered struct {
		Items []AdminDeliveryQueueItem `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/delivery-queue?status=delivered", nil, &delivered); code != http.StatusOK {
		t.Fatalf("delivered code=%d", code)
	}
	if len(delivered.Items) != 1 || delivered.Items[0].ID != "queue-send-new" || delivered.Items[0].Status != "delivered" {
		t.Fatalf("delivered filter = %+v", delivered.Items)
	}
}

// 管理端以前把 status='failed' 一律当成「失败」，并把 365 天哨兵渲染成
// 「下次重试：2027-…」。这里锁住 retryState 与 payloadAvailable：
// 退避重试中的行要能区分，报文被清理的行不再提供重试。
func TestAdminDeliveryQueueDistinguishesRetryBackoff(t *testing.T) {
	a := newTelegramTestApp(t)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	insert := func(id, messageID, payload, lastError string, attempts, max int, next time.Time) {
		t.Helper()
		if _, err := a.db.Exec(`INSERT INTO send_queue(id,user_id,mailbox_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,attempt_count,max_attempts,next_attempt_at,last_error,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, user.ID, mailbox.ID, messageID, sendSourceWebmail, mailbox.Address, mailbox.Address, `["rcpt@example.test"]`, payload, sendQueueStatusFailed, attempts, max, next.Format(time.RFC3339Nano), lastError, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	payload := "RnJvbTogc2VuZGVyQGV4YW1wbGUudGVzdA0KDQpib2R5"
	insert("sq-admin-retry", "<admin-retry@example.test>", payload, "", 1, 5, now.Add(30*time.Second))
	insert("sq-admin-terminal", "<admin-terminal@example.test>", payload, "550 mailbox unavailable", 5, 5, now.Add(30*time.Second))
	insert("sq-admin-pruned", "<admin-pruned@example.test>", "", "", 1, 5, now.Add(365*24*time.Hour))
	insert("sq-admin-unknown", "<admin-unknown@example.test>", payload, "smtp: delivery outcome unknown", 1, 5, now.Add(365*24*time.Hour))

	var listed struct {
		Items []AdminDeliveryQueueItem `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/delivery-queue?queueType=send&status=failed", nil, &listed); code != http.StatusOK {
		t.Fatalf("list code=%d", code)
	}
	byID := map[string]AdminDeliveryQueueItem{}
	for _, item := range listed.Items {
		byID[item.ID] = item
	}
	if got := byID["sq-admin-retry"]; got.RetryState != "scheduled" || !got.PayloadAvailable || !got.Retryable || got.Source != sendSourceWebmail {
		t.Fatalf("backoff row retryState=%q payloadAvailable=%v retryable=%v source=%q, want scheduled/true/true/webmail", got.RetryState, got.PayloadAvailable, got.Retryable, got.Source)
	}
	if got := byID["sq-admin-terminal"]; got.RetryState != "terminal" || !got.PayloadAvailable || !got.Retryable {
		t.Fatalf("terminal row retryState=%q payloadAvailable=%v retryable=%v, want terminal/true/true", got.RetryState, got.PayloadAvailable, got.Retryable)
	}
	if got := byID["sq-admin-pruned"]; got.RetryState != "terminal" || got.PayloadAvailable || got.Retryable {
		t.Fatalf("pruned row retryState=%q payloadAvailable=%v retryable=%v, want terminal/false/false", got.RetryState, got.PayloadAvailable, got.Retryable)
	}
	if got := byID["sq-admin-unknown"]; got.Retryable {
		t.Fatalf("unknown-outcome row retryable=true; the retry endpoint would answer 409")
	}
}

func TestAdminDeliveryQueueCanReachLastMergedPage(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := queueTimestamp(a.now())
	if _, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<?)
 INSERT INTO send_queue(id,user_id,mailbox_id,source,mail_from,header_from,recipients_json,mime_base64,next_attempt_at,created_at,updated_at)
 SELECT printf('send-%05d',n),?,?,'webmail','','','[]','',?,?,? FROM seq`, deliveryQueueMaxScan+1, user.ID, mb.ID, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<101)
 INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,last_error,created_at,updated_at)
 SELECT printf('bot-%05d',n),'key-'||n,?,?,'msg','rule','{}',0,?,'',?,? FROM seq`, user.ID, mb.ID, now, now, now); err != nil {
		t.Fatal(err)
	}
	type pageResult struct {
		Items              []AdminDeliveryQueueItem
		TotalCount         int
		HasMore, Truncated bool
	}
	get := func(query string) pageResult {
		t.Helper()
		var page pageResult
		if code := admin.do("GET", "/api/admin/delivery-queue?limit=100&"+query, nil, &page); code != http.StatusOK {
			t.Fatalf("%s returned %d", query, code)
		}
		return page
	}
	if p := get("page=51"); p.TotalCount != 5101 || !p.Truncated || !p.HasMore || len(p.Items) != 100 || p.Items[0].ID != "bot-00101" {
		t.Fatalf("penultimate page total=%d truncated=%v more=%v count=%d", p.TotalCount, p.Truncated, p.HasMore, len(p.Items))
	}
	if p := get("page=52"); p.TotalCount != 5101 || !p.Truncated || p.HasMore || len(p.Items) != 1 || p.Items[0].ID != "bot-00001" {
		t.Fatalf("last page: %+v", p)
	}
	if p := get("queueId=send-00001"); p.Truncated || p.HasMore || p.TotalCount != 1 || len(p.Items) != 1 || p.Items[0].ID != "send-00001" {
		t.Fatalf("exact lookup beyond scan cap: %+v", p)
	}
	if _, err := a.db.Exec("DELETE FROM send_queue WHERE id='send-00001'"); err != nil {
		t.Fatal(err)
	}
	if p := get("queueType=send&page=50"); p.Truncated || p.HasMore || p.TotalCount != 5000 || len(p.Items) != 100 {
		t.Fatalf("exact cap total=%d truncated=%v more=%v count=%d", p.TotalCount, p.Truncated, p.HasMore, len(p.Items))
	}
}

func TestAdminDeliveryQueueExactIDFiltersAllSources(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at)
 VALUES('shared','event','send.queued',?,'{}',?,?,?)`, mb.ID, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at)
 VALUES('shared','bot-event',?,?,'msg','rule','{}',10,?,?,?)`, user.ID, mb.ID, now, now, now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query  string
		count  int
		source string
	}{
		{"shared&limit=1&page=1", 2, "telegram"},
		{"shared&limit=1&page=2", 2, "webhook"},
		{"shared&status=pending", 1, "webhook"},
		{"shared&queueType=telegram&status=failed", 1, "telegram"},
		{"shared&queueType=send", 0, ""},
		{"share%25", 0, ""},
		{"shared%27", 0, ""},
	} {
		var page struct {
			Items      []AdminDeliveryQueueItem
			TotalCount int
		}
		code := admin.do("GET", "/api/admin/delivery-queue?queueId="+tc.query, nil, &page)
		if code != http.StatusOK || page.TotalCount != tc.count || len(page.Items) != min(1, tc.count) || (tc.count > 0 && (page.Items[0].QueueType != tc.source || page.Items[0].ID != "shared")) {
			t.Fatalf("%s: code=%d page=%+v", tc.query, code, page)
		}
	}
}

func TestAdminDeliveryQueueRedactsFullAddressesAndBotPaths(t *testing.T) {
	a := newTelegramTestApp(t)
	server, admin := loginTelegramTestAdmin(t, a)
	defer server.Close()
	seedDueSendQueue(t, a, 1)
	const token = "123456789:ABCDEFGHIJKLMNOPQRS-"
	const detail = "550 <private'person@example.test> hidden@intranet 用户@example.test /bot" + token + "/sendMessage https://api.example.test/" + token + "/secret-query"
	if _, err := a.db.Exec("UPDATE send_queue SET last_error=? WHERE id='due-000001'", detail); err != nil {
		t.Fatal(err)
	}
	var listed struct{ Items []AdminDeliveryQueueItem }
	if code := admin.do("GET", "/api/admin/delivery-queue?queueId=due-000001", nil, &listed); code != 200 || len(listed.Items) != 1 {
		t.Fatalf("list code=%d items=%d", code, len(listed.Items))
	}
	got := listed.Items[0].LastError
	if !strings.HasPrefix(got, "550 ") || strings.Count(got, "[email redacted]") != 3 || !strings.Contains(got, "[token redacted]") || !strings.Contains(got, "[url redacted]") {
		t.Fatalf("redacted detail=%q", got)
	}
	for _, secret := range []string{"private", "hidden", "用户", "@", "ABCDEFGHIJKLMNOPQRS", "secret-query"} {
		if strings.Contains(got, secret) {
			t.Fatalf("leaked %q in %q", secret, got)
		}
	}
}

func TestAdminDeliveryQueueFiltersDeliveryState(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	stamp := func(d time.Duration) string { return queueTimestamp(now.Add(d)) }
	for _, v := range []struct {
		id, status     string
		delay, updated time.Duration
		lease          any
	}{
		{"sq-ready", "queued", -12500 * time.Millisecond, 0, nil},
		{"sq-backoff", "failed", time.Nanosecond, 0, nil},
		{"sq-terminal", "failed", 365 * 24 * time.Hour, 0, nil},
		{"sq-legacy", "sending", 0, -sendQueueStaleAfter, nil},
		{"sq-new", "sending", 0, -sendQueueStaleAfter + time.Nanosecond, nil},
		{"sq-expired", "sending", 0, 0, stamp(0)},
		{"sq-busy", "sending", 0, 0, stamp(time.Second)},
		{"sq-done", "delivered", 0, 0, stamp(time.Second)},
	} {
		insertQueueRowForTest(t, a, v.id, v.status, "YWJj", "", now)
		if _, err := a.db.Exec("UPDATE send_queue SET next_attempt_at=?, updated_at=?, lease_until=? WHERE id=?", stamp(v.delay), stamp(v.updated), v.lease, v.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at,lease_until) VALUES
 ('wh-ready','event','send.queued',?,'{}',1,?,?,?,?),('wh-done','done','send.queued',?,'{}',10,?,?,?,NULL)`, mb.ID, now.Format(time.RFC3339), stamp(0), stamp(0), stamp(0), mb.ID, stamp(0), stamp(0), stamp(0)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at,lease_until) VALUES
 ('tg-late','bot',?,?,'msg','rule','{}',2,?,?,?,NULL),('tg-final','last',?,?,'msg','rule','{}',10,?,?,?,?)`, user.ID, mb.ID, stamp(time.Second), stamp(0), stamp(0), user.ID, mb.ID, stamp(0), stamp(0), stamp(0), stamp(time.Second)); err != nil {
		t.Fatal(err)
	}
	const path = "/api/admin/delivery-queue?deliveryState="
	for _, tc := range []struct {
		query string
		total int
		ids   string
	}{
		{"ready", 2, "wh-ready,sq-ready"},
		{"ready&limit=1&page=2", 2, "sq-ready"},
		{"ready&retryState=scheduled", 1, "wh-ready"},
		{"backoff&retryState=scheduled", 2, "tg-late,sq-backoff"},
		{"backoff&queueType=send&status=failed", 1, "sq-backoff"},
		{"in_flight&status=pending", 2, "tg-final,sq-busy"},
		{"in_flight&inFlight=false", 0, ""},
		{"recovery_pending", 2, "sq-expired,sq-legacy"},
		{"recovery_pending&queueId=sq-new", 0, ""},
		{"recovery_pending&queueId=sq-expired", 1, "sq-expired"},
		{"ready&retryState=terminal", 0, ""},
	} {
		var page struct {
			Items      []AdminDeliveryQueueItem
			TotalCount int
		}
		code := admin.do("GET", path+tc.query, nil, &page)
		state, _, _ := strings.Cut(tc.query, "&")
		var ids []string
		for _, item := range page.Items {
			ids = append(ids, item.ID)
			if item.DeliveryState != state || (item.ID == "sq-ready" && item.ReadyForSeconds != 12) || (state == "backoff" && item.NextAttemptInSeconds != 1) || (state == "in_flight" && !item.InFlight) || (state == "recovery_pending" && (item.Cancelable || item.Retryable)) {
				t.Errorf("%s: %+v", tc.query, item)
			}
		}
		if code != 200 || page.TotalCount != tc.total || strings.Join(ids, ",") != tc.ids {
			t.Errorf("%s: code=%d page=%+v", tc.query, code, page)
		}
	}
	if code := admin.do("GET", path+"invalid", nil, nil); code != 400 {
		t.Fatalf("invalid state: %d", code)
	}
}

func TestAdminDeliveryQueueFiltersReadyAge(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	now := a.now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	stamp := func(d time.Duration) string { return queueTimestamp(now.Add(d)) }
	user, mb := defaultAdminUserAndMailbox(t, a)
	for _, v := range []struct{ id, status, due string }{
		{"send-old", "failed", stamp(-61 * time.Second)},
		{"send-new", "queued", stamp(-60*time.Second + time.Nanosecond)},
		{"send-future", "queued", stamp(time.Second)},
		{"send-legacy", "queued", ""},
		{"send-done", "delivered", stamp(-time.Hour)},
		{"send-recover", "sending", stamp(-time.Hour)},
	} {
		insertQueueRowForTest(t, a, v.id, v.status, "YQ==", "", now)
		if _, err := a.db.Exec("UPDATE send_queue SET next_attempt_at=?,updated_at=? WHERE id=?", v.due, stamp(0), v.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at,lease_until)
 VALUES ('web-old','w','send.retry',?,'{}',1,?,?,?,NULL),('web-held','held','send.retry',?,'{}',1,?,?,?,?)`, mb.ID, now.Add(-time.Minute).Format(time.RFC3339), stamp(0), stamp(0), mb.ID, stamp(-time.Hour), stamp(0), stamp(0), stamp(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,attempt_count,next_attempt_at,created_at,updated_at)
 VALUES ('tg-old','tg',?,?,'m','r','{}',0,?,?,?),('tg-exhausted','x',?,?,'m','r','{}',10,?,?,?)`, user.ID, mb.ID, stamp(-60500*time.Millisecond), stamp(0), stamp(0), user.ID, mb.ID, stamp(-time.Hour), stamp(0), stamp(0)); err != nil {
		t.Fatal(err)
	}
	const path = "/api/admin/delivery-queue?minReadySeconds="
	for _, tc := range []struct {
		q, ids string
		total  int
	}{
		{"60", "web-old,tg-old,send-old", 3},
		{"60&limit=1&page=2", "tg-old", 3},
		{"60&deliveryState=ready&retryState=scheduled", "web-old,send-old", 2},
		{"60&queueId=send-new", "", 0},
		{"60&queueType=send", "send-old", 1},
		{"60&deliveryState=backoff", "", 0},
		{"0", "web-old,tg-old,send-old,send-new,send-legacy", 5},
	} {
		var page struct {
			Items      []AdminDeliveryQueueItem
			TotalCount int
		}
		code := admin.do("GET", path+tc.q, nil, &page)
		var ids []string
		for _, item := range page.Items {
			ids = append(ids, item.ID)
			if item.DeliveryState != "ready" || tc.q != "0" && item.ReadyForSeconds < 60 {
				t.Fatalf("query=%s item=%+v", tc.q, item)
			}
		}
		if code != 200 || page.TotalCount != tc.total || strings.Join(ids, ",") != tc.ids {
			t.Errorf("%s status=%d total=%d ids=%v", tc.q, code, page.TotalCount, ids)
		}
	}
	for _, invalid := range []string{"-1", "1.1", "9223372037", "abc"} {
		if code := admin.do("GET", path+invalid, nil, nil); code != 400 {
			t.Errorf("%s returned %d", invalid, code)
		}
	}
}

func TestAdminDeliveryQueueCreationWindow(t *testing.T) {
	a := newTelegramTestApp(t)
	_, admin := loginTelegramTestAdmin(t, a)
	seedDueSendQueue(t, a, 3)
	start := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	from := queueTimestamp(start)
	before := queueTimestamp(start.Add(24 * time.Hour))
	if _, err := a.db.Exec(`UPDATE send_queue SET created_at=CASE id WHEN 'due-000001' THEN ? WHEN 'due-000002' THEN ? ELSE ? END,updated_at=?`, from, before, queueTimestamp(start.Add(-time.Nanosecond)), before); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at)
		SELECT id,id,'send.queued',mailbox_id,'{}',next_attempt_at,created_at,updated_at FROM send_queue`,
		`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
		SELECT id,id,user_id,mailbox_id,'msg','rule','{}',next_attempt_at,created_at,updated_at FROM send_queue`,
	} {
		if _, err := a.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/admin/delivery-queue?"
	const window = "createdFrom=2025-06-01T08:00:00%2B08:00&createdBefore=2025-06-02&updatedFrom=2025-06-02&limit=1"
	for _, tc := range []struct {
		query, source string
		count         int
		more          bool
	}{
		{window, "send", 3, true}, {window + "&page=2", "telegram", 3, true},
		{window + "&queueId=due-000001&page=3", "webhook", 3, false},
		{window + "&queueId=due-000002", "", 0, false},
		{window + "&queueType=send&minAttempts=1", "send", 1, false},
		{"createdFrom=2025-06-01&updatedBefore=2025-06-02", "", 0, false},
	} {
		var page struct {
			Items      []AdminDeliveryQueueItem
			TotalCount int
			HasMore    bool
		}
		if code := admin.do("GET", path+tc.query, nil, &page); code != 200 || page.TotalCount != tc.count || page.HasMore != tc.more || len(page.Items) != min(1, tc.count) || (tc.count > 0 && (page.Items[0].QueueType != tc.source || page.Items[0].ID != "due-000001")) {
			t.Fatalf("%s code=%d page=%+v", tc.query, code, page)
		}
	}
	for _, query := range []string{"createdFrom=bad", "createdBefore=2025-02-29", "createdFrom=2025-06-01&createdBefore=2025-06-01", "updatedFrom=2025-06-01&updatedBefore=2025-05-01"} {
		if code := admin.do("GET", path+query, nil, nil); code != 400 {
			t.Errorf("%s status=%d", query, code)
		}
	}
}
