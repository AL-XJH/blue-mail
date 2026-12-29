package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Use the administrator-configured public URL, not proxy/request headers: TLS
// may terminate upstream, and clients must not be able to downgrade cookies.
func (a *App) secureCookies() bool {
	base, err := url.Parse(strings.TrimSpace(a.config().PublicBaseURL))
	if err == nil && base.Hostname() != "" && base.User == nil {
		switch base.Scheme {
		case "https":
			return true
		case "http":
			// 明文部署必须显式打开 AllowInsecureHTTP；后台表单已经在
			// handleUpdateSystemSettings 里拦住了不带该开关的 http 地址。
			return false
		}
	}
	return !a.config().AllowInsecureHTTP
}

// secureCookieFor decides the Secure flag of the session cookie from the protocol
// this request actually arrived on. Judging by publicBaseUrl alone breaks IP
// access: a browser on http://IP:port refuses to store a Secure cookie, so login
// returns 200 and the page silently stays on the login form.
//
// A request counts as HTTPS when it terminated TLS here, or when a configured
// trusted reverse proxy (TrustedProxyCount > 0) reports X-Forwarded-Proto: https.
// The header is only honored behind a trusted proxy because a direct client could
// otherwise send it. The rightmost value is the one the nearest proxy appended.
func (a *App) secureCookieFor(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if a.config().TrustedProxyCount > 0 {
		values := strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")
		return strings.EqualFold(strings.TrimSpace(values[len(values)-1]), "https")
	}
	return false
}

func (a *App) issueSession(w http.ResponseWriter, r *http.Request, userID string) error {
	cookie, err := a.insertSession(r, a.db, userID)
	if err != nil {
		return err
	}
	http.SetCookie(w, cookie)
	return nil
}

// A trigger can silently skip an insert. Do not publish a cookie or
// challenge, or commit other login changes, without its backing row.
func verifyLoginInsert(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("login credential was not stored")
	}
	return nil
}

// Apply the settings limit to environment and legacy database values as
// well. Multiplying an unchecked hour count by time.Hour can wrap negative.
func sessionTTLHours(hours int) int {
	if hours <= 0 {
		return 24 * 7
	}
	return min(hours, 24*365)
}

