package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLogoutReportsRevocationFailureAndClearsBrowserCookie(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	server := httptest.NewServer(a.Router())
	defer server.Close()
	client := &testClient{t: t, server: server}
	if status := client.do("POST", "/api/auth/login", map[string]string{"email": a.config().AdminEmail, "password": a.config().AdminPassword}, nil); status != http.StatusOK || client.cookie == nil {
		t.Fatal("login", status)
	}
	logout := func(want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "https://mail.example.test/api/auth/logout", nil)
		req.AddCookie(client.cookie)
		w := httptest.NewRecorder()
		a.handleLogout(w, req)
		cookies := w.Result().Cookies()
		if w.Code != want || len(cookies) != 1 || cookies[0].Name != client.cookie.Name || cookies[0].MaxAge >= 0 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].Path != "/" {
			t.Fatalf("logout status %d, want %d with expired cookie", w.Code, want)
		}
		if strings.Contains(w.Body.String(), "synthetic database failure") {
			t.Fatal("database detail in response")
		}
	}
	for _, action := range []string{"ABORT,'synthetic database failure'", "IGNORE"} {
		if _, err := a.db.Exec("CREATE TRIGGER fail_logout BEFORE DELETE ON sessions BEGIN SELECT RAISE(" + action + "); END"); err != nil {
			t.Fatal(err)
		}
		logout(http.StatusInternalServerError)
		if status := client.do(http.MethodGet, "/api/me", nil, nil); status != http.StatusOK {
			t.Fatalf("session status after failed logout=%d", status)
		}
		if _, err := a.db.Exec("DROP TRIGGER fail_logout"); err != nil {
			t.Fatal(err)
		}
	}
	logout(http.StatusOK)
	logout(http.StatusOK)
	var count int
	if err := a.db.QueryRow("SELECT count(*) FROM sessions").Scan(&count); err != nil || count != 0 {
		t.Fatal("session not revoked", count, err)
	}
}

func TestLogoutRevokesOnlyCurrentSessionAfterDisconnect(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	other := &testClient{t: t, server: client.server}
	if code := other.do("POST", "/api/auth/login", map[string]string{"email": a.config().AdminEmail, "password": a.config().AdminPassword}, nil); code != 200 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/auth/logout", nil)
	req.AddCookie(client.cookie)
	cancel()
	w := httptest.NewRecorder()
	a.handleLogout(w, req)
	if w.Code != 200 {
		t.Fatalf("logout status=%d", w.Code)
	}
	if code := client.do("GET", "/api/me", nil, nil); code != 401 {
		t.Fatalf("revoked session status=%d", code)
	}
	if code := other.do("GET", "/api/me", nil, nil); code != 200 {
		t.Fatalf("other session status=%d", code)
	}
}
