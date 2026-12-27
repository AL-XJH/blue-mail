package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type loginTestResponse struct {
	status     int
	retryAfter string
	body       map[string]any
}

// newTestAppBehindProxy mirrors the bundled Compose deployment, where Nginx fronts
// the API and appends the real peer to X-Forwarded-For. Without a trusted proxy
// count the forwarding header is ignored, so these tests could not vary client IP.
func newTestAppBehindProxy(t *testing.T) *App {
	t.Helper()
	dir := newTestDir(t)
	return newTestAppWithConfig(t, Config{
		Addr:              ":0",
		DBPath:            filepath.Join(dir, "blue-mail.db"),
		DataDir:           filepath.Join(dir, "data"),
		CookieName:        "blue_mail_test",
		SessionTTLHours:   24,
		AdminEmail:        "admin@blue-mail.local",
		AdminPassword:     "ChangeMe123!",
		PublicHostname:    "mail.example.test",
		PublicBaseURL:     "http://localhost:5173",
		AllowInsecureHTTP: true,
		TrustedProxyCount: 1,
	})
}

func doLoginTestRequest(t *testing.T, serverURL, clientIP string, payload map[string]string) loginTestResponse {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, serverURL+"/api/auth/login", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", clientIP)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var decoded map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	return loginTestResponse{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After"), body: decoded}
}

