package app

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	loginRateLimitAccountScope = "account"
	loginRateLimitIPScope      = "ip"

	loginRateLimitAccountFailures = 5
	loginRateLimitIPFailures      = 20
	loginRateLimitWindow          = 15 * time.Minute
	loginRateLimitLockDuration    = 15 * time.Minute
	loginRateLimitRetention       = 24 * time.Hour
)

type loginRateLimitSubject struct {
	scope string
	hash  string
	limit int
	// recordOnly 的主体只计数（审计/策略用），不在 checkLoginRateLimit 中硬拒。
	recordOnly bool
}

// loginRateLimitAccountIPScope 是 (账号, 客户端 IP) 组合维度。BUG-001：纯账号
// 维度硬锁可被任意第三方用 5 次错密码触发，让本人正确密码也 429；硬锁改为
// 按组合计数，纯账号维度只记录不拒绝，IP 维度硬限流保留。
// 表上有 CHECK scope IN ('account','ip')，为避免改表结构，组合计数仍存为
// scope=account，只用独立命名空间的哈希区分，与纯账号计数不会碰撞。
const loginRateLimitAccountIPScope = "account_ip"

func loginRateLimitAccountIPHash(account, clientIP string) string {
	return loginRateLimitHash(loginRateLimitAccountIPScope, normalizeEmail(account)+"\x00"+normalizeLoginClientIP(clientIP))
}

func loginRateLimitSubjects(account, clientIP string) []loginRateLimitSubject {
	subjects := make([]loginRateLimitSubject, 0, 3)
	if account = normalizeEmail(account); account != "" {
		subjects = append(subjects, loginRateLimitSubject{
			scope: loginRateLimitAccountScope,
			hash:  loginRateLimitAccountIPHash(account, clientIP),
			limit: loginRateLimitAccountFailures,
		}, loginRateLimitSubject{
			scope:      loginRateLimitAccountScope,
			hash:       loginRateLimitHash(loginRateLimitAccountScope, account),
			limit:      loginRateLimitAccountFailures,
			recordOnly: true,
		})
	}
	clientIP = normalizeLoginClientIP(clientIP)
	subjects = append(subjects, loginRateLimitSubject{
		scope: loginRateLimitIPScope,
		hash:  loginRateLimitHash(loginRateLimitIPScope, clientIP),
		limit: loginRateLimitIPFailures,
	})
	return subjects
}

func normalizeLoginClientIP(remoteAddr string) string {
	remoteAddr = strings.TrimSpace(remoteAddr)
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		remoteAddr = host
	}
	remoteAddr = strings.Trim(remoteAddr, "[]")
	if ip := net.ParseIP(remoteAddr); ip != nil {
		return ip.String()
	}
	if remoteAddr == "" {
		return "unknown"
	}
	return strings.ToLower(remoteAddr)
}

func loginRateLimitHash(scope, value string) string {
	sum := sha256.Sum256([]byte("blue-mail-login-rate-limit\x00" + scope + ":" + value))
	return hex.EncodeToString(sum[:])
}

// 审计引用不能复用上面的固定盐哈希：IPv4 只有 2^32 种、邮箱也能枚举，
// 拿到日志的人可以反推出原始地址。AuthPolicySecret 是部署级持久密钥；
// 开发态没有该密钥时退回进程内随机密钥，至少不会跨进程/跨部署可关联。
var loginRateLimitAuditFallbackKey = func() []byte {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil
	}
	return key
}()

func loginRateLimitRefWithKey(key []byte, scope, value string) string {
	if len(key) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("blue-mail-login-rate-limit-audit\x00" + scope + ":" + value))
	return hex.EncodeToString(mac.Sum(nil)[:8])
}

func loginRateLimitRef(scope, value string) string {
	return loginRateLimitRefWithKey(loginRateLimitAuditFallbackKey, scope, value)
}

func loginRateLimitRefWithSecret(secret, scope, value string) string {
	key := []byte(strings.TrimSpace(secret))
	if len(key) == 0 {
		return loginRateLimitRef(scope, value)
	}
	return loginRateLimitRefWithKey(key, scope, value)
}

// Read the account/IP pair and the IP limit together. The plain account
// counter is audit-only. UNION ALL keeps both lookups on the composite key,
// including for empty accounts, which only have an IP limit.
func (a *App) loginLimitRows(ctx context.Context, subjects []loginRateLimitSubject, withCounts bool) (*sql.Rows, error) {
	columns := "blocked_until"
	if withCounts {
		columns = "scope,failure_count,window_started_at,blocked_until"
	}
	lookup := "SELECT " + columns + " FROM login_rate_limits WHERE scope=? AND subject_hash=?"
	query := ""
	args := make([]any, 0, 4)
	for _, subject := range subjects {
		if subject.recordOnly {
			continue
		}
		if query != "" {
			query += " UNION ALL "
		}
		query += lookup
		args = append(args, subject.scope, subject.hash)
	}
	return a.db.QueryContext(ctx, query, args...)
}