// Transactional callers must publish the cookie only after commit.
func (a *App) insertSession(r *http.Request, db sqlExecer, userID string) (*http.Cookie, error) {
	token := randomToken()
	sessionID := newID("ses")
	created := a.now().UTC()
	expires := created.Add(time.Duration(sessionTTLHours(a.config().SessionTTLHours)) * time.Hour)
	// expires_at/created_at 存定宽 UTC：清理和过期判断都会把这些 TEXT 列按
	// 字典序比较，RFC3339Nano 裁掉尾部零后同秒小数位宽度不同，顺序会反转。
	if err := verifyLoginInsert(db.ExecContext(r.Context(), `INSERT INTO sessions(id,user_id,token_hash,expires_at,created_at) VALUES(?,?,?,?,?)`,
		sessionID, userID, hashToken(token), messageTimestamp(expires), messageTimestamp(created))); err != nil {
		return nil, err
	}
	return &http.Cookie{
		Name:     a.config().CookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(expires.Sub(created).Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.secureCookieFor(r),
	}, nil
}

// revokeUserSessionsTx deletes a user's sessions, optionally sparing one.
//
// keepTokenHash is the hash of the session that should survive — pass "" to end
// every session, which is what an administrator-driven reset does.
func revokeUserSessionsTx(ctx context.Context, tx *sql.Tx, userID, keepTokenHash string) error {
	_, _, err := deleteUserSessionRowsTx(ctx, tx, userID, keepTokenHash)
	return err
}

// Counts include expired rows still awaiting cleanup. Only publish after commit.
func deleteUserSessionRowsTx(ctx context.Context, tx *sql.Tx, userID, keepTokenHash string) (int64, int64, error) {
	// 待验证的 2FA 挑战是第三种登录凭据：只要持有 challengeToken + 验证码，
	// POST /api/auth/login 就不再校验密码。密码重置/修改必须把它一并清掉，
	// 否则攻击者能在「已封禁会话」之后拿旧挑战换一个新会话。
	cancelled, err := deleteLoginChallengesTx(ctx, tx, userID)
	if err != nil {
		return 0, 0, err
	}
	query := "DELETE FROM sessions WHERE user_id=?"
	args := []any{userID}
	if keepTokenHash != "" {
		query += " AND token_hash<>?"
		args = append(args, keepTokenHash)
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, 0, err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, 0, err
	}
	// A successful DELETE can still skip rows. Under the user's write lock,
	// only the initiating session (if requested) may remain, and no pending
	// challenge may mint a new login after the credential change.
	var remaining, kept int64
	var pending bool
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(CASE WHEN token_hash=? THEN 1 END),
  EXISTS(SELECT 1 FROM login_challenges WHERE user_id=?)
  FROM sessions WHERE user_id=?`, keepTokenHash, userID, userID).Scan(&remaining, &kept, &pending)
	if err != nil {
		return 0, 0, err
	}
	if pending || remaining != kept || kept != int64(boolInt(keepTokenHash != "")) {
		return 0, 0, errors.New("incomplete session revocation")
	}
	return deleted, cancelled, nil
}

// Also clear spent and expired rows awaiting cleanup, just like allOthers.
func deleteLoginChallengesTx(ctx context.Context, tx *sql.Tx, userID string) (int64, error) {
	result, err := tx.ExecContext(ctx, "DELETE FROM login_challenges WHERE user_id=?", userID)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// deleteUserTelegramBindingTx removes the user's Telegram delivery binding.
// The binding is a second login credential (Mini App initData can mint a
// session), so password change/reset/admin disable must cut it off as well.
func deleteUserTelegramBindingTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_notification_settings WHERE user_id=?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE user_id=?`, userID); err != nil {
		return err
	}
	var remaining bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM telegram_notification_settings WHERE user_id=?)
		OR EXISTS(SELECT 1 FROM telegram_notification_outbox WHERE user_id=?)`, userID, userID).Scan(&remaining); err != nil {
		return err
	}
	if remaining {
		return errors.New("incomplete Telegram binding revocation")
	}
	return nil
}

// Revoke OAuth bindings and pending link authorizations while holding the user
// lock, which also guards binding and link completion.
func deleteUserOAuthBindingsTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_identities WHERE user_id=?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_login_states WHERE user_id=?`, userID); err != nil {
		return err
	}
	var remaining bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM oauth_identities WHERE user_id=?)
		OR EXISTS(SELECT 1 FROM oauth_login_states WHERE user_id=?)`, userID, userID).Scan(&remaining); err != nil {
		return err
	}
	if remaining {
		return errors.New("incomplete OAuth binding revocation")
	}
	return nil
}

// containUserAfterAdminResetTx revokes the target's sessions, API tokens, and
// third-party login bindings.
//
// An administrator-driven password reset is a containment action. Tokens authenticate
// independently of sessions, so revoking only the sessions would leave an attacker with
// full API access past the very action taken to cut them off. Revoked records stay visible so
// the owner can identify integrations that need new tokens.
//
// A user changing their own password also loses every API token (see
// handleChangePassword in auth_handlers.go): a password change after a suspected
// compromise must cut off credentials that authenticate independently of the
// password. Do not remove that revocation.
func (a *App) containUserAfterAdminResetTx(ctx context.Context, tx *sql.Tx, userID, now string) error {
	if err := revokeUserSessionsTx(ctx, tx, userID, ""); err != nil {
		return err
	}
	if err := a.revokeUserAPITokensTx(ctx, tx, now, userID); err != nil {
		return err
	}
	// Linux.do 是独立于密码的第二条登录通道；不解除绑定，攻击者重置完密码
	// 还能用绑定的第三方身份直接登回来，2FA 被清掉后也不需要验证码。
	if err := deleteUserOAuthBindingsTx(ctx, tx, userID); err != nil {
		return err
	}
	return deleteUserTelegramBindingTx(ctx, tx, userID)
}

const (
	// sessionCleanupInterval is deliberately coarse: expired sessions are already
	// rejected by authenticateRequest, so removal is housekeeping rather than
	// enforcement.
	sessionCleanupInterval = time.Hour
	// sessionRetentionAfterExpiry keeps rows briefly past expiry so support can still
	// see that a session existed.
	sessionRetentionAfterExpiry = 7 * 24 * time.Hour
	// mailboxCreationEventRetention must exceed the rolling window the per-day
	// mailbox limit counts over, plus a wide margin.
	mailboxCreationEventRetention = 30 * 24 * time.Hour
	// sendQueueRetention bounds how long terminal queue rows persist. These rows hold
	// the full MIME body in mime_base64, so keeping them forever would retain the
	// text and attachments of every delivered message.
	sendQueueRetention = 30 * 24 * time.Hour
	// sendAuditRetention 与终态队列行一致：审计记录携带收件人、发件人和错误
	// 文本，不能比它描述的那次投递留存得更久。
	sendAuditRetention = 30 * 24 * time.Hour
	// failedSendPayloadRetention bounds how long a permanently failed queue row keeps
	// its MIME body. Retrying still needs the payload, so it is kept for a week and
	// then dropped; retry endpoints refuse rows without a payload instead of sending
	// an empty message.
	failedSendPayloadRetention = 7 * 24 * time.Hour
	// externalIMAPSyncRunRetention bounds the per-folder sync history. A healthy
	// account writes one row per folder per 5-minute cycle (~288 rows/day), and the
	// only reader (the account detail view) takes the newest 20.
	externalIMAPSyncRunRetention = 30 * 24 * time.Hour
	// 待重试的 UID 正常在几分钟内就被处理掉；只有文件夹被隐藏/删除或账号
	// 停用后才有孤儿行。留 30 天与同步历史一致，避免表无界增长。
	externalIMAPPendingRetention = 30 * 24 * time.Hour
)

// sessionCleanupWorker prunes rows that no code path removes.
//
// Every other growing table in this package already has a cleanup pass
// (login_rate_limit.go, status_webhook.go, telegram_notifications.go); these three
// were simply missed.
func (a *App) sessionCleanupWorker(ctx context.Context) {
	a.log.Info("session cleanup worker started")
	ticker := time.NewTicker(sessionCleanupInterval)
	defer ticker.Stop()
	for {
		a.cleanupExpiredRows(ctx)
		select {
		case <-ctx.Done():
			a.log.Info("session cleanup worker stopped")
			return
		case <-ticker.C:
		}
	}
}

// These UTC columns use RFC3339Nano with optional fractions. Bound the
// indexed scan by the whole second, then compare without the trailing Z so
// .1 sorts before .11 and an exact boundary is retained. Only pass static SQL.
func (a *App) pruneBeforeUTC(ctx context.Context, table, column string, cutoff time.Time) error {
	cutoff = cutoff.UTC()
	query := "DELETE FROM " + table + " WHERE " + column + "<=? AND REPLACE(" + column + ",'Z','')<?"
	_, err := a.db.ExecContext(ctx, query, cutoff.Format(time.RFC3339), strings.TrimSuffix(cutoff.Format(time.RFC3339Nano), "Z"))
	return err
}

func (a *App) cleanupExpiredRows(ctx context.Context) {
	now := a.now().UTC()
	sessionCutoff := messageTimestamp(now.Add(-sessionRetentionAfterExpiry))
	if _, err := a.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at<?`, sessionCutoff); err != nil {
		a.log.Warn("failed to prune expired sessions", "error", err)
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM login_challenges WHERE expires_at<?`, messageTimestamp(now)); err != nil {
		a.log.Warn("failed to prune expired login challenges", "error", err)
	}
	if err := a.pruneBeforeUTC(ctx, "mailbox_creation_events", "created_at", now.Add(-mailboxCreationEventRetention)); err != nil {
		a.log.Warn("failed to prune mailbox creation events", "error", err)
	}
	// Only terminal rows: queued and sending items are still the worker's business.
	queueCutoff := queueTimestamp(now.Add(-sendQueueRetention))
	if _, err := a.db.ExecContext(ctx, `DELETE FROM send_queue WHERE updated_at<? AND status IN ('delivered','failed','canceled')`, queueCutoff); err != nil {
		a.log.Warn("failed to prune terminal send queue rows", "error", err)
	}
	// 审计行含 recipients_json、mail_from 和错误文本；每封外发写 1–3 行，
	// 与终态队列行同口径保留 30 天，否则收件人地址会永久留存且无界增长。
	// Historical audit rows may omit trailing zeros even though new writes use queueTimestamp.
	if err := a.pruneBeforeUTC(ctx, "send_audit_events", "created_at", now.Add(-sendAuditRetention)); err != nil {
		a.log.Warn("failed to prune send audit events", "error", err)
	}
	if err := a.pruneBeforeUTC(ctx, "external_imap_sync_runs", "started_at", now.Add(-externalIMAPSyncRunRetention)); err != nil {
		a.log.Warn("failed to prune external imap sync runs", "error", err)
	}
	if err := a.pruneBeforeUTC(ctx, "external_imap_pending_fetches", "updated_at", now.Add(-externalIMAPPendingRetention)); err != nil {
		a.log.Warn("failed to prune external imap pending fetches", "error", err)
	}
	// 永久失败的行留着是为了「重试」，但整封 base64（含附件）没必要留 30 天：
	// 一周后清报文，重试入口会明确报「报文已清理，请重新发送」，claim 路径也有
	// 空报文守卫，不会发空信。
	a.pruneBackupHistory(ctx, now.Add(-backupHistoryRetention))
	failedPayloadCutoff := queueTimestamp(now.Add(-failedSendPayloadRetention))
	if _, err := a.db.ExecContext(ctx, `UPDATE send_queue SET mime_base64='' WHERE status='failed' AND updated_at<? AND mime_base64<>''`, failedPayloadCutoff); err != nil {
		a.log.Warn("failed to prune failed send payloads", "error", err)
	}
}

type sessionView struct {
	ID        string    `json:"id"`
	Current   bool      `json:"current"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type lockedSession struct {
	tokenHash string
	expiresAt time.Time
}

// SQLite can read the active account and its session in one snapshot.
// On row-locking databases keep the user-before-session lock order used
// by password changes and revocation. Only reauthentication needs the hash.
func (a *App) requireSessionActorTx(w http.ResponseWriter, r *http.Request, tx *sql.Tx, userID, verifiedHash string) (string, lockedSession, bool) {
	columns := "u.role,''"
	if verifiedHash != "" {
		columns = "u.role,u.password_hash"
	}
	var role, hash string
	var session lockedSession
	var err error
	if a.config().DBDriver == databaseDriverSQLite {
		cookie, cookieErr := a.sessionCookieValue(r)
		if cookieErr != nil {
			respondExpiredSession(w)
			return "", lockedSession{}, false
		}
		session.tokenHash = hashToken(cookie.Value)
		var raw string
		err = tx.QueryRowContext(r.Context(), "SELECT "+columns+`,s.expires_at FROM users u JOIN sessions s ON s.user_id=u.id
   WHERE u.id=? AND u.disabled=0 AND s.token_hash=?`, userID, session.tokenHash).Scan(&role, &hash, &raw)
		session.expiresAt = parseTime(raw)
		if err == nil && !session.expiresAt.After(a.now()) {
			err = errAuthenticationFailed
		}
	} else {
		err = tx.QueryRowContext(r.Context(), "SELECT "+columns+" FROM users u WHERE u.id=? AND u.disabled=0"+a.permissionGroupWriteLock(), userID).Scan(&role, &hash)
		if err == nil {
			session, err = a.lockSessionTx(r, tx, userID)
		}
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errAuthenticationFailed) {
		respondExpiredSession(w)
		return "", lockedSession{}, false
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to verify session")
		return "", lockedSession{}, false
	}
	if verifiedHash != "" && hash != verifiedHash {
		respondError(w, http.StatusConflict, "account changed concurrently, refresh and try again")
		return "", lockedSession{}, false
	}
	return role, session, true
}

// Call after locking the user row. Keep the initiating session locked until
// commit so a concurrent logout or revocation cannot race the credential write.
func (a *App) lockSessionTx(r *http.Request, tx *sql.Tx, userID string) (lockedSession, error) {
	cookie, err := a.sessionCookieValue(r)
	var expires, tokenHash string
	if err == nil {
		query := "SELECT expires_at FROM sessions WHERE user_id=? AND token_hash=?"
		switch a.config().DBDriver {
		case databaseDriverMySQL, databaseDriverPostgres:
			query += " FOR UPDATE"
		}
		tokenHash = hashToken(cookie.Value)
		err = tx.QueryRowContext(r.Context(), query, userID, tokenHash).Scan(&expires)
	}
	expiry := parseTime(expires)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !expiry.After(a.now()) {
		return lockedSession{}, errAuthenticationFailed
	}
	return lockedSession{tokenHash: tokenHash, expiresAt: expiry}, err
}

// Callers defer rollback. The row lock prevents revocation but does not
// stop time while credential changes or cleanup wait for other rows.
func (a *App) commitSessionWrite(w http.ResponseWriter, tx *sql.Tx, session lockedSession, failure string) bool {
	if !session.expiresAt.After(a.now()) {
		respondExpiredSession(w)
		return false
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, failure)
		return false
	}
	return true
}