func TestLoginRateLimitPasswordAccountAndSuccessReset(t *testing.T) {
	a := newTestAppBehindProxy(t)
	now := time.Now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	server := httptest.NewServer(a.Router())
	defer server.Close()

	known := doLoginTestRequest(t, server.URL, "198.51.100.10", map[string]string{
		"email": "admin@blue-mail.local", "password": "wrong-password",
	})
	unknown := doLoginTestRequest(t, server.URL, "198.51.100.11", map[string]string{
		"email": "missing@blue-mail.local", "password": "wrong-password",
	})
	if known.status != http.StatusUnauthorized || unknown.status != http.StatusUnauthorized || known.body["error"] != unknown.body["error"] {
		t.Fatalf("known=%+v unknown=%+v", known, unknown)
	}

	for attempt := 2; attempt <= 4; attempt++ {
		response := doLoginTestRequest(t, server.URL, "198.51.100.10", map[string]string{
			"email": "ADMIN@blue-mail.local", "password": "wrong-password",
		})
		if response.status != http.StatusUnauthorized {
			t.Fatalf("attempt %d status=%d body=%v", attempt, response.status, response.body)
		}
	}
	response := doLoginTestRequest(t, server.URL, "198.51.100.10", map[string]string{
		"email": "admin@blue-mail.local", "password": "ChangeMe123!",
	})
	if response.status != http.StatusOK {
		t.Fatalf("successful login status=%d body=%v", response.status, response.body)
	}

	accountHash := loginRateLimitHash(loginRateLimitAccountScope, "admin@blue-mail.local")
	var accountRows int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM login_rate_limits WHERE scope=? AND subject_hash=?`, loginRateLimitAccountScope, accountHash).Scan(&accountRows); err != nil {
		t.Fatal(err)
	}
	if accountRows != 0 {
		t.Fatalf("account failures were not cleared: %d", accountRows)
	}
	ipHash := loginRateLimitHash(loginRateLimitIPScope, "198.51.100.10")
	var ipFailures int
	if err := a.db.QueryRow(`SELECT failure_count FROM login_rate_limits WHERE scope=? AND subject_hash=?`, loginRateLimitIPScope, ipHash).Scan(&ipFailures); err != nil {
		t.Fatal(err)
	}
	if ipFailures != 4 {
		t.Fatalf("IP failures=%d, want 4", ipFailures)
	}

	for attempt := 1; attempt <= loginRateLimitAccountFailures; attempt++ {
		response = doLoginTestRequest(t, server.URL, "198.51.100.12", map[string]string{
			"email": "admin@blue-mail.local", "password": "wrong-again",
		})
		want := http.StatusUnauthorized
		if attempt == loginRateLimitAccountFailures {
			want = http.StatusTooManyRequests
		}
		if response.status != want {
			t.Fatalf("attempt %d status=%d, want %d body=%v", attempt, response.status, want, response.body)
		}
	}
	if response.retryAfter != "900" {
		t.Fatalf("Retry-After=%q, want 900", response.retryAfter)
	}
}

func TestLoginRateLimitConcurrentFailuresAreNotLost(t *testing.T) {
	a := newTestAppBehindProxy(t)
	a.db.SetMaxOpenConns(12)
	const attempts = 24
	start := make(chan struct{})
	errs := make(chan error, attempts)
	var workers sync.WaitGroup
	for range attempts {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			_, err := a.recordLoginFailure(t.Context(), "parallel@example.test", "198.51.100.77")
			errs <- err
		}()
	}
	close(start)
	workers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, subject := range loginRateLimitSubjects("parallel@example.test", "198.51.100.77") {
		var got int
		if err := a.db.QueryRow(`SELECT failure_count FROM login_rate_limits WHERE scope=? AND subject_hash=?`, subject.scope, subject.hash).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != attempts {
			t.Fatalf("scope=%s count=%d, want all %d concurrent failures", subject.scope, got, attempts)
		}
	}
}

func TestLoginRateLimitIPAddressAcrossAccounts(t *testing.T) {
	a := newTestAppBehindProxy(t)
	now := time.Now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	server := httptest.NewServer(a.Router())
	defer server.Close()

	var response loginTestResponse
	for attempt := 1; attempt <= loginRateLimitIPFailures; attempt++ {
		response = doLoginTestRequest(t, server.URL, "203.0.113.20", map[string]string{
			"email":    "missing" + string(rune('a'+attempt)) + "@blue-mail.local",
			"password": "wrong-password",
		})
		want := http.StatusUnauthorized
		if attempt == loginRateLimitIPFailures {
			want = http.StatusTooManyRequests
		}
		if response.status != want {
			t.Fatalf("attempt %d status=%d, want %d body=%v", attempt, response.status, want, response.body)
		}
	}
	if response.retryAfter != "900" {
		t.Fatalf("Retry-After=%q, want 900", response.retryAfter)
	}

	response = doLoginTestRequest(t, server.URL, "203.0.113.20", map[string]string{
		"email": "admin@blue-mail.local", "password": "ChangeMe123!",
	})
	if response.status != http.StatusTooManyRequests {
		t.Fatalf("blocked IP bypassed with valid account: status=%d body=%v", response.status, response.body)
	}
	now = now.Add(loginRateLimitLockDuration + time.Second)
	response = doLoginTestRequest(t, server.URL, "203.0.113.20", map[string]string{
		"email": "admin@blue-mail.local", "password": "ChangeMe123!",
	})
	if response.status != http.StatusOK {
		t.Fatalf("login after lock expiry status=%d body=%v", response.status, response.body)
	}
}

func TestLoginRateLimitTOTPAndSuccessfulCleanup(t *testing.T) {
	a := newTestAppBehindProxy(t)
	a.updateConfig(func(cfg *Config) { cfg.TwoFactorEnabled = true })
	now := time.Now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	secret, err := newTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE users SET two_factor_secret=?, two_factor_enabled=1 WHERE email=?`, secret, "admin@blue-mail.local"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(a.Router())
	defer server.Close()

	challenge := doLoginTestRequest(t, server.URL, "192.0.2.30", map[string]string{
		"email": "admin@blue-mail.local", "password": "ChangeMe123!",
	})
	challengeToken, _ := challenge.body["challengeToken"].(string)
	if challenge.status != http.StatusOK || challengeToken == "" {
		t.Fatalf("challenge=%+v", challenge)
	}
	for attempt := 1; attempt <= 4; attempt++ {
		response := doLoginTestRequest(t, server.URL, "192.0.2.30", map[string]string{
			"challengeToken": challengeToken, "twoFactorCode": "not-a-code",
		})
		if response.status != http.StatusUnauthorized {
			t.Fatalf("TOTP attempt %d status=%d body=%v", attempt, response.status, response.body)
		}
	}
	code, err := generateTOTP(secret, now)
	if err != nil {
		t.Fatal(err)
	}
	response := doLoginTestRequest(t, server.URL, "192.0.2.30", map[string]string{
		"challengeToken": challengeToken, "twoFactorCode": code,
	})
	if response.status != http.StatusOK {
		t.Fatalf("valid TOTP status=%d body=%v", response.status, response.body)
	}
	var accountRows int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM login_rate_limits WHERE scope=? AND subject_hash=?`,
		loginRateLimitAccountScope, loginRateLimitHash(loginRateLimitAccountScope, "admin@blue-mail.local")).Scan(&accountRows); err != nil {
		t.Fatal(err)
	}
	if accountRows != 0 {
		t.Fatalf("TOTP success did not clear account failures: %d", accountRows)
	}

	challenge = doLoginTestRequest(t, server.URL, "192.0.2.31", map[string]string{
		"email": "admin@blue-mail.local", "password": "ChangeMe123!",
	})
	challengeToken, _ = challenge.body["challengeToken"].(string)
	if challengeToken == "" {
		t.Fatalf("second challenge=%+v", challenge)
	}
	for attempt := 1; attempt <= loginRateLimitAccountFailures; attempt++ {
		response = doLoginTestRequest(t, server.URL, "192.0.2.31", map[string]string{
			"challengeToken": challengeToken, "twoFactorCode": "not-a-code",
		})
		want := http.StatusUnauthorized
		if attempt == loginRateLimitAccountFailures {
			want = http.StatusTooManyRequests
		}
		if response.status != want {
			t.Fatalf("TOTP limit attempt %d status=%d, want %d body=%v", attempt, response.status, want, response.body)
		}
	}
	if response.retryAfter != "900" {
		t.Fatalf("TOTP Retry-After=%q, want 900", response.retryAfter)
	}
}

func TestLoginAuditDoesNotLogCredentialsOrTokens(t *testing.T) {
	var logs bytes.Buffer
	dir := newTestDir(t)
	a, err := New(Config{
		Addr:              ":0",
		DBPath:            filepath.Join(dir, "blue-mail.db"),
		DataDir:           filepath.Join(dir, "data"),
		CookieName:        "blue_mail_test",
		SessionTTLHours:   24,
		AdminEmail:        "admin@blue-mail.local",
		AdminPassword:     "ChangeMe123!",
		PublicHostname:    "mail.example.test",
		PublicBaseURL:     "http://localhost:5173",
		AllowInsecureHTTP: true,
	}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })

	server := httptest.NewServer(a.Router())
	defer server.Close()
	password := "NeverLogThisPassword-42"
	_ = doLoginTestRequest(t, server.URL, "198.51.100.40", map[string]string{
		"email": "private-user@example.test", "password": password,
	})

	secret, err := newTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE users SET two_factor_secret=?, two_factor_enabled=1 WHERE email=?`, secret, "admin@blue-mail.local"); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(cfg *Config) { cfg.TwoFactorEnabled = true })
	challengeToken, err := a.createLoginChallenge(context.Background(), mustAdminUserID(t, a))
	if err != nil {
		t.Fatal(err)
	}
	totpCode := "987654"
	_ = doLoginTestRequest(t, server.URL, "198.51.100.41", map[string]string{
		"challengeToken": challengeToken, "twoFactorCode": totpCode,
	})

	output := logs.String()
	for _, secretValue := range []string{password, totpCode, challengeToken, "private-user@example.test"} {
		if strings.Contains(output, secretValue) {
			t.Fatalf("audit log contains sensitive value %q: %s", secretValue, output)
		}
	}
	if !strings.Contains(output, "authentication audit") || !strings.Contains(output, "account_ref") || !strings.Contains(output, "client_ref") {
		t.Fatalf("audit log is missing safe references: %s", output)
	}
}

