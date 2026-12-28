package app

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOpenAPISendKeyFullRetentionWindow(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	uid := mustAdminUserID(t, a)
	ctx := context.Background()
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		fraction time.Duration
	}{
		{"whole", 0}, {"short", 100 * time.Millisecond}, {"long", 100*time.Millisecond + time.Nanosecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := base.Add(tc.fraction)
			reserve := func(at time.Time, hash string, want error) {
				t.Helper()
				a.setNow(func() time.Time { return at })
				_, replayed, err := a.reserveOpenAPISendIdempotency(ctx, uid, tc.name, hash)
				if replayed || !errors.Is(err, want) {
					t.Fatalf("at %s replayed=%v err=%v want %v", at, replayed, err, want)
				}
			}
			reserve(created, "original", nil)
			expires := created.Add(24 * time.Hour)
			reserve(expires.Add(-time.Nanosecond), "other", errIdempotencyKeyReused)
			reserve(expires, "other", nil)
			reserve(expires.Add(time.Nanosecond), "other", errIdempotencyKeyInProgress)
		})
	}
}

func TestOpenAPIFailedSendReleasesKeyAfterDisconnect(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	const key = "client-disconnected"
	r := adminMutationRequest(user, "/api/open/v1/send", jsonEncode(map[string]any{"mailboxId": mb.ID, "to": []string{"recipient@example.org"}, "subject": "send test"}))
	r.Header.Set("Idempotency-Key", key)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	now := a.now()
	reserved := false
	a.setNow(func() time.Time {
		if !reserved {
			var count int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM send_idempotency_keys WHERE user_id=? AND idempotency_key=?", user.ID, key).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count == 1 {
				reserved = true
				cancel()
			}
		}
		return now
	})
	w := httptest.NewRecorder()
	a.handleOpenAPISendMail(w, r.WithContext(ctx))
	if !reserved || w.Code < 400 {
		t.Fatalf("reserved=%v status=%d", reserved, w.Code)
	}
	if _, replayed, err := a.reserveOpenAPISendIdempotency(t.Context(), user.ID, key, "new request"); err != nil || replayed {
		t.Fatalf("failed request still owns key: %v", err)
	}
}
