package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// 合成样本，非真实凭据。
const decision2PlainSecret = "synthetic-webhook-secret-for-tests-0001"

func insertDecision2TelegramRow(t *testing.T, a *App, userID, stored string) {
	t.Helper()
	now := queueTimestamp(a.now().UTC())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings
		(user_id,bot_token_ciphertext,bot_username,chat_id,enabled,last_error,webhook_secret,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?)`, userID, "synthetic-ciphertext", "bot", "123456789", 1, "", stored, now, now); err != nil {
		t.Fatal(err)
	}
}

func decision2WebhookCode(a *App, urlSecret, header string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/telegram/webhook/"+urlSecret, strings.NewReader(`{"update_id":1}`))
	if header != "" {
		req.Header.Set(telegramWebhookSecretHeader, header)
	}
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("secret", urlSecret)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	a.handleTelegramWebhook(rec, req)
	return rec.Code
}

func storedDecision2Secret(t *testing.T, a *App, userID string) string {
	t.Helper()
	var v string
	if err := a.db.QueryRow(`SELECT webhook_secret FROM telegram_notification_settings WHERE user_id=?`, userID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDecision2MigrationIdempotent(t *testing.T) {
	a := newTelegramTestApp(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	insertDecision2TelegramRow(t, a, user.ID, decision2PlainSecret)
	ctx := context.Background()
	if err := a.migrateTelegramWebhookSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	first := storedDecision2Secret(t, a, user.ID)
	if first != hashTelegramWebhookSecret(decision2PlainSecret) {
		t.Fatalf("migration did not hash plaintext row")
	}
	if err := a.migrateTelegramWebhookSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	if second := storedDecision2Secret(t, a, user.ID); second != first {
		t.Fatalf("second migration changed an already-hashed value")
	}
	if code := decision2WebhookCode(a, decision2PlainSecret, decision2PlainSecret); code != http.StatusOK {
		t.Fatalf("old secret after migration code=%d, want 200", code)
	}
}

func TestTelegramWebhookSecretLookupUsesIndex(t *testing.T) {
	a := newTelegramTestApp(t)
	if err := a.migrateTelegramWebhookSecrets(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := a.db.Query(`EXPLAIN QUERY PLAN SELECT user_id,bot_token_ciphertext,bot_username,chat_id,enabled,last_error,webhook_secret
		FROM telegram_notification_settings WHERE webhook_secret IN (?,?) LIMIT 1`, hashTelegramWebhookSecret(decision2PlainSecret), decision2PlainSecret)
	if err != nil {
		t.Fatalf("explain webhook secret lookup: %v", err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent int
		var unused any
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(details, "; ")
	if !strings.Contains(plan, "idx_telegram_settings_webhook_secret") {
		t.Fatalf("webhook lookup does not use its index, query plan: %s", plan)
	}
}

func TestDecision2PlaintextRowStillAccepted(t *testing.T) {
	a := newTelegramTestApp(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	insertDecision2TelegramRow(t, a, user.ID, decision2PlainSecret)
	if code := decision2WebhookCode(a, decision2PlainSecret, decision2PlainSecret); code != http.StatusOK {
		t.Fatalf("plaintext row code=%d, want 200", code)
	}
}

func TestDecision2HashedRowAccepted(t *testing.T) {
	a := newTelegramTestApp(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	insertDecision2TelegramRow(t, a, user.ID, hashTelegramWebhookSecret(decision2PlainSecret))
	if code := decision2WebhookCode(a, decision2PlainSecret, decision2PlainSecret); code != http.StatusOK {
		t.Fatalf("hashed row code=%d, want 200", code)
	}
	// 拿库里的哈希值本身当 secret 不得通过。
	h := hashTelegramWebhookSecret(decision2PlainSecret)
	if code := decision2WebhookCode(a, h, h); code != http.StatusForbidden {
		t.Fatalf("hash-as-secret code=%d, want 403", code)
	}
}

func TestDecision2WrongSecretRejected(t *testing.T) {
	a := newTelegramTestApp(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	insertDecision2TelegramRow(t, a, user.ID, hashTelegramWebhookSecret(decision2PlainSecret))
	cases := []struct{ url, header string }{
		{"wrong-secret", "wrong-secret"},
		{decision2PlainSecret, ""},
		{decision2PlainSecret, "wrong-secret"},
	}
	for _, c := range cases {
		if code := decision2WebhookCode(a, c.url, c.header); code != http.StatusForbidden {
			t.Fatalf("url/header mismatch code=%d, want 403", code)
		}
	}
}