func (a *App) checkLoginRateLimit(ctx context.Context, account, clientIP string) (time.Duration, error) {
	now := a.now().UTC()
	rows, err := a.loginLimitRows(ctx, loginRateLimitSubjects(account, clientIP), false)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var retryAfter time.Duration
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return 0, err
		}
		// Compare instants, including legacy fractional seconds and offsets.
		retryAfter = max(retryAfter, parseTime(raw).Sub(now))
	}
	return retryAfter, rows.Err()
}

const pruneLoginRateLimitsSQL = `DELETE FROM login_rate_limits WHERE julianday(updated_at)<julianday(?)`

func pruneLoginRateLimits(ctx context.Context, tx *sql.Tx, driver string, cutoff time.Time) error {
	if driver == databaseDriverMySQL || driver == databaseDriverPostgres {
		// External schemas index the UTC text column. Keep the entire boundary
		// second to avoid ordering optional fractions against 'Z'. Give legacy
		// timestamps with a numeric offset a full day of additional margin.
		const second = "2006-01-02T15:04:05"
		cutoff = cutoff.UTC()
		_, err := tx.ExecContext(ctx, "DELETE FROM login_rate_limits WHERE updated_at<? AND (updated_at LIKE '%Z' OR updated_at<?)", cutoff.Format(second), cutoff.Add(-24*time.Hour).Format(second))
		return err
	}
	// SQLite has an expression index that also handles historical offsets.
	_, err := tx.ExecContext(ctx, pruneLoginRateLimitsSQL, cutoff.UTC().Format(time.RFC3339Nano))
	return err
}

