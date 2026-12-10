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

	// 预占名额的兜底过期时间。正常路径由调用方 defer 释放；万一某个
	// 调用点漏了释放，名额也不会永久占住。
	loginRateLimitReservationTTL = 2 * time.Minute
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

func (a *App) checkLoginRateLimit(ctx context.Context, account, clientIP string) (time.Duration, error) {
	now := a.now().UTC()
	var retryAfter time.Duration
	for _, subject := range loginRateLimitSubjects(account, clientIP) {
		if subject.recordOnly {
			continue
		}
		var blockedUntilValue string
		err := a.db.QueryRowContext(ctx, `SELECT blocked_until FROM login_rate_limits WHERE scope=? AND subject_hash=?`, subject.scope, subject.hash).Scan(&blockedUntilValue)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, err
		}
		blockedUntil := parseTime(blockedUntilValue)
		if remaining := blockedUntil.Sub(now); remaining > retryAfter {
			retryAfter = remaining
		}
	}
	return retryAfter, nil
}

func (a *App) recordLoginFailure(ctx context.Context, account, clientIP string) (time.Duration, error) {
	now := a.now().UTC()

	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	for _, subject := range loginRateLimitSubjects(account, clientIP) {
		if err := a.upsertLoginFailure(ctx, tx, subject, now); err != nil {
			return 0, err
		}
	}
	// updated_at 是小数位可变的 RFC3339Nano，直接按文本比较会把同一秒内的
	// 时间排错。julianday 先把两侧都转成可比较的时间值，与上面窗口判断一致。
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_rate_limits WHERE julianday(updated_at)<julianday(?)`, now.Add(-loginRateLimitRetention).Format(time.RFC3339Nano)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return a.checkLoginRateLimit(ctx, account, clientIP)
}

func (a *App) upsertLoginFailure(ctx context.Context, tx *sql.Tx, subject loginRateLimitSubject, now time.Time) error {
	nowValue := now.Format(time.RFC3339Nano)
	var count int
	var windowRaw, blockedRaw string
	err := tx.QueryRowContext(ctx, `SELECT failure_count,window_started_at,blocked_until FROM login_rate_limits WHERE scope=? AND subject_hash=?`, subject.scope, subject.hash).
		Scan(&count, &windowRaw, &blockedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `INSERT INTO login_rate_limits(scope,subject_hash,failure_count,window_started_at,blocked_until,updated_at) VALUES(?,?,1,?,'',?)`,
			subject.scope, subject.hash, nowValue, nowValue)
		return err
	}
	if err != nil {
		return err
	}
	// 在 Go 里算窗口与锁定，而不是一条 CASE 语句：原先的 SQL 把「窗口过期」
	// 放在第一条分支，5 次失败落在窗口末尾时锁会延续到窗口之后，而窗口一过期
	// 同一次失败又把这把仍生效的锁清掉——枚举者在锁定期间试一次就能解锁并
	// 重置计数。时间戳是小数位可变的 RFC3339Nano，SQL 里做时间比较也不可靠。
	windowStart := parseTime(windowRaw)
	if windowStart.IsZero() || now.Sub(windowStart) >= loginRateLimitWindow {
		count = 0
		windowStart = now
	}
	count++
	// 已有锁定优先于窗口计时：两个计时器相互独立，窗口到期不代表可以提前放行。
	if blocked := parseTime(blockedRaw); !blocked.After(now) {
		blockedRaw = ""
		if count >= subject.limit {
			blockedRaw = now.Add(loginRateLimitLockDuration).Format(time.RFC3339Nano)
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE login_rate_limits SET failure_count=?,window_started_at=?,blocked_until=?,updated_at=? WHERE scope=? AND subject_hash=?`,
		count, windowStart.Format(time.RFC3339Nano), blockedRaw, nowValue, subject.scope, subject.hash)
	return err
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

