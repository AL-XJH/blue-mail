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
