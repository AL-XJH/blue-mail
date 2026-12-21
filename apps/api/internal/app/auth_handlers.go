package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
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
			retryAfter, recordErr := a.recordLoginFailure(r.Context(), "", clientIP)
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
		user, secret, err := a.loadUserAuthByID(r.Context(), challenge.UserID)
		if err != nil || user.Disabled || !user.TwoFactorEnabled || strings.TrimSpace(secret) == "" {
			a.deleteLoginChallenge(r.Context(), challenge.ID)
			account := ""
			if user != nil {
				account = user.Email
			}
			retryAfter, recordErr := a.recordLoginFailure(r.Context(), account, clientIP)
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
		totpOK, totpErr := a.consumeTOTP(r.Context(), user.ID, secret, req.TwoFactorCode)
		if totpErr != nil {
			a.log.Warn("failed to verify two-factor code", "stage", "totp", "error", totpErr)
			respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
			return
		}
		if !totpOK {
			retryAfter, recordErr := a.recordLoginFailure(r.Context(), user.Email, clientIP)
			if recordErr != nil {
				a.log.Warn("failed to record authentication failure", "stage", "totp", "error", recordErr)
				respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
				return
			}
			a.auditLoginAttempt("totp", "failed", user.Email, clientIP)
			if retryAfter > 0 {
				respondLoginRateLimited(w, retryAfter)
				return
			}
			// 同一个挑战连续试错到上限就作废，逼回密码 + Turnstile 那一关。
			if a.bumpLoginChallengeAttempts(r.Context(), challenge.ID) {
				respondError(w, http.StatusUnauthorized, "验证码错误次数过多，请重新登录")
				return
			}
			respondError(w, http.StatusUnauthorized, "验证码错误")
			return
		}
		a.deleteLoginChallenge(r.Context(), challenge.ID)
		if err := a.issueSession(w, r, user.ID); err != nil {
			respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
			return
		}
		if err := a.clearLoginAccountFailures(r.Context(), user.Email); err != nil {
			a.log.Warn("failed to clear authentication failures", "stage", "totp", "error", err)
		}
		if err := a.clearLoginAccountIPFailures(r.Context(), user.Email, clientIP); err != nil {
			a.log.Warn("failed to clear authentication failures", "stage", "totp", "error", err)
		}
		a.auditLoginAttempt("totp", "success", user.Email, clientIP)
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
	if err := a.verifyTurnstile(r.Context(), req.TurnstileToken, r.RemoteAddr); err != nil {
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
		retryAfter, recordErr := a.recordLoginFailure(r.Context(), email, clientIP)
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
	if err := a.attachUserAuthorization(r.Context(), user); err != nil {
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	if user.TwoFactorEnabled {
		// 用户已经绑定 2FA 就必须挑战，不能因为全局开关被关掉（或运维误关）
		// 只凭密码发会话；密钥缺失时失败关闭，绝不降级成单因子。
		_, secret, secretErr := a.loadUserAuthByID(r.Context(), user.ID)
		if secretErr != nil || strings.TrimSpace(secret) == "" {
			a.log.Error("two-factor enabled but secret is unavailable", "user", user.ID, "error", secretErr)
			respondError(w, http.StatusInternalServerError, "验证码配置异常，请联系管理员")
			return
		}
		challengeToken, err := a.createLoginChallenge(r.Context(), user.ID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "验证码生成失败，请稍后重试")
			return
		}
		a.auditPasswordStageSuccess(user.Email, clientIP, true)
		respondJSON(w, http.StatusOK, map[string]any{"twoFactorRequired": true, "challengeToken": challengeToken})
		return
	}
	if err := a.issueSession(w, r, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	if err := a.clearLoginAccountFailures(r.Context(), user.Email); err != nil {
		a.log.Warn("failed to clear authentication failures", "stage", "password", "error", err)
	}
	if err := a.clearLoginAccountIPFailures(r.Context(), user.Email, clientIP); err != nil {
		a.log.Warn("failed to clear authentication failures", "stage", "password", "error", err)
	}
	a.auditPasswordStageSuccess(user.Email, clientIP, false)
	respondJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (a *App) loadLoginUserByEmail(ctx context.Context, email string) (*User, string, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,email,display_name,role,password_hash,disabled,two_factor_enabled,created_at FROM users WHERE email=?`, email)
	var user User
	var passwordHash, created string
	var disabled, twoFactorEnabled int
	if err := row.Scan(&user.ID, &user.Email, &user.DisplayName, &user.Role, &passwordHash, &disabled, &twoFactorEnabled, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", errNotFound
		}
		return nil, "", err
	}
	user.Disabled = intBool(disabled)
	user.TwoFactorEnabled = intBool(twoFactorEnabled)
	user.CreatedAt = parseTime(created)
	return &user, passwordHash, nil
}

func (a *App) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !a.config().OpenRegistration && !a.config().InviteRegistrationEnabled {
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
	if err := a.verifyTurnstile(r.Context(), req.TurnstileToken, r.RemoteAddr); err != nil {
		respondTurnstileError(w, err)
		return
	}
	if !a.config().OpenRegistration {
		if err := a.validateRegistrationInvite(r.Context(), req.InviteCode); err != nil {
			if errors.Is(err, errRegistrationInviteInvalid) {
				// 邀请码失败必须计入 IP 维度限流，否则只查不记，短码可在线枚举。
				retryAfter, recordErr := a.recordLoginFailure(r.Context(), "", r.RemoteAddr)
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
	if mailboxDomainID != "" && mailboxLocalPart != "" {
		for _, reserved := range parseReservedPrefixes(a.config().ReservedMailboxPrefixes) {
			if mailboxLocalPart == reserved {
				respondError(w, http.StatusForbidden, "该前缀已被保留，请使用其他前缀")
				return
			}
		}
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
	if !a.config().OpenRegistration {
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
			case isUniqueViolation(err):
				a.respondRegisterConflict(w, r, "该邮箱前缀已被使用，请换一个前缀")
			default:
				a.log.Warn("failed to create mailbox for registered user", "error", err, "email", email)
				respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
			}
			return
		}
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	user, err := a.userByID(r.Context(), userID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	if err := a.issueSession(w, r, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	respondJSON(w, http.StatusCreated, map[string]any{"user": user})
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := a.sessionCookieValue(r); err == nil {
		_, _ = a.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE token_hash=?`, hashToken(cookie.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: a.config().CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.secureCookieFor(r)})
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

const userPreferenceShowRemoteImages = "showRemoteImages"

func userPreferenceShowRemoteImagesKey(userID string) string {
	return "userPreference:" + userID + ":" + userPreferenceShowRemoteImages
}

func (a *App) userPreferences(ctx context.Context, userID string) (UserPreferences, error) {
	var value string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, userPreferenceShowRemoteImagesKey(userID)).Scan(&value)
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
	value := "false"
	if *req.ShowRemoteImages {
		value = "true"
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err := a.db.ExecContext(r.Context(), `INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`,
		userPreferenceShowRemoteImagesKey(currentUser(r).ID), value, now)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update preferences")
		return
	}
	preferences, err := a.userPreferences(r.Context(), currentUser(r).ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load preferences")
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
	_, err := a.db.ExecContext(r.Context(), `UPDATE users SET display_name=?, updated_at=? WHERE id=?`,
		displayName, a.now().UTC().Format(time.RFC3339Nano), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update profile")
		return
	}
	updated, err := a.userByID(r.Context(), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load profile")
		return
	}
	preferences, err := a.userPreferences(r.Context(), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load preferences")
		return
	}
	updated.AvatarURL = a.userAvatarURL(updated.ID)
	respondJSON(w, http.StatusOK, map[string]any{"user": updated, "preferences": preferences})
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
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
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
		if recordErr := a.recordReauthFailure(r.Context(), user.Email, clientIP); errors.Is(recordErr, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			return
		}
		respondError(w, http.StatusUnauthorized, "当前密码错误")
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
	if _, err := tx.ExecContext(r.Context(), `UPDATE users SET password_hash=?, updated_at=? WHERE id=?`, string(newHash), now, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update password")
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
	keep := ""
	if cookie, err := a.sessionCookieValue(r); err == nil {
		keep = hashToken(cookie.Value)
	}
	if err := revokeUserSessionsTx(r.Context(), tx, user.ID, keep); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke other sessions")
		return
	}
	// 自助改密同样是「怀疑账号被盗」后的恢复动作：长期 API token 也必须失效。
	// 管理员重置那条路径已经这么做了，这里以前只清 session，等于留着后门。
	if _, err := tx.ExecContext(r.Context(), `UPDATE api_tokens SET disabled=1, token_hash='revoked:'||id, updated_at=? WHERE user_id=? AND token_hash NOT LIKE 'revoked:%'`, now, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke API tokens")
		return
	}
	// Linux.do 是绕过密码的第二条登录通道。改密后保留绑定等于给攻击者留门：
	// 攻击者只要在受害期间绑过自己的第三方身份，改密也踢不掉他。与管理员重置
	// 保持一致，自助改密也解除绑定，让用户重新授权一次。
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM oauth_identities WHERE user_id=?`, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke linked identities")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM oauth_login_states WHERE user_id=?`, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke login states")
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
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save password")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// respondRegisterConflict 返回可枚举的 409 前先为客户端 IP 记一次失败，
// 让逐个探测邮箱会进入与登录相同的 429 限速。
func (a *App) respondRegisterConflict(w http.ResponseWriter, r *http.Request, message string) {
	if _, err := a.recordLoginFailure(r.Context(), "", r.RemoteAddr); err != nil {
		a.log.Warn("failed to record registration conflict", "error", err)
	}
	respondError(w, http.StatusConflict, message)
}