func respondLoginRateLimited(w http.ResponseWriter, retryAfter time.Duration) {
	seconds := int(math.Ceil(retryAfter.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	respondError(w, http.StatusTooManyRequests, "登录尝试过于频繁，请稍后重试")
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

func (a *App) beginReauth(ctx context.Context, email, clientIP string) error {
	email = reauthAccountKey(email)
	retryAfter, err := a.checkLoginRateLimit(ctx, email, clientIP)
	if err != nil {
		return err
	}
	if retryAfter > 0 {
		return errReauthRateLimited
	}
	// 只读计数、等验证失败后再写库是 check-then-act：并发请求会在任何
	// 失败落库前全部通过检查，5 次阈值被并行爆破绕过。这里先预占名额，
	// 把「已失败次数 + 正在验证的请求」一起计入阈值。
	return a.reserveReauthAttempt(ctx, email, clientIP)
}

// reauthInFlight 记录正在验证中的再认证请求数，按限速 subject 统计。
// 计数只在进程内有效；本服务是单进程 SQLite 部署，足以堵住并发绕过。
type reauthInFlight struct {
	count      int
	lastActive time.Time
}

// 计数挂在 App 上而不是包级：它镜像的是这个库里的失败计数，跨 App（测试里
// 每个用例一个新库）共用会让别人的在途请求把自己算成超限。
func (a *App) reauthInFlightSubjects() map[string]*reauthInFlight {
	if a.reauthInFlight == nil {
		a.reauthInFlight = make(map[string]*reauthInFlight)
	}
	return a.reauthInFlight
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

func (a *App) reserveReauthAttempt(ctx context.Context, email, clientIP string) error {
	now := a.now().UTC()
	subjects := loginRateLimitSubjects(email, clientIP)

	if err := ctx.Err(); err != nil {
		return err
	}
	failures := make([]int, len(subjects))
	for i, subject := range subjects {
		count, err := a.loginRateLimitFailureCount(ctx, subject, now)
		if err != nil {
			return err
		}
		failures[i] = count
	}

	if err := a.lockReauthInFlight(ctx); err != nil {
		return err
	}
	defer a.reauthInFlightMu.Unlock()
	shared := a.reauthInFlightSubjects()

	for key, entry := range shared {
		if now.Sub(entry.lastActive) >= loginRateLimitReservationTTL {
			delete(shared, key)
		}
	}

	for i, subject := range subjects {
		if subject.recordOnly {
			continue
		}
		inFlight := 0
		if entry := shared[reauthInFlightKey(subject)]; entry != nil {
			inFlight = entry.count
		}
		if failures[i]+inFlight >= subject.limit {
			return errReauthRateLimited
		}
	}

	for _, subject := range subjects {
		key := reauthInFlightKey(subject)
		entry := shared[key]
		if entry == nil {
			entry = &reauthInFlight{}
			shared[key] = entry
		}
		entry.count++
		entry.lastActive = now
	}
	return nil
}

// releaseReauthAttempt 释放 beginReauth 预占的名额，必须与 beginReauth
// 成功返回一一对应（调用方用 defer）。
func (a *App) releaseReauthAttempt(email, clientIP string) {
	email = reauthAccountKey(email)
	a.reauthInFlightMu.Lock()
	defer a.reauthInFlightMu.Unlock()
	subjects := a.reauthInFlightSubjects()

	for _, subject := range loginRateLimitSubjects(email, clientIP) {
		key := reauthInFlightKey(subject)
		entry := subjects[key]
		if entry == nil {
			continue
		}
		entry.count--
		if entry.count <= 0 {
			delete(subjects, key)
		}
	}
}

// loginRateLimitFailureCount 读取当前窗口内的失败次数；窗口已过期按 0 计，
// 与 upsertLoginFailure 的重置逻辑保持一致。
func (a *App) loginRateLimitFailureCount(ctx context.Context, subject loginRateLimitSubject, now time.Time) (int, error) {
	var count int
	var windowRaw string
	err := a.db.QueryRowContext(ctx, `SELECT failure_count,window_started_at FROM login_rate_limits WHERE scope=? AND subject_hash=?`, subject.scope, subject.hash).
		Scan(&count, &windowRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	windowStart := parseTime(windowRaw)
	if windowStart.IsZero() || now.Sub(windowStart) >= loginRateLimitWindow {
		return 0, nil
	}
	return count, nil
}

func (a *App) recordReauthFailure(ctx context.Context, email, clientIP string) error {
	retryAfter, err := a.recordLoginFailure(ctx, reauthAccountKey(email), clientIP)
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
