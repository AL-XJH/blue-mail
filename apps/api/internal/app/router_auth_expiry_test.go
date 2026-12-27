package app

import (
	"errors"
	"testing"
	"time"
)

func TestRequestAuthExpiresDuringDatabaseWork(t *testing.T) {
	for _, tc := range []struct {
		name       string
		bearer     bool
		validReads int
	}{{"session grants", false, 1}, {"token grants", true, 1}, {"token last use", true, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			seedAdminTarget(t, a, 1)
			auth := requestAuthFixture(t, a, "target", tc.bearer)
			expires := a.now().UTC().Add(time.Hour)
			query := "UPDATE sessions SET expires_at=? WHERE user_id='target'"
			if tc.bearer {
				query = "UPDATE api_tokens SET expires_at=?,last_used_at=NULL WHERE user_id='target'"
			}
			if _, err := a.db.Exec(query, messageTimestamp(expires)); err != nil {
				t.Fatal(err)
			}
			reads := 0
			a.setNow(func() time.Time {
				reads++
				if reads <= tc.validReads {
					return expires.Add(-time.Nanosecond)
				}
				return expires
			})
			if user, err := auth(); user != nil || !errors.Is(err, errAuthenticationFailed) {
				t.Fatalf("expired credential authenticated=%v err=%v", user != nil, err)
			}
			if tc.bearer && tc.validReads == 1 {
				var used int
				if err := a.db.QueryRow("SELECT COUNT(last_used_at) FROM api_tokens WHERE user_id='target'").Scan(&used); err != nil || used != 0 {
					t.Fatalf("marked expired token used=%d err=%v", used, err)
				}
			}
		})
	}
}
