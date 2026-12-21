package app

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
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
	token := randomToken()
	sessionID := newID("ses")
	expires := a.now().UTC().Add(time.Duration(a.config().SessionTTLHours) * time.Hour)
	// expires_at/created_at 存定宽 UTC：清理和过期判断都会把这些 TEXT 列按
	// 字典序比较，RFC3339Nano 裁掉尾部零后同秒小数位宽度不同，顺序会反转。
	if _, err := a.db.ExecContext(r.Context(), `INSERT INTO sessions(id,user_id,token_hash,expires_at,created_at) VALUES(?,?,?,?,?)`,
		sessionID, userID, hashToken(token), messageTimestamp(expires), messageTimestamp(a.now().UTC())); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     a.config().CookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(time.Until(expires).Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.secureCookieFor(r),
	})
	return nil
}

// revokeUserSessionsTx deletes a user's sessions, optionally sparing one.
//
// keepTokenHash is the hash of the session that should survive — pass "" to end
// every session, which is what an administrator-driven reset does.
func revokeUserSessionsTx(ctx context.Context, tx *sql.Tx, userID, keepTokenHash string) error {
	// 待验证的 2FA 挑战是第三种登录凭据：只要持有 challengeToken + 验证码，
	// POST /api/auth/login 就不再校验密码。密码重置/修改必须把它一并清掉，
	// 否则攻击者能在「已封禁会话」之后拿旧挑战换一个新会话。
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_challenges WHERE user_id=?`, userID); err != nil {
		return err
	}
	if keepTokenHash == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=?`, userID)
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=? AND token_hash<>?`, userID, keepTokenHash)
	return err
}

// deleteUserTelegramBindingTx removes the user's Telegram delivery binding.
// The binding is a second login credential (Mini App initData can mint a
// session), so password change/reset/admin disable must cut it off as well.
func deleteUserTelegramBindingTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_notification_settings WHERE user_id=?`, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE user_id=?`, userID)
	return err
}

// containUserAfterAdminResetTx ends every way the target user is currently
// authenticated: sessions and API tokens.
//
// An administrator-driven password reset is a containment action. Tokens authenticate
// independently of sessions, so revoking only the sessions would leave an attacker with
// full API access past the very action taken to cut them off. Tokens are disabled
// rather than deleted so the owner can see what was stopped and re-enable it.
//
// A user changing their own password also loses every API token (see
// handleChangePassword in auth_handlers.go): a password change after a suspected
// compromise must cut off credentials that authenticate independently of the
// password. Do not remove that revocation.
func (a *App) containUserAfterAdminResetTx(ctx context.Context, tx *sql.Tx, userID, now string) error {
	if err := revokeUserSessionsTx(ctx, tx, userID, ""); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET disabled=1, token_hash='revoked:'||id, updated_at=? WHERE user_id=? AND token_hash NOT LIKE 'revoked:%'`, now, userID); err != nil {
		return err
	}
	// Linux.do 是独立于密码的第二条登录通道；不解除绑定，攻击者重置完密码
	// 还能用绑定的第三方身份直接登回来，2FA 被清掉后也不需要验证码。
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_identities WHERE user_id=?`, userID); err != nil {
		return err
	}
	if err := deleteUserTelegramBindingTx(ctx, tx, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM oauth_login_states WHERE user_id=?`, userID)
	return err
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

func (a *App) cleanupExpiredRows(ctx context.Context) {
	now := a.now().UTC()
	sessionCutoff := messageTimestamp(now.Add(-sessionRetentionAfterExpiry))
	if _, err := a.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at<?`, sessionCutoff); err != nil {
		a.log.Warn("failed to prune expired sessions", "error", err)
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM login_challenges WHERE expires_at<?`, messageTimestamp(now)); err != nil {
		a.log.Warn("failed to prune expired login challenges", "error", err)
	}
	eventCutoff := now.Add(-mailboxCreationEventRetention).Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `DELETE FROM mailbox_creation_events WHERE created_at<?`, eventCutoff); err != nil {
		a.log.Warn("failed to prune mailbox creation events", "error", err)
	}
	// Only terminal rows: queued and sending items are still the worker's business.
	queueCutoff := queueTimestamp(now.Add(-sendQueueRetention))
	if _, err := a.db.ExecContext(ctx, `DELETE FROM send_queue WHERE updated_at<? AND status IN ('delivered','failed','canceled')`, queueCutoff); err != nil {
		a.log.Warn("failed to prune terminal send queue rows", "error", err)
	}
	// 审计行含 recipients_json、mail_from 和错误文本；每封外发写 1–3 行，
	// 与终态队列行同口径保留 30 天，否则收件人地址会永久留存且无界增长。
	auditCutoff := now.Add(-sendAuditRetention).Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `DELETE FROM send_audit_events WHERE created_at<?`, auditCutoff); err != nil {
		a.log.Warn("failed to prune send audit events", "error", err)
	}
	runCutoff := now.Add(-externalIMAPSyncRunRetention).Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_sync_runs WHERE started_at<?`, runCutoff); err != nil {
		a.log.Warn("failed to prune external imap sync runs", "error", err)
	}
	pendingCutoff := now.Add(-externalIMAPPendingRetention).Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_pending_fetches WHERE updated_at<?`, pendingCutoff); err != nil {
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
