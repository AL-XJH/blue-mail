package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var dummyLoginPasswordHash = func() []byte {
	hash, err := bcrypt.GenerateFromPassword([]byte(randomToken()), bcrypt.DefaultCost)
	if err != nil {
		panic(err)
	}
	return hash
}()

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email          string `json:"email"`
		Password       string `json:"password"`
		TurnstileToken string `json:"turnstileToken"`
		ChallengeToken string `json:"challengeToken"`
		TwoFactorCode  string `json:"twoFactorCode"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	clientIP := r.RemoteAddr
	if strings.TrimSpace(req.ChallengeToken) != "" {
		if retryAfter, err := a.checkLoginRateLimit(r.Context(), "", clientIP); err != nil {
			a.log.Warn("failed to check authentication rate limit", "stage", "totp", "error", err)
			respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
			return
		} else if retryAfter > 0 {
			a.auditLoginAttempt("totp", "rate_limited", "", clientIP)
			respondLoginRateLimited(w, retryAfter)
			return
		}
		challenge, err := a.loginChallengeByToken(r.Context(), req.ChallengeToken)
		if err != nil {
			if !errors.Is(err, errLoginChallengeInvalid) {
				a.log.Warn("failed to load login challenge", "stage", "totp", "error", err)
				respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
				return
			}
			retryAfter, recordErr := a.recordRejectedLogin(r, "")
			if recordErr != nil {
				a.log.Warn("failed to record authentication failure", "stage", "totp", "error", recordErr)
				respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
				return
			}
			a.auditLoginAttempt("totp", "failed", "", clientIP)
			if retryAfter > 0 {
				respondLoginRateLimited(w, retryAfter)
				return
			}
			respondError(w, http.StatusUnauthorized, "验证已过期，请重新登录")
			return
		}
		user, secret, stored, err := a.loadUserAuthForChallenge(r.Context(), challenge.UserID)
		// A failed account lookup or seed decryption is retryable. Preserve
		// the challenge and do not charge the user's failure budget.
		if err != nil && !errors.Is(err, errNotFound) || err == nil && !user.Disabled && user.TwoFactorEnabled && strings.TrimSpace(secret) == "" {
			a.log.Warn("failed to load two-factor configuration", "error", err)
			respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
			return
		}
		if err != nil || user.Disabled || !user.TwoFactorEnabled {
			a.deleteLoginChallenge(r.Context(), challenge.ID)
			account := ""
			if user != nil {
				account = user.Email
			}
			retryAfter, recordErr := a.recordRejectedLogin(r, account)
			if recordErr != nil {
				a.log.Warn("failed to record authentication failure", "stage", "totp", "error", recordErr)
				respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
				return
			}
			a.auditLoginAttempt("totp", "failed", account, clientIP)
			if retryAfter > 0 {
				respondLoginRateLimited(w, retryAfter)
				return
			}
			respondError(w, http.StatusUnauthorized, "验证已过期，请重新登录")
			return
		}
		if retryAfter, err := a.checkLoginRateLimit(r.Context(), user.Email, clientIP); err != nil {
			a.log.Warn("failed to check authentication rate limit", "stage", "totp", "error", err)
			respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
			return
		} else if retryAfter > 0 {
			a.auditLoginAttempt("totp", "rate_limited", user.Email, clientIP)
			respondLoginRateLimited(w, retryAfter)
			return
		}
		cookie, totpErr := a.completeLoginChallenge(r, challenge, user, secret, stored, req.TwoFactorCode, nil)
		if errors.Is(totpErr, errLoginChallengeInvalid) {
			respondError(w, http.StatusUnauthorized, "验证已过期，请重新登录")
			return
		}
		if totpErr != nil {
			a.log.Warn("failed to verify two-factor code", "stage", "totp", "error", totpErr)
			respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
			return
		}
		if cookie == nil {
			a.recordChallengeFailure(w, r, "totp", user.Email, challenge.ID)
			return
		}
		http.SetCookie(w, cookie)
		if err := a.clearSuccessfulLoginFailures(r.Context(), user.Email, clientIP); err != nil {
			a.log.Warn("failed to clear authentication failures", "stage", "totp", "error", err)
		}
		a.auditLoginAttempt("totp", "success", user.Email, clientIP)
		a.auditAdminLogin(r, user, "password_totp")
		respondJSON(w, http.StatusOK, map[string]any{"user": user})
		return
	}
	email := normalizeEmail(req.Email)
	if retryAfter, err := a.checkLoginRateLimit(r.Context(), email, clientIP); err != nil {
		a.log.Warn("failed to check authentication rate limit", "stage", "password", "error", err)
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	} else if retryAfter > 0 {
		a.auditLoginAttempt("password", "rate_limited", email, clientIP)
		respondLoginRateLimited(w, retryAfter)
		return
	}
	verified := a.config()
	if err := a.verifyTurnstileWithConfig(r.Context(), verified, req.TurnstileToken, r.RemoteAddr); err != nil {
		outcome := "failed"
		if errors.Is(err, errTurnstileUnavailable) {
			outcome = "unavailable"
		}
		a.auditLoginAttempt("turnstile", outcome, email, clientIP)
		respondTurnstileError(w, err)
		return
	}
	user, passwordHash, err := a.loadLoginUserByEmail(r.Context(), email)
	if err != nil && !errors.Is(err, errNotFound) {
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	validUser := err == nil && user != nil && !user.Disabled
	hash := dummyLoginPasswordHash
	if err == nil && user != nil {
		hash = []byte(passwordHash)
	}
	passwordValid := bcrypt.CompareHashAndPassword(hash, []byte(req.Password)) == nil
	if !validUser || !passwordValid {
		retryAfter, recordErr := a.recordRejectedLogin(r, email)
		if recordErr != nil {
			a.log.Warn("failed to record authentication failure", "stage", "password", "error", recordErr)
			respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
			return
		}
		a.auditLoginAttempt("password", "failed", email, clientIP)
		if retryAfter > 0 {
			respondLoginRateLimited(w, retryAfter)
			return
		}
		respondError(w, http.StatusUnauthorized, "邮箱或密码错误")
		return
	}
	cookie, challengeToken, err := a.finishFirstFactor(r, user, passwordHash, nil, func() error {
		if !turnstilePolicySatisfied(verified, a.config()) {
			return errTurnstileRequired
		}
		return nil
	})
	if errors.Is(err, errTurnstileRequired) {
		respondTurnstileError(w, err)
		return
	}
	if errors.Is(err, errAuthenticationFailed) {
		respondError(w, http.StatusUnauthorized, "邮箱或密码错误")
		return
	}
	if err != nil {
		a.log.Error("failed to finish password login", "error", err)
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	if challengeToken != "" {
		a.auditPasswordStageSuccess(user.Email, clientIP, true)
		respondJSON(w, http.StatusOK, map[string]any{"twoFactorRequired": true, "challengeToken": challengeToken})
		return
	}
	http.SetCookie(w, cookie)
	if err := a.clearSuccessfulLoginFailures(r.Context(), user.Email, clientIP); err != nil {
		a.log.Warn("failed to clear authentication failures", "stage", "password", "error", err)
	}
	a.auditPasswordStageSuccess(user.Email, clientIP, false)
	a.auditAdminLogin(r, user, "password")
	respondJSON(w, http.StatusOK, map[string]any{"user": user})
}

// Password hashing and OAuth exchange happen outside the transaction. Recheck
// the verified credential under the same user lock used by account resets so
// neither a session nor a challenge can be issued after revocation.
func (a *App) finishFirstFactor(r *http.Request, user *User, verifiedHash string, profile *linuxDoProfile, checkPolicy func() error) (*http.Cookie, string, error) {
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	lock := ""
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		lock = " FOR UPDATE"
	}
	var hash, stored string
	var enabled int
	var fresh *User
	const account = " FROM users u WHERE u.id=? AND u.email=? AND u.disabled=0"
	// Only a completed password login returns a user. Read the response and
	// counters at the credential recheck, after the slow password comparison.
	if profile == nil && !user.TwoFactorEnabled {
		row := tx.QueryRowContext(ctx, "SELECT "+authUserColumns+",u.password_hash"+account+lock, user.ID, user.Email)
		fresh, err = scanAuthUser(row, &hash)
		if err == nil {
			enabled = boolInt(fresh.TwoFactorEnabled)
		}
	} else {
		err = tx.QueryRowContext(ctx, "SELECT u.password_hash,u.two_factor_enabled,u.two_factor_secret"+account+lock, user.ID, user.Email).Scan(&hash, &enabled, &stored)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", errAuthenticationFailed
	}
	if err != nil {
		return nil, "", err
	}
	if intBool(enabled) != user.TwoFactorEnabled {
		return nil, "", errAuthenticationFailed
	}
	if profile == nil {
		if verifiedHash == "" || hash != verifiedHash {
			return nil, "", errAuthenticationFailed
		}
	} else {
		var bound int
		err = tx.QueryRowContext(ctx, "SELECT 1 FROM oauth_identities WHERE provider=? AND subject=? AND user_id=?"+lock, linuxDoProvider, profile.Subject, user.ID).Scan(&bound)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", errAuthenticationFailed
		}
		if err != nil {
			return nil, "", err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE oauth_identities SET username=?,updated_at=? WHERE provider=? AND subject=? AND user_id=?", profile.Username, a.now().UTC().Format(time.RFC3339Nano), linuxDoProvider, profile.Subject, user.ID); err != nil {
			return nil, "", err
		}
	}
	var cookie *http.Cookie
	var challenge string
	if user.TwoFactorEnabled {
		secret, secretErr := a.decryptTOTPSecret(stored)
		if secretErr != nil || strings.TrimSpace(secret) == "" {
			return nil, "", errors.New("two-factor secret unavailable")
		}
		challenge, err = a.insertLoginChallenge(ctx, tx, user.ID)
	} else {
		if fresh != nil {
			if err := a.attachUserGrants(ctx, tx, fresh); err != nil {
				return nil, "", err
			}
		}
		cookie, err = a.insertSession(r, tx, user.ID)
	}
	if err != nil {
		return nil, "", err
	}
	// Session and challenge inserts may themselves block. Check the policy
	// which authorized this first factor after the last database write.
	if err := checkPolicy(); err != nil {
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	if fresh != nil {
		*user = *fresh
	}
	return cookie, challenge, nil
}

// A nil cookie with no error means the code did not match or was already used.
// Consume the step, challenge and session in one transaction so a failed write
// leaves the challenge usable and a concurrent revocation cannot issue a cookie.
func (a *App) completeLoginChallenge(r *http.Request, challenge *loginChallenge, user *User, secret, stored, code string, linuxDoClient *Config) (*http.Cookie, error) {
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ok, err := a.consumeTOTPIn(ctx, tx, challenge.UserID, secret, code)
	if err != nil || !ok {
		return nil, err
	}
	// The counter update holds the user row until commit. Compare the exact
	// stored seed, including the nonce of encrypted configurations.
	var current string
	fresh, err := scanAuthUser(tx.QueryRowContext(ctx, "SELECT "+authUserColumns+",u.two_factor_secret FROM users u WHERE u.id=? AND u.disabled=0 AND u.two_factor_enabled=1", challenge.UserID), &current)
	if errors.Is(err, sql.ErrNoRows) || err == nil && current != stored {
		return nil, errLoginChallengeInvalid
	}
	if err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM login_challenges WHERE id=? AND user_id=? AND attempts<?", challenge.ID, challenge.UserID, loginChallengeMaxAttempts)
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 || !challenge.ExpiresAt.After(a.now()) {
		return nil, errLoginChallengeInvalid
	}
	// Return the account and grants from the transaction that issues the session.
	if err := a.attachUserGrants(ctx, tx, fresh); err != nil {
		return nil, err
	}
	cookie, err := a.insertSession(r, tx, challenge.UserID)
	if err != nil {
		return nil, err
	}
	// A blocked session insert must not extend the challenge lifetime or
	// authorize an in-flight Linux.do login after its client was replaced.
	if !challenge.ExpiresAt.After(a.now()) || linuxDoClient != nil && !sameLinuxDoClient(linuxDoClient, a.config()) {
		return nil, errLoginChallengeInvalid
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	*user = *fresh
	return cookie, nil
}

func (a *App) loadLoginUserByEmail(ctx context.Context, email string) (*User, string, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,email,password_hash,disabled,two_factor_enabled FROM users WHERE email=?`, email)
	var user User
	var passwordHash string
	var disabled, twoFactorEnabled int
	if err := row.Scan(&user.ID, &user.Email, &passwordHash, &disabled, &twoFactorEnabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", errNotFound
		}
		return nil, "", err
	}
	user.Disabled = intBool(disabled)
	user.TwoFactorEnabled = intBool(twoFactorEnabled)
	return &user, passwordHash, nil
}