func mustAdminUserID(t *testing.T, a *App) string {
	t.Helper()
	var userID string
	if err := a.db.QueryRow(`SELECT id FROM users WHERE email=?`, "admin@blue-mail.local").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	return userID
}

func TestReauthReservationLivesUntilRelease(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := time.Now().UTC()
	a.setNow(func() time.Time { return now })
	email, ip := "user@example.test", "192.0.2.12"
	for range loginRateLimitAccountFailures {
		if err := a.beginReauth(t.Context(), email, ip); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(3 * time.Minute)
	if err := a.beginReauth(t.Context(), email, ip); err != errReauthRateLimited {
		t.Fatalf("live attempts forgotten: %v", err)
	}
	for range loginRateLimitAccountFailures {
		a.releaseReauthAttempt(email, ip)
	}
	if err := a.beginReauth(t.Context(), email, ip); err != nil {
		t.Fatal(err)
	}
	a.releaseReauthAttempt(email, ip)
}

func TestReauthConcurrentReservationsCountStoredFailures(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	email, ip := "user@example.test", "192.0.2.12"
	for range loginRateLimitAccountFailures - 1 {
		if err := a.recordReauthFailure(ctx, email, ip); err != nil {
			t.Fatal(err)
		}
	}
	const concurrency = 16
	start := make(chan struct{})
	results := make(chan error, concurrency)
	for range concurrency {
		go func() { <-start; results <- a.beginReauth(ctx, email, ip) }()
	}
	close(start)
	admitted := 0
	for range concurrency {
		err := <-results
		if err == nil {
			admitted++
		} else if err != errReauthRateLimited {
			t.Error(err)
		}
	}
	if admitted != 1 {
		t.Fatalf("admitted=%d want one", admitted)
	}
	if err := a.recordReauthFailure(ctx, email, ip); err != errReauthRateLimited {
		t.Fatal("last failure", err)
	}
	a.releaseReauthAttempt(email, ip)
	if err := a.beginReauth(ctx, email, ip); err != errReauthRateLimited {
		t.Fatal("lock disappeared", err)
	}
	if len(a.reauthInFlight) != 0 {
		t.Fatalf("leaked %d reservations", len(a.reauthInFlight))
	}
	if err := a.beginReauth(ctx, email, "192.0.2.13"); err != nil {
		t.Fatal(err)
	}
	a.releaseReauthAttempt(email, "192.0.2.13")
}

func TestReauthFailureSurvivesDisconnect(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	email, ip := "user@example.test", "192.0.2.12"
	if err := a.recordReauthFailure(ctx, email, ip); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := a.db.QueryRow("SELECT failure_count FROM login_rate_limits WHERE scope=? AND subject_hash=?", loginRateLimitAccountScope, loginRateLimitAccountIPHash(reauthAccountKey(email), ip)).Scan(&count); err != nil || count != 1 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}

func TestReauthStorageFailureDoesNotSpendAttempt(t *testing.T) {
	a := newTestApp(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec("UPDATE users SET password_hash='broken' WHERE id=?", user.ID); err != nil {
		t.Fatal(err)
	}
	r := adminMutationRequest(user, "/api/admin/users", "{}")
	w := httptest.NewRecorder()
	if a.requireAdminReauth(w, r, "current") || w.Code != 500 {
		t.Fatalf("status=%d", w.Code)
	}
	var count int
	if err := a.db.QueryRow("SELECT count(*) FROM login_rate_limits").Scan(&count); err != nil || count != 0 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}

func TestReauthCanceledReadReleasesReservation(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.db.SetMaxOpenConns(1)
	conn, err := a.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{}, 1)
	now := time.Now().UTC()
	a.setNow(func() time.Time {
		select {
		case entered <- struct{}{}:
		default:
		}
		return now
	})
	done := make(chan error, 1)
	go func() { done <- a.beginReauth(ctx, "user@example.test", "192.0.2.1") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("no read started")
	}
	a.reauthInFlightMu.Lock()
	pending := len(a.reauthInFlight)
	a.reauthInFlightMu.Unlock()
	cancel()
	if err := <-done; err != context.Canceled || pending != 2 || len(a.reauthInFlight) != 0 {
		t.Fatalf("pending=%d leaked=%d err=%v", pending, len(a.reauthInFlight), err)
	}
}

func TestReauthRetryAfterReflectsActiveLock(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	const ip = "192.0.2.50"
	email := a.config().AdminEmail
	handler := a.Router()
	check := func(path, body string, status int, retry string) {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":2333"
		req.AddCookie(client.cookie)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get("Retry-After") != retry || status == 429 && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s status=%d retry=%q response=%s", path, w.Code, w.Header().Get("Retry-After"), w.Body.String())
		}
	}
	const tokenPath = "/api/me/api-tokens"
	const body = `{"name":"test","scopes":["messages:read"],"currentPassword":"wrong"}`
	for range loginRateLimitAccountFailures - 1 {
		check(tokenPath, body, 401, "")
	}
	check(tokenPath, body, 429, "900")
	now = now.Add(1250 * time.Millisecond)
	check("/api/me/sessions/revoke", `{"allOthers":true}`, 429, "899")
	check("/api/me/password", `{"currentPassword":"wrong","newPassword":"AnotherStrong6!"}`, 429, "899")
	now = now.Add(loginRateLimitLockDuration)
	check(tokenPath, body, 401, "")
	for range loginRateLimitAccountFailures - 1 {
		if err := a.beginReauth(t.Context(), email, ip); err != nil {
			t.Fatal(err)
		}
		defer a.releaseReauthAttempt(email, ip)
	}
	check(tokenPath, body, 429, "1")
}