func respondExpiredSession(w http.ResponseWriter) {
	w.Header().Set("X-BlueMail-Session", "expired")
	respondError(w, http.StatusUnauthorized, "authentication required")
}

func (a *App) requireLockedSessionTx(w http.ResponseWriter, r *http.Request, tx *sql.Tx, userID string) (lockedSession, bool) {
	session, err := a.lockSessionTx(r, tx, userID)
	if errors.Is(err, errAuthenticationFailed) {
		respondExpiredSession(w)
		return lockedSession{}, false
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to verify session")
		return lockedSession{}, false
	}
	return session, true
}

// Account inventory filters use [from, before) so adjacent ranges never
// double count an instant. Unknown legacy dates cannot match a bounded range.
type accountTimeRange struct{ from, before time.Time }

func parseAccountTimeRange(q url.Values, fromKey, beforeKey string) (accountTimeRange, error) {
	var bounds accountTimeRange
	for _, field := range []struct {
		key string
		dst *time.Time
	}{{fromKey, &bounds.from}, {beforeKey, &bounds.before}} {
		if !q.Has(field.key) {
			continue
		}
		stamp, err := time.Parse(time.RFC3339Nano, q.Get(field.key))
		if err != nil || stamp.IsZero() || len(q[field.key]) != 1 {
			return bounds, errors.New(field.key + " must be a single RFC3339 timestamp")
		}
		*field.dst = stamp
	}
	if !bounds.from.IsZero() && !bounds.before.IsZero() && !bounds.from.Before(bounds.before) {
		return bounds, errors.New(fromKey + " must be earlier than " + beforeKey)
	}
	return bounds, nil
}