// The verification request must use the same configuration snapshot checked
// here. Never call the provider again while holding the registration transaction.
func checkRegistrationPolicy(w http.ResponseWriter, verified, current *Config, localPart string) bool {
	if localPart != "" && slices.Contains(parseReservedPrefixes(current.ReservedMailboxPrefixes), localPart) {
		respondError(w, http.StatusForbidden, "该前缀已被保留，请使用其他前缀")
		return false
	}
	if !turnstilePolicySatisfied(verified, current) {
		respondError(w, http.StatusConflict, "注册验证配置已变更，请刷新后重试")
		return false
	}
	return true
}

func (a *App) handleRegister(w http.ResponseWriter, r *http.Request) {
	cfg := a.config()
	if !cfg.OpenRegistration && !cfg.InviteRegistrationEnabled {
		respondError(w, http.StatusForbidden, "当前未开放注册")
		return
	}
	var req struct {
		Email          string `json:"email"`
		DisplayName    string `json:"displayName"`
		Password       string `json:"password"`
		TurnstileToken string `json:"turnstileToken"`
		DomainID       string `json:"domainId"`
		LocalPart      string `json:"localPart"`
		InviteCode     string `json:"inviteCode"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	// 注册的 409 会暴露账号是否存在：按 IP 复用登录限速计数，防止批量探测。
	if retryAfter, err := a.checkLoginRateLimit(r.Context(), "", r.RemoteAddr); err != nil {
		a.log.Warn("failed to check registration rate limit", "error", err)
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	} else if retryAfter > 0 {
		respondLoginRateLimited(w, retryAfter)
		return
	}
	if err := a.verifyTurnstileWithConfig(r.Context(), cfg, req.TurnstileToken, r.RemoteAddr); err != nil {
		respondTurnstileError(w, err)
		return
	}
	if !cfg.OpenRegistration {
		if err := a.validateRegistrationInvite(r.Context(), req.InviteCode); err != nil {
			if errors.Is(err, errRegistrationInviteInvalid) {
				// 邀请码失败必须计入 IP 维度限流，否则只查不记，短码可在线枚举。
				retryAfter, recordErr := a.recordRejectedLogin(r, "")
				if recordErr != nil {
					a.log.Warn("failed to record registration invite failure", "error", recordErr)
					respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
					return
				}
				if retryAfter > 0 {
					respondLoginRateLimited(w, retryAfter)
					return
				}
				respondError(w, http.StatusForbidden, "邀请码无效或可用次数已耗尽")
			} else {
				respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
			}
			return
		}
	}
	email, emailErr := normalizeEmailStrict(req.Email)
	if emailErr != nil || email == "" || !strings.Contains(email, "@") {
		badRequest(w, errors.New("邮箱地址无效"))
		return
	}
	if err := validatePasswordForAccount(req.Password, email); err != nil {
		badRequest(w, err)
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = strings.Split(email, "@")[0]
	}
	if err := validateDisplayText(displayName, 0, false); err != nil {
		badRequest(w, errors.New("显示名称包含不允许的字符"))
		return
	}
	if len([]rune(displayName)) > 80 {
		badRequest(w, errors.New("显示名称不能超过 80 个字符"))
		return
	}
	var mailboxDomainID string
	var mailboxLocalPart string
	requestedDomainID := strings.TrimSpace(req.DomainID)
	requestedLocalPart := strings.TrimSpace(req.LocalPart)
	if requestedDomainID != "" || requestedLocalPart != "" {
		// 只传其中一项时不能静默退回默认域名，否则会按调用方没要求的邮箱建号。
		if requestedDomainID == "" || requestedLocalPart == "" {
			badRequest(w, errors.New("指定邮箱时需同时提供域名和前缀"))
			return
		}
		mailboxDomainID = requestedDomainID
		cleaned, err := requireCleanLocalPart(requestedLocalPart)
		if err != nil {
			badRequest(w, err)
			return
		}
		mailboxLocalPart = cleaned
	} else {
		if err := a.db.QueryRowContext(r.Context(), `SELECT id FROM domains WHERE status='active' ORDER BY created_at ASC LIMIT 1`).Scan(&mailboxDomainID); err != nil {
			// 只有「一个启用域名都没有」才是真的没有默认域名；查库失败被当成
			// 「无域名」会静默注册出一个没有邮箱的账号，还回 201。
			if !errors.Is(err, sql.ErrNoRows) {
				a.log.Error("failed to resolve default domain for registration", "error", err)
				respondError(w, http.StatusInternalServerError, "注册暂不可用，请稍后重试")
				return
			}
			mailboxDomainID = ""
		}
		if mailboxDomainID != "" {
			cleaned, err := requireCleanLocalPart(strings.SplitN(email, "@", 2)[0])
			if err != nil {
				badRequest(w, err)
				return
			}
			mailboxLocalPart = cleaned
		}
	}
	if !checkRegistrationPolicy(w, cfg, cfg, mailboxLocalPart) {
		return
	}
	if _, _, err := a.userByEmail(r.Context(), email); err == nil {
		a.respondRegisterConflict(w, r, "该邮箱已被注册")
		return
	} else if !errors.Is(err, errNotFound) {
		respondError(w, http.StatusInternalServerError, "failed to check user")
		return
	}
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to hash password")
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	userID := newID("usr")
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	defer tx.Rollback()
	var inviteGroupIDs []string
	// 校验和密码哈希可能耗时，落库前重新读取注册策略。
	policy := a.config()
	if !policy.OpenRegistration {
		if !policy.InviteRegistrationEnabled {
			respondError(w, http.StatusForbidden, "当前未开放注册")
			return
		}
		granted, err := a.consumeRegistrationInviteTx(r.Context(), tx, req.InviteCode)
		if err != nil {
			switch {
			case errors.Is(err, errRegistrationInviteInvalid):
				respondError(w, http.StatusForbidden, "邀请码无效或可用次数已耗尽")
			case errors.Is(err, errRegistrationInviteGroupUnavailable):
				respondError(w, http.StatusConflict, "该邀请码绑定的用户组已不存在，请联系管理员")
			default:
				respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
			}
			return
		}
		inviteGroupIDs = granted
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO users(id,email,display_name,role,password_hash,disabled,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, userID, email, displayName, "user", string(passwordHash), 0, now, now); err != nil {
		if isUniqueViolation(err) {
			tx.Rollback() // 限流写入需要独立事务，先释放 SQLite 唯一连接。
			a.respondRegisterConflict(w, r, "该邮箱已被注册")
			return
		}
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	// Self-registration has no actor, so the actor-based grant checks in
	// setUserPermissionGroups cannot apply here. The groups were validated when
	// the invite was created and again when it was consumed.
	if len(inviteGroupIDs) > 0 {
		if err := a.writeUserPermissionGroups(r.Context(), tx, userID, inviteGroupIDs); err != nil {
			respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
			return
		}
	}
	// The mailbox is created in the same transaction as the user.
	//
	// Doing it after the commit meant that an inactive domain, a taken prefix or a
	// quota rejection left the caller with 201, a live session and no mailbox, with
	// nothing but a log line to show for it. Rolling the whole registration back
	// instead keeps the account and its mailbox from ever disagreeing.
	if mailboxDomainID != "" && mailboxLocalPart != "" {
		limits, err := a.permissionLimitsForGroupsTx(r.Context(), tx, inviteGroupIDs)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
			return
		}
		// attachUserAuthorization cannot run against the uncommitted user, so the
		// quota subject is assembled by hand. consumeMailboxQuotaTx only reads the
		// limits from it; the counters it compares against come from the transaction.
		quotaUser := &User{ID: userID, Limits: limits}
		if _, err := a.createMailboxWithPasswordHashTx(r.Context(), tx, userID, mailboxDomainID, mailboxLocalPart, displayName, string(passwordHash), 1024, "active", quotaUser); err != nil {
			switch {
			case errors.Is(err, errInactiveDomain):
				respondError(w, http.StatusBadRequest, "所选域名不可用，请选择其他域名")
			case errors.Is(err, errMailboxCountLimitReached), errors.Is(err, errMailboxDailyLimitReached):
				respondError(w, http.StatusForbidden, "邮箱数量已达上限，请联系管理员")
			case isUniqueViolation(err), errors.Is(err, errMailboxAddressIsLogin) || errors.Is(err, errMailboxAddressIsAlias):
				tx.Rollback()
				a.respondRegisterConflict(w, r, "该邮箱前缀已被使用，请换一个前缀")
			default:
				a.log.Warn("failed to create mailbox for registered user", "error", err, "email", email)
				respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
			}
			return
		}
	}
	user, err := a.userByIDWith(r.Context(), tx, userID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	cookie, err := a.insertSession(r, tx, userID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	current := a.config()
	if !current.OpenRegistration && (policy.OpenRegistration || !current.InviteRegistrationEnabled) {
		respondError(w, http.StatusForbidden, "当前未开放注册")
		return
	}
	if !checkRegistrationPolicy(w, cfg, current, mailboxLocalPart) {
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	http.SetCookie(w, cookie)
	respondJSON(w, http.StatusCreated, map[string]any{"user": user})
}

// 再认证期间可能已从另一台设备注销。锁定账户后复核发起请求的会话，
// 动态码和业务写入同事务提交，任一步失败都可以用原动态码重试。
func (a *App) writeWithSessionReauth(w http.ResponseWriter, r *http.Request, user *User, password, code string, authorize func(*sql.Tx, string) bool, write func(*sql.Tx) bool) bool {
	return a.runSessionReauth(w, r, user, password, code, sessionReauthAction{authorize: authorize, write: write})
}

type sessionReauthAction struct {
	// Read-only work after bcrypt, outside the transaction. Defer reporting
	// any preparation errors until write, after the second factor is checked.
	prepare   func()
	authorize func(*sql.Tx, string) bool
	write     func(*sql.Tx) bool
	// Backup endpoints count missing credentials too and use a uniform 403.
	rejectCredentials func()
}

func (a *App) runSessionReauth(w http.ResponseWriter, r *http.Request, user *User, password, code string, action sessionReauthAction) bool {
	// 失败计数与锁定是安全状态：客户端中途断连（r.Context() 被 cancel）也必须写进去，
	// 否则「打一发就断」可以无限试密码而不涨计数。
	stateCtx := context.WithoutCancel(r.Context())
	clientIP := r.RemoteAddr
	if err := a.beginReauth(r.Context(), user.Email, clientIP); err != nil {
		if errors.Is(err, errReauthRateLimited) {
			a.respondReauthRateLimited(w, r, user.Email)
			return false
		}
		respondError(w, http.StatusInternalServerError, "failed to check rate limit")
		return false
	}
	defer a.releaseReauthAttempt(user.Email, clientIP)
	reject := func(message string, count bool) bool {
		if count || action.rejectCredentials != nil {
			if recordErr := a.recordReauthFailure(stateCtx, user.Email, clientIP); errors.Is(recordErr, errReauthRateLimited) {
				a.respondReauthRateLimited(w, r, user.Email)
				return false
			}
		}
		if action.rejectCredentials != nil {
			action.rejectCredentials()
		} else {
			respondError(w, http.StatusUnauthorized, message)
		}
		return false
	}
	// 空口令与超过 bcrypt 输入上限的口令都不可能匹配，属于客户端输入错误：
	// 默认保持既有 401 契约，不写入失败计数。
	if strings.TrimSpace(password) == "" {
		return reject("当前密码错误", false)
	}
	verifiedHash, err := a.verifiedPasswordHash(r.Context(), user.ID, password)
	if err != nil {
		if errors.Is(err, bcrypt.ErrPasswordTooLong) {
			return reject("当前密码错误", false)
		}
		// 只有真正的 bcrypt 不匹配才算一次凭证失败。查询失败、请求断连
		// （context.Canceled）或存储的哈希损坏都是基础设施错误：记日志并
		// 返回 500，绝不能占用登录锁定的计数窗口。
		if !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			a.log.Warn("failed to verify current password", "stage", "session_reauth", "error", err)
			respondError(w, http.StatusInternalServerError, "验证失败，请稍后重试")
			return false
		}
		return reject("当前密码错误", true)
	}
	if action.prepare != nil {
		action.prepare()
	}
	// bcrypt 在事务外执行。锁定用户行后复核密码、状态及当前授权，
	// 使并发改密或停用与签发按同一顺序生效。
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return false
	}
	defer tx.Rollback()
	query := "SELECT password_hash,role,two_factor_enabled,two_factor_secret FROM users WHERE id=? AND disabled=0"
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	var hash, role, stored string
	var enabled int
	err = tx.QueryRowContext(ctx, query, user.ID).Scan(&hash, &role, &enabled, &stored)
	if errors.Is(err, sql.ErrNoRows) || err == nil && hash != verifiedHash {
		respondError(w, http.StatusConflict, "account changed concurrently, refresh and try again")
		return false
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return false
	}
	session, ok := a.requireLockedSessionTx(w, r, tx, user.ID)
	if !ok {
		return false
	}
	if action.authorize != nil && !action.authorize(tx, role) {
		return false
	}
	if intBool(enabled) {
		secret, err := a.decryptTOTPSecret(stored)
		if err != nil || strings.TrimSpace(secret) == "" {
			a.log.Warn("two-factor enabled but secret unavailable", "stage", "session_reauth")
			respondError(w, http.StatusInternalServerError, "验证失败，请稍后重试")
			return false
		}
		if strings.TrimSpace(code) == "" {
			tx.Rollback()
			return reject("该账号已开启两步验证，请填写动态验证码", false)
		}
		totpOK, totpErr := a.consumeTOTPIn(ctx, tx, user.ID, secret, code)
		if totpErr != nil {
			a.log.Warn("failed to verify two-factor code", "stage", "session_reauth", "error", totpErr)
			respondError(w, http.StatusInternalServerError, "验证失败，请稍后重试")
			return false
		}
		if !totpOK {
			// 失败计数使用独立事务，先释放 SQLite 连接。
			tx.Rollback()
			return reject("动态验证码错误", true)
		}
	}
	if !action.write(tx) {
		return false
	}
	if !a.commitSessionWrite(w, tx, session, "failed to commit changes") {
		return false
	}
	clearCtx, cancel := context.WithTimeout(stateCtx, 5*time.Second)
	defer cancel()
	if err := a.clearLoginAccountIPFailures(clearCtx, reauthAccountKey(user.Email), clientIP); err != nil {
		a.log.Warn("failed to clear reauthentication failures", "error", err)
	}
	return true
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: a.config().CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.secureCookieFor(r)})
	if cookie, err := a.sessionCookieValue(r); err == nil {
		// 页面跳转或关闭会取消请求，服务端撤销仍需完成。限制独立写入的等待时间。
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		if err := a.revokeLogoutSession(ctx, hashToken(cookie.Value)); err != nil {
			a.log.Warn("failed to revoke session during logout", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to revoke session")
			return
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) revokeLogoutSession(ctx context.Context, tokenHash string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash=?", tokenHash); err != nil {
		return err
	}
	// An absent session is already logged out. Verify the postcondition inside
	// the transaction so a skipped delete cannot be reported as success.
	var remains bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sessions WHERE token_hash=?)", tokenHash).Scan(&remains); err != nil {
		return err
	}
	if remains {
		return errors.New("incomplete logout session revocation")
	}
	return tx.Commit()
}

const userPreferenceShowRemoteImages = "showRemoteImages"

func userPreferenceShowRemoteImagesKey(userID string) string {
	return "userPreference:" + userID + ":" + userPreferenceShowRemoteImages
}

func (a *App) userPreferences(ctx context.Context, userID string) (UserPreferences, error) {
	return a.userPreferencesWith(ctx, a.db, userID)
}

func (a *App) userPreferencesWith(ctx context.Context, db dbQueryer, userID string) (UserPreferences, error) {
	var value string
	query := "SELECT value FROM system_settings WHERE " + keyColumnSQL(a.config().DBDriver) + "=?"
	err := db.QueryRowContext(ctx, query, userPreferenceShowRemoteImagesKey(userID)).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return UserPreferences{}, nil
	}
	if err != nil {
		return UserPreferences{}, err
	}
	return UserPreferences{ShowRemoteImages: value == "true"}, nil
}

func (a *App) handleMe(w http.ResponseWriter, r *http.Request) {
	a.respondMePayload(w, r, currentUser(r))
}

// respondMePayload 输出与 GET /api/me 完全同形的响应（user 带头像 URL，
// 外加 preferences）。个人页的「启用/关闭双因素」会把这个响应整体写进
// ["me"] 查询缓存，少任何一个字段都会把头像与「显示远程图片」偏好覆盖成空。
func (a *App) respondMePayload(w http.ResponseWriter, r *http.Request, user *User) {
	preferences, err := a.userPreferences(r.Context(), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load preferences")
		return
	}
	u := *user
	u.AvatarURL = a.userAvatarURL(u.ID)
	respondJSON(w, http.StatusOK, map[string]any{"user": u, "preferences": preferences})
}

// Lock in the same order as account changes. Preferences live outside the
// users FK tree, so a write after account deletion could recreate orphan keys.
func (a *App) beginProfileWrite(w http.ResponseWriter, r *http.Request) (*sql.Tx, lockedSession) {
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start profile update")
		return nil, lockedSession{}
	}
	id := currentUser(r).ID
	_, session, ok := a.requireSessionActorTx(w, r, tx, id, "")
	if !ok {
		tx.Rollback()
		return nil, lockedSession{}
	}
	return tx, session
}

func (a *App) handleUpdatePreferences(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ShowRemoteImages *bool `json:"showRemoteImages"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if req.ShowRemoteImages == nil {
		badRequest(w, errors.New("showRemoteImages is required"))
		return
	}
	tx, session := a.beginProfileWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	driver := a.config().DBDriver
	column := keyColumnSQL(driver)
	query := upsertSQL(driver, "INSERT INTO system_settings("+column+",value,updated_at) VALUES(?,?,?)", "("+column+")",
		"value=excluded.value,updated_at=excluded.updated_at", "value=VALUES(value),updated_at=VALUES(updated_at)")
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err := tx.ExecContext(r.Context(), query, userPreferenceShowRemoteImagesKey(currentUser(r).ID), strconv.FormatBool(*req.ShowRemoteImages), now)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update preferences")
		return
	}
	preferences, err := a.userPreferencesWith(r.Context(), tx, currentUser(r).ID)
	if err != nil || preferences.ShowRemoteImages != *req.ShowRemoteImages {
		respondError(w, http.StatusInternalServerError, "failed to verify preferences")
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to update preferences") {
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"preferences": preferences})
}