func TestLoginRateLimitExternalPruneBoundary(t *testing.T) {
	// Exercise the portable DELETE against real rows, including a western
	// offset that sorts before the cutoff while representing a later instant.
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			cutoff := time.Date(2026, 2, 1, 12, 34, 56, 500000000, time.UTC)
			west := time.FixedZone("west", -8*3600)
			tx, err := a.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			for id, stamp := range map[string]time.Time{"old": cutoff.Truncate(time.Second).Add(-time.Nanosecond), "equal": cutoff, "new": cutoff.Add(time.Nanosecond), "offset": cutoff.Add(time.Minute).In(west), "old_offset": cutoff.Add(-48 * time.Hour).In(west)} {
				if _, err := tx.ExecContext(ctx, "INSERT INTO login_rate_limits(scope,subject_hash,failure_count,window_started_at,blocked_until,updated_at) VALUES('ip',?,1,'','',?)", id, stamp.Format(time.RFC3339Nano)); err != nil {
					t.Fatal(err)
				}
			}
			if err := pruneLoginRateLimits(ctx, tx, driver, cutoff.In(west)); err != nil {
				t.Fatal(err)
			}
			var total, kept int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*),COUNT(CASE WHEN subject_hash IN ('equal','new','offset') THEN 1 END) FROM login_rate_limits").Scan(&total, &kept); err != nil || total != 3 || kept != 3 {
				t.Fatal(total, kept, err)
			}
		})
	}
}