func (bounds accountTimeRange) contains(stamp time.Time) bool {
	if stamp.IsZero() {
		return bounds.from.IsZero() && bounds.before.IsZero()
	}
	return (bounds.from.IsZero() || !stamp.Before(bounds.from)) && (bounds.before.IsZero() || stamp.Before(bounds.before))
}

type sessionSummary struct {
	OtherSessions          int       `json:"otherSessions"`
	ActiveSessions         int       `json:"activeSessions"`
	PendingChallenges      int       `json:"pendingChallenges"`
	CurrentExpiresAt       time.Time `json:"currentExpiresAt,omitzero"`
	LatestChallengeAt      time.Time `json:"latestChallengeAt,omitzero"`
	NextChallengeExpiresAt time.Time `json:"nextChallengeExpiresAt,omitzero"`
}

type sessionListFilter struct {
	limit, offset              int
	othersOnly, includeSummary bool
	created, expires           accountTimeRange
	sortBy, sortOrder          string
}

func parseSessionListFilter(r *http.Request) (sessionListFilter, error) {
	var f sessionListFilter
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return f, errors.New("invalid session list query")
	}
	for _, name := range []string{"limit", "offset", "othersOnly", "includeSummary", "sortBy", "sortOrder"} {
		if len(q[name]) > 1 {
			return f, errors.New("invalid session list query")
		}
	}
	f.sortBy = q.Get("sortBy")
	if f.sortBy != "" && f.sortBy != "createdAt" && f.sortBy != "expiresAt" {
		return f, errors.New("sortBy must be createdAt or expiresAt")
	}
	f.sortOrder = strings.ToLower(q.Get("sortOrder"))
	if f.sortOrder != "" && f.sortOrder != "asc" && f.sortOrder != "desc" {
		return f, errors.New("sortOrder must be asc or desc")
	}
	f.created, err = parseAccountTimeRange(q, "createdFrom", "createdBefore")
	if err != nil {
		return f, err
	}
	f.expires, err = parseAccountTimeRange(q, "expiresFrom", "expiresBefore")
	if err != nil {
		return f, err
	}
	// Omitted limit preserves the full list. Explicit pages fit a single
	// selected-session revocation request.
	if q.Has("limit") {
		f.limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || f.limit < 1 || f.limit > 100 {
			return f, errors.New("limit must be between 1 and 100")
		}
	}
	if q.Has("offset") {
		f.offset, err = strconv.Atoi(q.Get("offset"))
		if err != nil || f.offset < 0 {
			return f, errors.New("offset must be a non-negative integer")
		}
	}
	for _, flag := range []struct {
		name string
		dst  *bool
	}{{"othersOnly", &f.othersOnly}, {"includeSummary", &f.includeSummary}} {
		if q.Has(flag.name) {
			value := q.Get(flag.name)
			if value != "true" && value != "false" {
				return f, errors.New(flag.name + " must be true or false")
			}
			*flag.dst = value == "true"
		}
	}
	return f, nil
}

