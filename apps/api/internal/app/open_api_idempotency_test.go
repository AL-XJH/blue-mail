package app

import (
	"context"
	"errors"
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
