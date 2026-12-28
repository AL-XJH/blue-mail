package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestForwardAddressLimitAndExactOwner(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	const owner = "usr_Ab_C"
	save := func(user string, i int) (bool, error) {
		email := fmt.Sprintf("target%d@example.test", i)
		return a.saveForwardAddressState(t.Context(), user, "", forwardAddressState{ID: forwardAddressID(email), Email: email, CreatedAt: queueTimestamp(a.now())})
	}
	for i, u := range []string{"usr_AbxC", "usr_ab_c"} {
		if ok, err := save(u, i); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	if list, err := a.forwardAddressesForUser(t.Context(), owner); err != nil || len(list) != 0 {
		t.Errorf("unexpected addresses=%d err=%v", len(list), err)
	}
	for i := range maxForwardAddresses {
		if ok, err := save(owner, i); err != nil || !ok {
			t.Fatalf("save %d ok=%v err=%v", i, ok, err)
		}
	}
	if ok, err := save(owner, maxForwardAddresses); ok || !errors.Is(err, errForwardAddressLimit) {
		t.Errorf("limit ok=%v err=%v", ok, err)
	}
	if list, err := a.forwardAddressesForUser(t.Context(), owner); err != nil || len(list) != maxForwardAddresses {
		t.Errorf("addresses=%d err=%v", len(list), err)
	}
}

func TestForwardAddressAutoVerificationRequiresExactMailbox(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	request := func(address string, status int, verified bool) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/me/forward-addresses/request", strings.NewReader(jsonEncode(map[string]string{"email": address})))
		req = req.WithContext(context.WithValue(req.Context(), userContextKey, user))
		rec := httptest.NewRecorder()
		a.handleRequestForwardAddressVerification(rec, req)
		var result ForwardAddress
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != status || result.Verified != verified || result.Email != address {
			t.Fatalf("address=%q status=%d verified=%t err=%v", address, rec.Code, result.Verified, err)
		}
	}
	request(mb.Address, http.StatusOK, true)
	distinct := strings.Replace(mb.Address, "@", "'@", 1)
	request(distinct, http.StatusAccepted, false)
	var rcpts string
	if err := a.db.QueryRow("SELECT recipients_json FROM send_queue WHERE source=?", sendSourceForwardVerification).Scan(&rcpts); err != nil || rcpts != jsonEncode([]string{distinct}) {
		t.Fatalf("verification envelope=%s err=%v", rcpts, err)
	}
}

func TestForwardVerificationDisconnectRefundsQuotaAndCooldown(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, _ := defaultAdminUserAndMailbox(t, a)
	user.Role = "user"
	user.Limits.SMTPDailyLimit = 1
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	const email = "verify@example.test"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	now := a.now()
	// 保留真实的扣费事务，刚扣费、开始组装验证邮件时断开请求。
	a.setNow(func() time.Time {
		if ctx.Err() == nil && a.db.Stats().InUse == 0 {
			var charges int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM smtp_send_events WHERE user_id=?", user.ID).Scan(&charges); err != nil {
				t.Fatal(err)
			}
			if charges == 1 {
				cancel()
			}
		}
		return now
	})
	request := func(ctx context.Context) int {
		req := httptest.NewRequestWithContext(context.WithValue(ctx, userContextKey, user), http.MethodPost, "/api/me/forward-addresses/request", strings.NewReader(jsonEncode(map[string]string{"email": email})))
		rec := httptest.NewRecorder()
		a.handleRequestForwardAddressVerification(rec, req)
		return rec.Code
	}
	if code := request(ctx); code != http.StatusBadGateway || ctx.Err() == nil {
		t.Fatalf("status=%d cancel=%v", code, ctx.Err())
	}
	var charges, jobs, states int
	if err := a.db.QueryRow(`SELECT (SELECT count(*) FROM smtp_send_events WHERE user_id=?),
 (SELECT count(*) FROM send_queue WHERE source=?),(SELECT count(*) FROM system_settings WHERE key=?)`, user.ID, sendSourceForwardVerification, forwardAddressSettingKey(user.ID, forwardAddressID(email))).Scan(&charges, &jobs, &states); err != nil {
		t.Fatal(err)
	}
	if charges != 0 || jobs != 0 || states != 0 {
		t.Errorf("interrupted request left charges=%d jobs=%d states=%d", charges, jobs, states)
	}
	if code := request(t.Context()); code != http.StatusAccepted {
		t.Fatalf("immediate retry status=%d", code)
	}
}

func TestForwardVerificationQueueSkipsSupersededAndExpiredMail(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, _ := defaultAdminUserAndMailbox(t, a)
	relay := startQueueFakeSMTP(t)
	host, port := relay.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port; c.SMTPRequireTLS = false; c.SMTPUsername = "" })
	start := a.now().UTC()
	now := start
	a.setNow(func() time.Time { return now })
	request := func(email string) string {
		t.Helper()
		req := httptest.NewRequestWithContext(context.WithValue(t.Context(), userContextKey, user), http.MethodPost, "/api/me/forward-addresses/request", strings.NewReader(jsonEncode(map[string]string{"email": email})))
		rec := httptest.NewRecorder()
		a.handleRequestForwardAddressVerification(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("request status=%d", rec.Code)
		}
		var id string
		if err := a.db.QueryRow("SELECT id FROM send_queue WHERE source=? AND recipients_json=? ORDER BY created_at DESC LIMIT 1", sendSourceForwardVerification, jsonEncode([]string{email})).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const target = "pending@example.test"
	old := request(target)
	expired := request("expired@example.test")
	relay.setRcptCode(target, 451)
	a.processSendQueueItem(t.Context(), old)
	now = start.Add(forwardVerificationCooldown)
	current := request(target)
	relay.setRcptCode(target, 250)
	a.processSendQueueItem(t.Context(), old)
	a.processSendQueueItem(t.Context(), current)
	now = start.Add(forwardVerificationTTL)
	a.processSendQueueItem(t.Context(), expired)
	if _, accepted := relay.snapshot(); accepted != 1 {
		t.Errorf("relay accepted %d messages, want only the current verification", accepted)
	}
	for _, id := range []string{old, expired} {
		if status, _, _, next := queueRow(t, a, id); status != "failed" || !next.After(now.Add(sendQueueTerminalAttemptHorizon)) {
			t.Errorf("obsolete verification status=%s next=%v", status, next)
		}
	}
	if status, _, _, _ := queueRow(t, a, current); status != "delivered" {
		t.Errorf("current verification status=%s", status)
	}
}