func (a *App) handleListSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cookie, err := a.sessionCookieValue(r)
	if err != nil {
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	filter, err := parseSessionListFilter(r)
	if err != nil {
		badRequest(w, err)
		return
	}
	userID := currentUser(r).ID
	query := `SELECT id,created_at,expires_at,CASE WHEN token_hash=? THEN 1 ELSE 0 END AS kind
  FROM sessions WHERE user_id=?`
	args := []any{hashToken(cookie.Value), userID}
	var summary sessionSummary
	if filter.includeSummary {
		// One statement snapshot so a login changing from challenge to session
		// cannot be counted twice. Kind 2 never enters the session page.
		query += ` UNION ALL SELECT '',created_at,expires_at,2 FROM login_challenges WHERE user_id=? AND attempts<?`
		args = append(args, userID, loginChallengeMaxAttempts)
	} else {
		query += " ORDER BY created_at DESC,id DESC"
	}
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list sessions")
		return
	}
	defer rows.Close()
	now := a.now()
	// Pin the current session in either direction. Legacy timestamps may
	// have offsets or trimmed fractions, so compare instants and break ties by ID.
	compare := func(a, b sessionView) int {
		if a.Current != b.Current {
			if a.Current {
				return -1
			}
			return 1
		}
		left, right := a.CreatedAt, b.CreatedAt
		if filter.sortBy == "expiresAt" {
			left, right = a.ExpiresAt, b.ExpiresAt
		}
		c := left.Compare(right)
		if c == 0 {
			c = strings.Compare(a.ID, b.ID)
		}
		if filter.sortOrder == "asc" {
			return c
		}
		return -c
	}
	// The index usually yields newest first, but legacy rows can still
	// displace any candidate. Count every active login and periodically
	// narrow the sort to the requested prefix. Never preallocate from offset.
	keep := math.MaxInt
	if filter.limit > 0 && filter.offset <= math.MaxInt-filter.limit {
		keep = filter.offset + filter.limit
	}
	items := []sessionView{}
	total := 0
	foundCurrent := false
	var id, created, raw string
	var kind int
	for rows.Next() {
		if err := rows.Scan(&id, &created, &raw, &kind); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to list sessions")
			return
		}
		expires := parseTime(raw)
		if !expires.After(now) {
			continue
		}
		if kind == 2 {
			summary.PendingChallenges++
			if createdAt := parseTime(created); createdAt.After(summary.LatestChallengeAt) {
				summary.LatestChallengeAt = createdAt
			}
			if summary.NextChallengeExpiresAt.IsZero() || expires.Before(summary.NextChallengeExpiresAt) {
				summary.NextChallengeExpiresAt = expires
			}
			continue
		}
		summary.ActiveSessions++
		if kind == 1 {
			foundCurrent = true
			summary.CurrentExpiresAt = expires
			if filter.othersOnly {
				continue
			}
		} else {
			// The all-others action applies across pages and time filters.
			summary.OtherSessions++
		}
		if !filter.expires.contains(expires) {
			continue
		}
		createdAt := parseTime(created)
		if !filter.created.contains(createdAt) {
			continue
		}
		total++
		item := sessionView{ID: id, Current: kind == 1, CreatedAt: createdAt, ExpiresAt: expires}
		// After the first sort, the prefix already has keep rows at least
		// as good as its last row, even while new contenders accumulate.
		if len(items) >= keep && compare(item, items[keep-1]) >= 0 {
			continue
		}
		items = append(items, item)
		if len(items) == keep || len(items)/2 >= keep {
			slices.SortFunc(items, compare)
			items = items[:keep]
		}
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list sessions")
		return
	}
	if !foundCurrent {
		w.Header().Set("X-BlueMail-Session", "expired")
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	slices.SortFunc(items, compare)
	items = items[min(filter.offset, len(items)):]
	hasMore := filter.limit > 0 && total-filter.offset > filter.limit
	if hasMore {
		items = items[:filter.limit]
	}
	out := map[string]any{"items": items, "total": total, "hasMore": hasMore, "otherSessionCount": summary.OtherSessions}
	if filter.includeSummary {
		out["summary"] = summary
	}
	respondJSON(w, http.StatusOK, out)
}

