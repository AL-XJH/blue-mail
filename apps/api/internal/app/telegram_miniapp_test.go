package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// signTelegramInitData 按 Telegram 的算法给测试数据签名。
func signTelegramInitData(t *testing.T, botToken string, values map[string]string) string {
	t.Helper()
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		lines = append(lines, key+"="+values[key])
	}
	secret := hmac.New(sha256.New, []byte("WebAppData"))
	secret.Write([]byte(botToken))
	mac := hmac.New(sha256.New, secret.Sum(nil))
	mac.Write([]byte(strings.Join(lines, "\n")))
	values["hash"] = hex.EncodeToString(mac.Sum(nil))
	query := url.Values{}
	for key, value := range values {
		query.Set(key, value)
	}
	return query.Encode()
}

func TestVerifyTelegramInitData(t *testing.T) {
	const token = "123456:test-token"
	now := time.Unix(1_800_000_000, 0)
	base := map[string]string{
		"auth_date": strconv.FormatInt(now.Unix(), 10),
		"query_id":  "AAH-test",
		"user":      `{"id":636769525,"first_name":"XJH","username":"alxjh"}`,
	}

	user, err := verifyTelegramInitData(signTelegramInitData(t, token, cloneStringMap(base)), token, now)
	if err != nil {
		t.Fatalf("valid init data rejected: %v", err)
	}
	if user.ID != 636769525 || user.Username != "alxjh" {
		t.Fatalf("unexpected user: %+v", user)
	}

	if _, err := verifyTelegramInitData(signTelegramInitData(t, token, cloneStringMap(base)), "999:other-token", now); err == nil {
		t.Fatal("signature from another bot token accepted")
	}

	tampered := cloneStringMap(base)
	signed := signTelegramInitData(t, token, tampered)
	if _, err := verifyTelegramInitData(strings.Replace(signed, "636769525", "636769526", 1), token, now); err == nil {
		t.Fatal("tampered user accepted")
	}

	expired := cloneStringMap(base)
	expired["auth_date"] = strconv.FormatInt(now.Add(-2*time.Hour).Unix(), 10)
	if _, err := verifyTelegramInitData(signTelegramInitData(t, token, expired), token, now); err == nil {
		t.Fatal("expired init data accepted")
	}

	if _, err := verifyTelegramInitData("auth_date="+strconv.FormatInt(now.Unix(), 10), token, now); err == nil {
		t.Fatal("init data without hash accepted")
	}
}

