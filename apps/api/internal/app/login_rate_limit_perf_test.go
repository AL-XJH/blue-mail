package app

import (
	"strings"
	"testing"
	"time"
)

func BenchmarkLoginFailureWithRecentRows(b *testing.B) {
	a, counts := countedAdminApp(b)
	ctx := b.Context()
	now := time.Date(2026, 2, 1, 12, 34, 56, 123000000, time.UTC)
	a.setNow(func() time.Time { return now })
	stamp := now.Add(-time.Hour).Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `WITH RECURSIVE batch(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM batch WHERE n<20000)
 INSERT INTO login_rate_limits(scope,subject_hash,failure_count,window_started_at,blocked_until,updated_at)
 SELECT 'account',printf('%064x',n),1,?,'',? FROM batch`, stamp, stamp); err != nil {
		b.Fatal(err)
	}
	*counts = adminSQLCounts{}
	for b.Loop() {
		if _, err := a.recordLoginFailure(ctx, "recent@example.test", "192.0.2.91"); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads+counts.writes)/float64(b.N), "statements/op")
}

func TestLoginRateLimitPruneCutoff(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := time.Date(2026, 2, 1, 12, 34, 56, 500000000, time.UTC)
	a.setNow(func() time.Time { return now })
	cutoff := now.Add(-loginRateLimitRetention)
	for id, stamp := range map[string]time.Time{
		"before": cutoff.Truncate(time.Second), "equal": cutoff, "after": cutoff.Add(time.Millisecond),
		"offset": cutoff.Add(-time.Minute).In(time.FixedZone("east", 8*3600)),
	} {
		if _, err := a.db.Exec(`INSERT INTO login_rate_limits(scope,subject_hash,failure_count,window_started_at,blocked_until,updated_at) VALUES('account',?,1,?,'',?)`, id, stamp.Format(time.RFC3339Nano), stamp.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.recordLoginFailure(t.Context(), "check@example.test", "192.0.2.91"); err != nil {
		t.Fatal(err)
	}
	var removed, retained int
	if err := a.db.QueryRow(`SELECT count(*) FILTER(WHERE subject_hash IN ('before','offset')),count(*) FILTER(WHERE subject_hash IN ('equal','after')) FROM login_rate_limits`).Scan(&removed, &retained); err != nil || removed != 0 || retained != 2 {
		t.Fatal(removed, retained, err)
	}
}

func TestLoginRateLimitPruneIndexMigration(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	if _, err := a.db.Exec(`DROP INDEX idx_login_rate_limits_julian;CREATE INDEX idx_login_rate_limits_updated ON login_rate_limits(updated_at)`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.recordLoginFailure(ctx, "legacy@example.test", "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var retained, legacy int
	if err := a.db.QueryRow(`SELECT count(*),(SELECT count(*) FROM sqlite_schema WHERE name='idx_login_rate_limits_updated') FROM login_rate_limits`).Scan(&retained, &legacy); err != nil || retained != 3 || legacy != 0 {
		t.Fatal(retained, legacy, err)
	}
	var id, parent, unused int
	var plan string
	if err := a.db.QueryRow("EXPLAIN QUERY PLAN "+pruneLoginRateLimitsSQL, a.now().UTC().Format(time.RFC3339Nano)).Scan(&id, &parent, &unused, &plan); err != nil || !strings.Contains(plan, "SEARCH login_rate_limits USING INDEX idx_login_rate_limits_julian") {
		t.Fatal(plan, err)
	}
	t.Log(plan)
}

func BenchmarkLoginRateLimitProbes(b *testing.B) {
	a, counts := countedAdminApp(b)
	ctx := b.Context()
	const email, ip = "probe@example.test", "192.0.2.16"
	for _, account := range []string{email, reauthAccountKey(email)} {
		if _, err := a.recordLoginFailure(ctx, account, ip); err != nil {
			b.Fatal(err)
		}
	}
	b.Run("login", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			if retry, err := a.checkLoginRateLimit(ctx, email, ip); err != nil || retry != 0 {
				b.Fatal(retry, err)
			}
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	})
	b.Run("reauth", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			if err := a.beginReauth(ctx, email, ip); err != nil {
				b.Fatal(err)
			}
			a.releaseReauthAttempt(email, ip)
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	})
}

func TestLoginRateLimitProbesUseOneRead(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	const email, ip = "probe@example.test", "192.0.2.16"
	now := time.Date(2026, 3, 5, 10, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	account := reauthAccountKey(email)
	seed := func(scope, hash string, count int, blocked time.Time) {
		t.Helper()
		stamp := now.Format(time.RFC3339Nano)
		if _, err := a.db.Exec("INSERT INTO login_rate_limits(scope,subject_hash,failure_count,window_started_at,blocked_until,updated_at) VALUES(?,?,?,?,?,?)", scope, hash, count, stamp, blocked.Format(time.RFC3339Nano), stamp); err != nil {
			t.Fatal(err)
		}
	}
	check := func(user string, want time.Duration) {
		t.Helper()
		*counts = adminSQLCounts{}
		if got, err := a.checkLoginRateLimit(ctx, user, ip); err != nil || got != want || counts.reads != 1 || counts.writes != 0 {
			t.Fatal(got, want, err, *counts)
		}
	}
	reserve := func(want error) {
		t.Helper()
		*counts = adminSQLCounts{}
		err := a.beginReauth(ctx, email, ip)
		if err == nil {
			a.releaseReauthAttempt(email, ip)
		}
		if err != want || counts.reads != 1 || counts.writes != 0 || len(a.reauthInFlight) != 0 {
			t.Fatal(err, want, *counts)
		}
	}
	check(account, 0)
	reserve(nil)
	seed("account", loginRateLimitHash("account", account), 30, now.Add(time.Hour))
	check(account, 0)
	reserve(nil)
	seed("ip", loginRateLimitHash("ip", ip), loginRateLimitIPFailures-1, now.Add(2*time.Minute))
	check("", 2*time.Minute)
	reserve(errReauthRateLimited)
	seed("account", loginRateLimitAccountIPHash(account, ip), 1, now.Add(time.Minute).In(time.FixedZone("east", 8*3600)))
	check(account, 2*time.Minute)
	now = now.Add(2 * time.Minute)
	check(account, 0)
	reserve(nil)
	if _, err := a.db.Exec("UPDATE login_rate_limits SET failure_count=? WHERE scope='ip'", loginRateLimitIPFailures); err != nil {
		t.Fatal(err)
	}
	reserve(errReauthRateLimited)
}

func TestLoginRateLimitBatchBoundaries(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	now := time.Date(2026, 2, 1, 12, 34, 56, 123456789, time.UTC)
	a.setNow(func() time.Time { return now })
	const email, ip = "batch@example.test", "192.0.2.99"
	attempt := func(account, address string, retry time.Duration, maxStatements int) {
		t.Helper()
		*counts = adminSQLCounts{}
		got, err := a.recordLoginFailure(ctx, account, address)
		if err != nil || got != retry || counts.reads+counts.writes > maxStatements {
			t.Fatalf("retry=%v want=%v counts=%+v err=%v", got, retry, *counts, err)
		}
	}
	for i := 1; i < loginRateLimitAccountFailures; i++ {
		attempt(email, ip, 0, 3)
	}
	attempt(email, ip, loginRateLimitLockDuration, 5)
	attempt(email, "192.0.2.100", 0, 3) // plain account is audit-only
	attempt("", ip, 0, 3)
	now = now.Add(loginRateLimitWindow)
	attempt(email, ip, 0, 6)
	for _, subject := range loginRateLimitSubjects(email, ip) {
		var n int
		var blocked, window string
		err := a.db.QueryRow("SELECT failure_count,blocked_until,window_started_at FROM login_rate_limits WHERE scope=? AND subject_hash=?", subject.scope, subject.hash).Scan(&n, &blocked, &window)
		if err != nil || n != 1 || blocked != "" || !parseTime(window).Equal(now) {
			t.Fatalf("window did not restart: count=%d err=%v", n, err)
		}
	}
}

func TestLoginRateLimitSkippedCounterRollsBack(t *testing.T) {
	a, _ := countedAdminApp(t)
	if _, err := a.db.Exec("CREATE TRIGGER skip_ip BEFORE INSERT ON login_rate_limits WHEN NEW.scope='ip' BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.recordLoginFailure(t.Context(), "batch@example.test", "192.0.2.99"); err == nil {
		t.Fatal("skipped IP counter accepted")
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM login_rate_limits").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
