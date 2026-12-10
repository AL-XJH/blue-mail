package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// R6 BUG-001：第三方从 IP1 对某账号连续错密码，不能让账号本人从 IP2 用正确密码也被 429。
func TestLoginRateLimitAccountLockIsPerClientIP(t *testing.T) {
	a := newTestAppBehindProxy(t)
	now := time.Now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	server := httptest.NewServer(a.Router())
	defer server.Close()

	var response loginTestResponse
	for attempt := 1; attempt <= loginRateLimitAccountFailures+3; attempt++ {
		response = doLoginTestRequest(t, server.URL, "198.51.100.60", map[string]string{
			"email": "admin@blue-mail.local", "password": "wrong-password",
		})
	}
	if response.status != http.StatusTooManyRequests {
		t.Fatalf("attacker IP not limited: status=%d", response.status)
	}
	response = doLoginTestRequest(t, server.URL, "198.51.100.60", map[string]string{
		"email": "admin@blue-mail.local", "password": "ChangeMe123!",
	})
	if response.status != http.StatusTooManyRequests {
		t.Fatalf("locked (account,IP) accepted correct password: status=%d", response.status)
	}
	response = doLoginTestRequest(t, server.URL, "198.51.100.61", map[string]string{
		"email": "ADMIN@blue-mail.local", "password": "ChangeMe123!",
	})
	if response.status != http.StatusOK {
		t.Fatalf("owner from other IP blocked: status=%d body=%v", response.status, response.body)
	}
}