func cloneStringMap(source map[string]string) map[string]string {
	out := make(map[string]string, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

func TestPasswordChangeClearsTelegramBinding(t *testing.T) {
	a := newTelegramTestApp(t)
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL
	_, client := loginTelegramTestAdmin(t, a)
	var saved TelegramSettings
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": testTelegramBotToken, "chatId": "-1001234567890", "enabled": true, "currentPassword": "ChangeMe123!",
	}, &saved); code != http.StatusOK {
		t.Fatalf("save telegram settings code=%d", code)
	}
	if code := client.do("POST", "/api/me/password", map[string]any{
		"currentPassword": "ChangeMe123!", "newPassword": "NewChange123!",
	}, nil); code != http.StatusOK {
		t.Fatalf("change password code=%d", code)
	}
	var bindings int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_settings WHERE user_id=(SELECT id FROM users WHERE email=?)`, a.config().AdminEmail).Scan(&bindings); err != nil || bindings != 0 {
		t.Fatalf("telegram binding survived password change: count=%d err=%v", bindings, err)
	}
}

func TestTelegramMiniAppReplayPruneUsesCreatedAtIndex(t *testing.T) {
	a := newTelegramTestApp(t)
	rows, err := a.db.Query(`EXPLAIN QUERY PLAN DELETE FROM telegram_miniapp_replays WHERE created_at<?`, queueTimestamp(time.Now().UTC()))
	if err != nil {
		t.Fatalf("explain replay prune: %v", err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent int
		var notUsed any
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan query plan: %v", err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read query plan: %v", err)
	}
	plan := strings.Join(details, "; ")
	if !strings.Contains(plan, "idx_telegram_miniapp_replays_created_at") {
		t.Fatalf("replay prune does not use created_at index, query plan: %s", plan)
	}
}

func TestTelegramMiniAppRejects2FAAndReplay(t *testing.T) {
	a := newTelegramTestApp(t)
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"username":"blue_mail_test_bot"}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer telegram.Close()
	a.telegramAPIBaseURL = telegram.URL
	_, client := loginTelegramTestAdmin(t, a)

	const telegramUserID = "636769525"
	var saved TelegramSettings
	if code := client.do("POST", "/api/me/telegram", map[string]any{
		"botToken": testTelegramBotToken, "chatId": telegramUserID, "enabled": true, "currentPassword": "ChangeMe123!",
	}, &saved); code != http.StatusOK {
		t.Fatalf("save telegram settings code=%d", code)
	}
	a.updateConfig(func(cfg *Config) { cfg.TelegramMiniAppEnabled = true })
	now := a.now().Unix()
	initData := signTelegramInitData(t, testTelegramBotToken, map[string]string{
		"auth_date": strconv.FormatInt(now, 10),
		"query_id":  "AAH-miniapp",
		"user":      `{"id":636769525,"first_name":"XJH","username":"alxjh"}`,
	})
	sessionPayload := map[string]any{"initData": initData}

	if _, err := a.db.Exec(`UPDATE users SET two_factor_enabled=1 WHERE email=?`, a.config().AdminEmail); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/telegram/miniapp/session", sessionPayload, nil); code != http.StatusForbidden {
		t.Fatalf("2FA account miniapp login code=%d, want 403", code)
	}
	if _, err := a.db.Exec(`UPDATE users SET two_factor_enabled=0 WHERE email=?`, a.config().AdminEmail); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/telegram/miniapp/session", sessionPayload, nil); code != http.StatusOK {
		t.Fatalf("miniapp login code=%d, want 200", code)
	}
	// initData signatures cover decoded, sorted key/value pairs. A caller can
	// therefore re-encode an equivalent key without changing the Telegram HMAC.
	// Replay detection must use that same canonical representation.
	variant := strings.Replace(initData, "query_id=AAH-miniapp", "query%5Fid=AAH-miniapp", 1)
	if variant == initData {
		t.Fatal("failed to construct alternate initData encoding")
	}
	if _, err := verifyTelegramInitData(variant, testTelegramBotToken, a.now()); err != nil {
		t.Fatalf("equivalent initData encoding failed signature verification: %v", err)
	}
	replayCode := client.do("POST", "/api/telegram/miniapp/session", map[string]any{"initData": variant}, nil)
	if replayCode != http.StatusUnauthorized {
		t.Fatalf("replayed initData with alternate encoding code=%d, want 401", replayCode)
	}
}

func seedTelegramMiniAppCandidates(tb testing.TB, a *App, n int) {
	tb.Helper()
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
 SELECT 'candidate-'||i,'candidate-'||i||'@example.test','','user','',?,? FROM seq`, n, stamp, stamp); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at)
 SELECT id,CASE WHEN id='candidate-2' THEN '' ELSE 'fixture' END,
 CASE WHEN id IN ('candidate-1','candidate-2','candidate-3','candidate-4') THEN '123' ELSE '9'||substr(id,11) END,
 id<>'candidate-1',?,? FROM users WHERE id LIKE 'candidate-%'`, stamp, stamp); err != nil {
		tb.Fatal(err)
	}
}

func countTelegramMiniAppCandidates(tb testing.TB, a *App, chat string) int {
	tb.Helper()
	rows, err := a.db.QueryContext(tb.Context(), telegramMiniAppCandidatesSQL, chat)
	if err != nil {
		tb.Fatal(err)
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var user, ciphertext, id string
		if err := rows.Scan(&user, &ciphertext, &id); err != nil {
			tb.Fatal(err)
		}
		if id != chat || ciphertext == "" || user == "candidate-1" {
			tb.Fatal("ineligible binding")
		}
		count++
	}
	if err := rows.Err(); err != nil {
		tb.Fatal(err)
	}
	return count
}

func BenchmarkTelegramMiniAppCandidates(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedTelegramMiniAppCandidates(b, a, 30000)
	for _, tc := range []struct {
		name, chat string
		want       int
	}{{"shared", "123", 2}, {"missing", "456", 0}} {
		b.Run(tc.name, func(b *testing.B) {
			calls.Store(0)
			for b.Loop() {
				if got := countTelegramMiniAppCandidates(b, a, tc.chat); got != tc.want {
					b.Fatalf("candidates=%d", got)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func TestTelegramMiniAppCandidateIndex(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	seedTelegramMiniAppCandidates(t, a, 10)
	if got := countTelegramMiniAppCandidates(t, a, "123"); got != 2 {
		t.Fatalf("shared chat candidates=%d", got)
	}
	if _, err := a.db.Exec("UPDATE telegram_notification_settings SET enabled=0 WHERE user_id='candidate-3'"); err != nil {
		t.Fatal(err)
	}
	if got := countTelegramMiniAppCandidates(t, a, "123"); got != 1 {
		t.Fatalf("candidates after disable=%d", got)
	}
	plan := adminDeliveryQueuePlan(t, a, telegramMiniAppCandidatesSQL, "123")
	if !strings.Contains(plan, "idx_telegram_miniapp_chat (chat_id=?)") {
		t.Fatalf("candidate plan=%s", plan)
	}
}