func (a *App) recordLoginFailure(ctx context.Context, account, clientIP string) (time.Duration, error) {
	now := a.now().UTC()

	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	if err := a.incrementLoginFailures(ctx, tx, loginRateLimitSubjects(account, clientIP), now); err != nil {
		return 0, err
	}
	if err := pruneLoginRateLimits(ctx, tx, a.config().DBDriver, now.Add(-loginRateLimitRetention)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return a.checkLoginRateLimit(ctx, account, clientIP)
}

// The first statement locks and increments all counters in subject order.
// Resolve legacy RFC3339 offsets and independent lock/window deadlines in Go
// while those locks are held. Most attempts require no further counter write.
func (a *App) incrementLoginFailures(ctx context.Context, tx *sql.Tx, subjects []loginRateLimitSubject, now time.Time) error {
	driver := a.config().DBDriver
	stamp := now.Format(time.RFC3339Nano)
	args := make([]any, 0, 4*len(subjects))
	for _, subject := range subjects {
		args = append(args, subject.scope, subject.hash, stamp, stamp)
	}
	values := strings.TrimSuffix(strings.Repeat("(?,?,1,?,'',?),", len(subjects)), ",")
	query := upsertSQL(driver, "INSERT INTO login_rate_limits(scope,subject_hash,failure_count,window_started_at,blocked_until,updated_at) VALUES "+values, "(scope,subject_hash)",
		"failure_count=login_rate_limits.failure_count+1,updated_at=excluded.updated_at",
		"failure_count=failure_count+1,updated_at=VALUES(updated_at)")
	const fields = "scope,subject_hash,failure_count,window_started_at,blocked_until"
	if driver == databaseDriverMySQL {
		// MySQL lacks INSERT RETURNING. Read the locked rows together.
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
		query = "SELECT " + fields + " FROM login_rate_limits WHERE " + strings.TrimSuffix(strings.Repeat("(scope=? AND subject_hash=?) OR ", len(subjects)), " OR ") + " FOR UPDATE"
		args = args[:0]
		for _, subject := range subjects {
			args = append(args, subject.scope, subject.hash)
		}
	} else {
		query += " RETURNING " + fields
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	type counter struct {
		count           int
		window, blocked string
	}
	counters := make([]counter, len(subjects))
	// RETURNING has no row order guarantee. Verify every requested key once.
	for rows.Next() {
		var scope, hash string
		var c counter
		if err := rows.Scan(&scope, &hash, &c.count, &c.window, &c.blocked); err != nil {
			return err
		}
		found := false
		for i, subject := range subjects {
			if subject.scope == scope && subject.hash == hash && counters[i].count == 0 && c.count > 0 {
				counters[i] = c
				found = true
				break
			}
		}
		if !found {
			return errors.New("unexpected login failure counter")
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i, c := range counters {
		if c.count == 0 {
			return errors.New("missing login failure counter")
		}
		subject := subjects[i]
		count, window, blocked := c.count, c.window, c.blocked
		start := parseTime(window)
		if start.IsZero() || now.Sub(start) >= loginRateLimitWindow {
			count, window = 1, stamp
		}
		// An active lock can outlast its original counting window.
		if !parseTime(blocked).After(now) {
			blocked = ""
			if count >= subject.limit {
				blocked = now.Add(loginRateLimitLockDuration).Format(time.RFC3339Nano)
			}
		}
		if count == c.count && window == c.window && blocked == c.blocked {
			continue
		}
		result, err := tx.ExecContext(ctx, "UPDATE login_rate_limits SET failure_count=?,window_started_at=?,blocked_until=? WHERE scope=? AND subject_hash=?", count, window, blocked, subject.scope, subject.hash)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return errors.New("failed to update login failure counter")
		}
	}
	return nil
}

func (a *App) clearLoginAccountFailures(ctx context.Context, account string) error {
	return clearLoginAccountFailures(ctx, a.db, account)
}

type loginRateLimitExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// clearLoginAccountFailures 让调用方可以把清除账户锁定计数并入改密事务，
// 避免密码尚未落库就先清掉计数、随后事务失败却无法回滚。
func clearLoginAccountFailures(ctx context.Context, execer loginRateLimitExecer, account string) error {
	account = normalizeEmail(account)
	if account == "" {
		return nil
	}
	_, err := execer.ExecContext(ctx, `DELETE FROM login_rate_limits WHERE scope=? AND subject_hash=?`,
		loginRateLimitAccountScope, loginRateLimitHash(loginRateLimitAccountScope, account))
	return err
}

// A completed login resets the account and this client pair together. Keep
// IP-wide limits, other clients, and reauthentication counters intact.
func (a *App) clearSuccessfulLoginFailures(ctx context.Context, account, clientIP string) error {
	account = normalizeEmail(account)
	if account == "" {
		return nil
	}
	_, err := a.db.ExecContext(ctx, `DELETE FROM login_rate_limits WHERE scope=? AND subject_hash IN (?,?)`,
		loginRateLimitAccountScope, loginRateLimitHash(loginRateLimitAccountScope, account), loginRateLimitAccountIPHash(account, clientIP))
	return err
}

// clearLoginAccountIPFailures 在凭据验证成功后清除该 (账号, IP) 组合的计数。
func (a *App) clearLoginAccountIPFailures(ctx context.Context, account, clientIP string) error {
	if normalizeEmail(account) == "" {
		return nil
	}
	_, err := a.db.ExecContext(ctx, `DELETE FROM login_rate_limits WHERE scope=? AND subject_hash=?`,
		loginRateLimitAccountScope, loginRateLimitAccountIPHash(account, clientIP))
	return err
}

func (a *App) auditPasswordStageSuccess(account, clientIP string, twoFactorRequired bool) {
	outcome := "success"
	if twoFactorRequired {
		outcome = "challenge_issued"
	}
	a.auditLoginAttempt("password", outcome, account, clientIP)
}

func setAuthRetryAfter(w http.ResponseWriter, retryAfter time.Duration) {
	seconds := int(math.Ceil(retryAfter.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	w.Header().Set("Cache-Control", "no-store")
}

func respondLoginRateLimited(w http.ResponseWriter, retryAfter time.Duration) {
	setAuthRetryAfter(w, retryAfter)
	respondError(w, http.StatusTooManyRequests, "登录尝试过于频繁，请稍后重试")
}

func (a *App) respondReauthRateLimited(w http.ResponseWriter, r *http.Request, email string) {
	// Use the longest active account/IP lock. In-flight reservations alone
	// have no fixed deadline, so suggest a short retry in that case.
	ctx, cancel := context.WithTimeout(r.Context(), 250*time.Millisecond)
	defer cancel()
	retry, err := a.checkLoginRateLimit(ctx, reauthAccountKey(email), r.RemoteAddr)
	if err != nil {
		retry = time.Second
	}
	setAuthRetryAfter(w, retry)
	respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
}

func (a *App) auditLoginAttempt(stage, outcome, account, clientIP string) {
	account = normalizeEmail(account)
	clientIP = normalizeLoginClientIP(clientIP)
	attrs := []any{
		"stage", stage,
		"outcome", outcome,
		"client_ref", loginRateLimitRefWithSecret(a.config().AuthPolicySecret, loginRateLimitIPScope, clientIP),
	}
	if account != "" {
		attrs = append(attrs, "account_ref", loginRateLimitRefWithSecret(a.config().AuthPolicySecret, loginRateLimitAccountScope, account))
	}
	if outcome == "success" || outcome == "challenge_issued" {
		a.log.Info("authentication audit", attrs...)
		return
	}
	a.log.Warn("authentication audit", attrs...)
}

// errReauthRateLimited 表示改密/关 2FA/绑定 Linux.do 的当前密码或 TOTP
// 已经连续错太多次。这些接口以前完全不限速， stolen session 可以无限猜。
var errReauthRateLimited = errors.New("reauthentication rate limited")

// reauthAccountKey 让再认证使用独立的账号计数：匿名登录失败不能耗尽已登录
// 会话的改密/关 2FA 额度（BUG-009）。按 IP 的计数仍然保留。
func reauthAccountKey(email string) string {
	return "reauth:" + normalizeEmail(email)
}

// 先预占，再读取已提交的失败次数。否则正在校验的请求可能在两步之间
// 写入失败并释放名额，导致这次判断既看不到在途请求，也看不到它的失败。
// 按预占次序计入排在自己前面的请求，数据库 I/O 期间不持有进程锁。
func (a *App) beginReauth(ctx context.Context, email, clientIP string) error {
	subjects := loginRateLimitSubjects(reauthAccountKey(email), clientIP)
	ahead := make([]int, len(subjects))
	if err := a.lockReauthInFlight(ctx); err != nil {
		return err
	}
	if a.reauthInFlight == nil {
		a.reauthInFlight = make(map[string]int)
	}
	for i, subject := range subjects {
		if subject.recordOnly {
			continue
		}
		ahead[i] = a.reauthInFlight[reauthInFlightKey(subject)]
		if ahead[i] >= subject.limit {
			a.reauthInFlightMu.Unlock()
			return errReauthRateLimited
		}
	}
	for _, subject := range subjects {
		if !subject.recordOnly {
			a.reauthInFlight[reauthInFlightKey(subject)]++
		}
	}
	a.reauthInFlightMu.Unlock()
	if err := a.checkReauthReservations(ctx, subjects, ahead, a.now().UTC()); err != nil {
		a.releaseReauthAttempt(email, clientIP)
		return err
	}
	return nil
}

func reauthInFlightKey(subject loginRateLimitSubject) string {
	return subject.scope + ":" + subject.hash
}

// lockReauthInFlight 用可取消的轮询等待，避免请求超时后仍卡在 Mutex.Lock。
func (a *App) lockReauthInFlight(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.reauthInFlightMu.TryLock() {
		return nil
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if a.reauthInFlightMu.TryLock() {
				return nil
			}
		}
	}
}

// All successful callers defer this release. Expiring live reservations by
// age would let a late release decrement a newer request's count.
func (a *App) releaseReauthAttempt(email, clientIP string) {
	subjects := loginRateLimitSubjects(reauthAccountKey(email), clientIP)
	a.reauthInFlightMu.Lock()
	defer a.reauthInFlightMu.Unlock()
	for _, subject := range subjects {
		if subject.recordOnly {
			continue
		}
		key := reauthInFlightKey(subject)
		if a.reauthInFlight[key] <= 1 {
			delete(a.reauthInFlight, key)
		} else {
			a.reauthInFlight[key]--
		}
	}
}

// Missing rows have zero failures and were already checked against the
// in-flight limit. A lock can outlive its counting window.
func (a *App) checkReauthReservations(ctx context.Context, subjects []loginRateLimitSubject, ahead []int, now time.Time) error {
	rows, err := a.loginLimitRows(ctx, subjects, true)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var count int
		var scope, windowRaw, blockedRaw string
		if err := rows.Scan(&scope, &count, &windowRaw, &blockedRaw); err != nil {
			return err
		}
		if parseTime(blockedRaw).After(now) {
			return errReauthRateLimited
		}
		start := parseTime(windowRaw)
		if start.IsZero() || now.Sub(start) >= loginRateLimitWindow {
			continue
		}
		// There is exactly one enforced subject per scope. Neither SQL row
		// order nor the presence of the other subject is guaranteed.
		for i, subject := range subjects {
			if !subject.recordOnly && scope == subject.scope && count >= subject.limit-ahead[i] {
				return errReauthRateLimited
			}
		}
	}
	return rows.Err()
}

func (a *App) recordReauthFailure(ctx context.Context, email, clientIP string) error {
	// Credential rejection is already known. Finish its accounting even if
	// the caller disconnects, with a bounded wait for a database connection.
	stateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	retryAfter, err := a.recordLoginFailure(stateCtx, reauthAccountKey(email), clientIP)
	if err != nil {
		// 调用方只把 errReauthRateLimited 当回事，其余错误一律走普通 401；
		// 不在这里留日志，写库失败（限流失效）就完全看不见。
		a.log.Warn("failed to record reauthentication failure", "error", err)
		return err
	}
	if retryAfter > 0 {
		return errReauthRateLimited
	}
	return nil
}