func (a *App) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		DisplayName string `json:"displayName"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		badRequest(w, errors.New("请输入显示名称"))
		return
	}
	if err := validateDisplayText(displayName, 0, false); err != nil {
		badRequest(w, errors.New("显示名称包含不允许的字符"))
		return
	}
	if len([]rune(displayName)) > 80 {
		badRequest(w, errors.New("显示名称不能超过 80 个字符"))
		return
	}
	tx, session := a.beginProfileWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	_, err := tx.ExecContext(r.Context(), `UPDATE users SET display_name=?, updated_at=? WHERE id=?`,
		displayName, a.now().UTC().Format(time.RFC3339Nano), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update profile")
		return
	}
	updated, err := a.userByIDWith(r.Context(), tx, user.ID)
	if err != nil || updated.DisplayName != displayName {
		respondError(w, http.StatusInternalServerError, "failed to load profile")
		return
	}
	preferences, err := a.userPreferencesWith(r.Context(), tx, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load preferences")
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to update profile") {
		return
	}
	updated.AvatarURL = a.userAvatarURL(updated.ID)
	respondJSON(w, http.StatusOK, map[string]any{"user": updated, "preferences": preferences})
}

// Check the final state under the account lock. A successful UPDATE can
// still skip a mailbox, leaving the old password usable after recovery.
// An account without mailboxes is valid for self-service and admin resets.
func verifyPasswordChangeTx(ctx context.Context, tx *sql.Tx, userID, hash string) (int64, error) {
	var total, matched int64
	err := tx.QueryRowContext(ctx, `SELECT COUNT(m.id),COUNT(CASE WHEN m.password_hash=u.password_hash THEN 1 END)
 FROM users u LEFT JOIN mailboxes m ON m.user_id=u.id
 WHERE u.id=? AND u.password_hash=? GROUP BY u.id`, userID, hash).Scan(&total, &matched)
	if err != nil {
		return 0, err
	}
	if total != matched {
		return 0, errors.New("incomplete mailbox password update")
	}
	return total, nil
}

func (a *App) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if err := validatePasswordForAccount(req.NewPassword, user.Email); err != nil {
		badRequest(w, err)
		return
	}
	clientIP := r.RemoteAddr
	if err := a.beginReauth(r.Context(), user.Email, clientIP); err != nil {
		if errors.Is(err, errReauthRateLimited) {
			a.respondReauthRateLimited(w, r, user.Email)
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to check rate limit")
		return
	}
	defer a.releaseReauthAttempt(user.Email, clientIP)
	row := a.db.QueryRowContext(r.Context(), `SELECT password_hash FROM users WHERE id=?`, user.ID)
	var currentHash string
	if err := row.Scan(&currentHash); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(currentHash), []byte(req.CurrentPassword)); err != nil {
		a.respondReauthPasswordFailure(w, r, user, err)
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to hash password")
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	// Password verification and hashing run outside the transaction. Apply
	// their result only to the active account version we actually verified.
	changed, err := tx.ExecContext(r.Context(), `UPDATE users SET password_hash=?, updated_at=?
		WHERE id=? AND password_hash=? AND disabled=0`, string(newHash), now, user.ID, currentHash)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update password")
		return
	}
	if n, err := changed.RowsAffected(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update password")
		return
	} else if n != 1 {
		respondError(w, http.StatusConflict, "账户状态已变化，请重新登录后再试")
		return
	}
	session, ok := a.requireLockedSessionTx(w, r, tx, user.ID)
	if !ok {
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE mailboxes SET password_hash=?, updated_at=? WHERE user_id=?`, string(newHash), now, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox password")
		return
	}
	// Changing a password is the one recovery action a user knows to take after a
	// suspected compromise, so it has to end the attacker's other sessions. The
	// current session is kept alive to avoid logging the user out of the page they
	// are on.
	if err := revokeUserSessionsTx(r.Context(), tx, user.ID, session.tokenHash); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke other sessions")
		return
	}
	// 自助改密同样是「怀疑账号被盗」后的恢复动作：长期 API token 也必须失效。
	// 管理员重置那条路径已经这么做了，这里以前只清 session，等于留着后门。
	if err := a.revokeUserAPITokensTx(r.Context(), tx, now, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke API tokens")
		return
	}
	// Linux.do 是绕过密码的第二条登录通道。改密后保留绑定等于给攻击者留门：
	// 攻击者只要在受害期间绑过自己的第三方身份，改密也踢不掉他。与管理员重置
	// 保持一致，自助改密也解除绑定，让用户重新授权一次。
	if err := deleteUserOAuthBindingsTx(r.Context(), tx, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke linked identities")
		return
	}
	if err := deleteUserTelegramBindingTx(r.Context(), tx, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke telegram binding")
		return
	}
	// 失败计数必须与密码在同一事务里提交：否则密码没改成功，账户锁定计数却被清掉。
	if err := clearLoginAccountFailures(r.Context(), tx, user.Email); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to clear reauthentication failures")
		return
	}
	if _, err := verifyPasswordChangeTx(r.Context(), tx, user.ID, string(newHash)); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to verify password update")
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to save password") {
		return
	}
	a.auditAdmin(r, "auth.password.change", user.ID)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// Once the credential or challenge was rejected, finish accounting even
// when the HTTP client disconnects. Keep the database wait bounded.
func (a *App) recordRejectedLogin(r *http.Request, account string) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	return a.recordLoginFailure(ctx, account, r.RemoteAddr)
}

// respondRegisterConflict 返回可枚举的 409 前先为客户端 IP 记一次失败，
// 让逐个探测邮箱会进入与登录相同的 429 限速。
func (a *App) respondRegisterConflict(w http.ResponseWriter, r *http.Request, message string) {
	if _, err := a.recordRejectedLogin(r, ""); err != nil {
		a.log.Warn("failed to record registration conflict", "error", err)
	}
	respondError(w, http.StatusConflict, message)
}

func requireSuperAdminTx(w http.ResponseWriter) func(*sql.Tx, string) bool {
	return func(_ *sql.Tx, role string) bool {
		if role != "admin" {
			respondError(w, http.StatusForbidden, "super administrator required")
			return false
		}
		return true
	}
}
