package app

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestInsertSessionUsesApplicationClockForCookieMaxAge(t *testing.T) {
	a := newTestApp(t)
	now := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, mustAdminUserID(t, a))
	if err != nil {
		t.Fatal(err)
	}
	want := a.config().SessionTTLHours * 60 * 60
	if cookie.MaxAge != want || !cookie.Expires.Equal(now.Add(time.Duration(a.config().SessionTTLHours)*time.Hour)) {
		t.Fatalf("cookie lifetime max-age=%d expires=%s want max-age=%d expires=%s", cookie.MaxAge, cookie.Expires, want, now.Add(time.Duration(a.config().SessionTTLHours)*time.Hour))
	}
}

func TestSessionTTLBoundBeforeDurationConversion(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	userID := mustAdminUserID(t, a)
	const hours = 24 * 365
	const tooMany = 3_000_000 // overflows time.Duration when multiplied by time.Hour
	check := func() {
		t.Helper()
		cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, userID)
		if err != nil {
			t.Fatal(err)
		}
		var expiry string
		if err := a.db.QueryRow("SELECT expires_at FROM sessions WHERE token_hash=?", hashToken(cookie.Value)).Scan(&expiry); err != nil {
			t.Fatal(err)
		}
		want := now.Add(hours * time.Hour)
		if cookie.MaxAge != hours*3600 || !cookie.Expires.Equal(want) || !parseTime(expiry).Equal(want) {
			t.Errorf("cookie max-age=%d expires=%v stored=%s want %v", cookie.MaxAge, cookie.Expires, expiry, want)
		}
	}
	a.updateConfig(func(c *Config) { c.SessionTTLHours = tooMany })
	check()
	if _, err := a.db.Exec("INSERT INTO system_settings(key,value,updated_at) VALUES('sessionTtlHours','3000000','') ON CONFLICT(key) DO UPDATE SET value=excluded.value"); err != nil {
		t.Fatal(err)
	}
	if err := a.loadPersistedSystemSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := a.config().SessionTTLHours; got != hours {
		t.Errorf("reloaded TTL=%d want %d", got, hours)
	}
	check()
}
