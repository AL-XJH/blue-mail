package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func seedTwoFactorLogin(tb testing.TB, a *App) string {
	tb.Helper()
	seedAdminTarget(tb, a, 2)
	seed, err := newTOTPSecret()
	if err != nil {
		tb.Fatal(err)
	}
	stored, err := a.encryptTOTPSecret(seed)
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret=?,mailboxes_created_total=7,mailbox_quota_bonus=3 WHERE id='target'", stored); err != nil {
		tb.Fatal(err)
	}
	return seed
}

func BenchmarkTwoFactorLogin(b *testing.B) {
	a, counts := countedAdminApp(b)
	seed := seedTwoFactorLogin(b, a)
	now := time.Now().UTC()
	a.setNow(func() time.Time { return now })
	var reads, writes int
	for b.Loop() {
		b.StopTimer()
		now = now.Add(30 * time.Second)
		challenge, err := a.createLoginChallenge(b.Context(), "target")
		if err != nil {
			b.Fatal(err)
		}
		code, err := generateTOTP(seed, now)
		if err != nil {
			b.Fatal(err)
		}
		*counts = adminSQLCounts{}
		b.StartTimer()
		w := submitLoginChallenge(a, challenge, code)
		if w.Code != http.StatusOK {
			b.Fatal(w.Code)
		}
		reads += counts.reads
		writes += counts.writes
	}
	b.ReportMetric(float64(reads)/float64(b.N), "reads/op")
	b.ReportMetric(float64(writes)/float64(b.N), "writes/op")
}

func TestTwoFactorLoginQueries(t *testing.T) {
	a, counts := countedAdminApp(t)
	seed := seedTwoFactorLogin(t, a)
	now := time.Now().UTC()
	a.setNow(func() time.Time { return now })
	challenge, err := a.createLoginChallenge(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	code, err := generateTOTP(seed, now)
	if err != nil {
		t.Fatal(err)
	}
	const account = "target@example.test"
	clientIP := httptest.NewRequest(http.MethodPost, "/", nil).RemoteAddr
	for _, ip := range []string{clientIP, "192.0.2.9"} {
		if _, err := a.recordLoginFailure(t.Context(), account, ip); err != nil {
			t.Fatal(err)
		}
	}
	*counts = adminSQLCounts{}
	w := submitLoginChallenge(a, challenge, code)
	var payload struct{ User User }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &payload) != nil {
		t.Fatal(w.Code)
	}
	u := &payload.User
	if u.ID != "target" || !u.TwoFactorEnabled || !userHasPermission(u, PermissionUsersView) || len(u.PermissionGroupIDs) != 2 || u.MailboxesCreatedTotal != 7 || u.MailboxQuotaBonus != 3 || u.MailboxCount != 0 {
		t.Fatal("incorrect account, grants or mailbox counters")
	}
// Successful logins also write the login attempt and administrator audit records.
	if counts.reads != 6 || counts.writes != 6 {
		t.Fatalf("login SQL: %+v", *counts)
	}
	// Only the two IP counters and the other client's pair remain.
	for _, ip := range []string{clientIP, "192.0.2.9"} {
		for _, subject := range loginRateLimitSubjects(account, ip) {
			var exists bool
			if err := a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM login_rate_limits WHERE scope=? AND subject_hash=?)", subject.scope, subject.hash).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			want := subject.scope == loginRateLimitIPScope || (!subject.recordOnly && ip != clientIP)
			if exists != want {
				t.Fatalf("unexpected counter retention for %s, recordOnly=%v", subject.scope, subject.recordOnly)
			}
		}
	}
}

func passwordLoginRequest(tb testing.TB, a *App) *http.Request {
	tb.Helper()
	seedAdminTarget(tb, a, 2)
	if _, err := a.db.Exec("UPDATE users SET password_hash=(SELECT password_hash FROM users WHERE email=?),mailboxes_created_total=7,mailbox_quota_bonus=3 WHERE id='target'", a.config().AdminEmail); err != nil {
		tb.Fatal(err)
	}
	return httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(jsonEncode(map[string]string{"email": "target@example.test", "password": a.config().AdminPassword})))
}

func TestPasswordLoginQueries(t *testing.T) {
	a, counts := countedAdminApp(t)
	r := passwordLoginRequest(t, a)
	w := httptest.NewRecorder()
	*counts = adminSQLCounts{}
	a.handleLogin(w, r)
	var out struct{ User User }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(w.Result().Cookies()) != 1 {
		t.Fatal(w.Code)
	}
	u := &out.User
	if u.ID != "target" || !userHasPermission(u, PermissionUsersView) || len(u.PermissionGroupIDs) != 2 || u.MailboxesCreatedTotal != 7 || u.MailboxQuotaBonus != 3 || u.MailboxCount != 0 {
		t.Fatal("incorrect login response")
	}
// Successful logins also write the login attempt and administrator audit records.
	if counts.reads != 4 || counts.writes != 4 {
		t.Fatalf("password login SQL: %+v", *counts)
	}
}

func TestPasswordLoginReturnsCurrentGrants(t *testing.T) {
	a := newTestApp(t)
	r := passwordLoginRequest(t, a)
	instance := interleaveBeforeTransaction(t, a, func() {
		if _, err := a.db.Exec(`UPDATE users SET display_name='Fresh',mailbox_quota_bonus=1 WHERE id='target'; DELETE FROM user_permission_groups WHERE user_id='target' AND group_id='group001'`); err != nil {
			t.Fatal(err)
		}
	})
	w := httptest.NewRecorder()
	instance.handleLogin(w, r)
	var out struct{ User User }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatal(w.Code)
	}
	if u := &out.User; u.DisplayName != "Fresh" || u.MailboxQuotaBonus != 1 || len(u.PermissionGroupIDs) != 1 || userHasPermission(u, PermissionUsersView) {
		t.Fatal("login returned stale user or grants")
	}
}