func (a *App) handleRevokeSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		SessionID       json.RawMessage `json:"sessionId"`
		SessionIDs      json.RawMessage `json:"sessionIds"`
		ChallengesOnly  bool            `json:"challengesOnly"`
		AllOthers       bool            `json:"allOthers"`
		CurrentPassword string          `json:"currentPassword"`
		TwoFactorCode   string          `json:"twoFactorCode"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	var ids []string
	// A mixed selection must never expand a targeted request to all sessions.
	if req.ChallengesOnly {
		if req.SessionID != nil || req.SessionIDs != nil || req.AllOthers {
			respondError(w, http.StatusBadRequest, "取消待验证登录时不能同时选择会话")
			return
		}
	} else if req.SessionIDs != nil {
		if req.AllOthers || req.SessionID != nil || json.Unmarshal(req.SessionIDs, &ids) != nil || len(ids) == 0 || len(ids) > 100 {
			respondError(w, http.StatusBadRequest, "请单独选择 1 到 100 个其他会话")
			return
		}
	} else if (req.SessionID != nil) == req.AllOthers {
		respondError(w, http.StatusBadRequest, "请选择要退出的会话、退出所有其他会话或取消待验证登录")
		return
	} else if !req.AllOthers {
		var id string
		if json.Unmarshal(req.SessionID, &id) != nil {
			respondError(w, http.StatusBadRequest, "请选择有效的会话")
			return
		}
		ids = []string{strings.TrimSpace(id)}
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || len(id) > 64 || strings.TrimSpace(id) != id || strings.ContainsRune(id, 0) || seen[id] {
			respondError(w, http.StatusBadRequest, "请选择有效且不重复的会话")
			return
		}
		seen[id] = true
	}
	user := currentUser(r)
	cookie, err := a.sessionCookieValue(r)
	if err != nil {
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	keep := hashToken(cookie.Value)
	var deleted, cancelled int64
	write := func(tx *sql.Tx) bool {
		if req.ChallengesOnly {
			cancelled, err = deleteLoginChallengesTx(r.Context(), tx, user.ID)
			if err != nil {
				respondError(w, http.StatusInternalServerError, "failed to cancel pending logins")
				return false
			}
			return true
		}
		if req.AllOthers {
			// Also cancel pending logins that have already passed the first factor.
			deleted, cancelled, err = deleteUserSessionRowsTx(r.Context(), tx, user.ID, keep)
			if err != nil {
				respondError(w, http.StatusInternalServerError, "failed to revoke sessions")
				return false
			}
			return true
		}
		args := []any{user.ID, keep}
		for _, id := range ids {
			args = append(args, id)
		}
		params := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		result, err := tx.ExecContext(r.Context(), "DELETE FROM sessions WHERE user_id=? AND token_hash<>? AND id IN ("+params+")", args...)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to revoke session")
			return false
		}
		n, err := result.RowsAffected()
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to revoke session")
			return false
		}
		// Missing, foreign and current sessions all fail identically. Returning
		// false rolls back both the valid subset and any consumed TOTP.
		if n != int64(len(ids)) {
			respondError(w, http.StatusNotFound, "找不到可撤销的其他会话")
			return false
		}
		deleted = n
		return true
	}
	if a.writeWithSessionReauth(w, r, user, req.CurrentPassword, req.TwoFactorCode, nil, write) {
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "deletedSessions": deleted, "deletedChallenges": cancelled})
	}
}