func TestLoginFailureSurvivesDisconnect(t *testing.T) {
	for _, stage := range []string{"password", "invalid-challenge", "disabled-user"} {
		t.Run(stage, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			account := a.config().AdminEmail
			payload := map[string]string{"email": account, "password": "wrong-password"}
			if stage == "invalid-challenge" {
				account = ""
				payload = map[string]string{"challengeToken": "invalid"}
			}
			if stage == "disabled-user" {
				id, token, _ := loginChallengeFixture(t, a)
				if _, err := a.db.Exec("UPDATE users SET disabled=1 WHERE id=?", id); err != nil {
					t.Fatal(err)
				}
				payload = map[string]string{"challengeToken": token}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			// The first transaction starts once the handler knows the attempt failed.
			instance := interleaveBeforeTransaction(t, a, cancel)
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/auth/login", strings.NewReader(jsonEncode(payload)))
			w := httptest.NewRecorder()
			instance.handleLogin(w, r)
			if ctx.Err() == nil || w.Code != http.StatusUnauthorized {
				t.Fatalf("disconnect=%v status=%d", ctx.Err(), w.Code)
			}
			for _, subject := range loginRateLimitSubjects(account, r.RemoteAddr) {
				var failures int
				if err := a.db.QueryRow("SELECT failure_count FROM login_rate_limits WHERE scope=? AND subject_hash=?", subject.scope, subject.hash).Scan(&failures); err != nil || failures != 1 {
					t.Fatalf("scope=%s failures=%d err=%v", subject.scope, failures, err)
				}
			}
		})
	}
}
