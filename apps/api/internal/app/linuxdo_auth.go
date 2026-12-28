package app

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	linuxDoProvider            = "linuxdo"
	linuxDoAuthorizeURL        = "https://connect.linux.do/oauth2/authorize"
	linuxDoTokenURL            = "https://connect.linux.do/oauth2/token"
	linuxDoUserInfoURL         = "https://connect.linux.do/api/user"
	linuxDoOAuthStateTTL       = 10 * time.Minute
	linuxDoRegistrationTTL     = 15 * time.Minute
	linuxDoMaxResponseBodySize = 64 << 10
)

var (
	errLinuxDoRegistrationInvalid = errors.New("invalid Linux.do registration challenge")
	errLinuxDoIneligible          = errors.New("linux.do account is not eligible")
	errLinuxDoInvalidCredentials  = errors.New("invalid linux.do reauthentication credentials")
)

type linuxDoOAuthClient interface {
	AuthorizationURL(clientID, redirectURI, state string) string
	ExchangeProfile(context.Context, string, string, string, string) (linuxDoProfile, error)
}

type linuxDoHTTPClient struct {
	client *http.Client
}

type linuxDoProfile struct {
	Subject     string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"name"`
}

type linuxDoUserInfo struct {
	ID       json.RawMessage `json:"id"`
	Username string          `json:"username"`
	Name     string          `json:"name"`
	Active   *bool           `json:"active"`
	Silenced *bool           `json:"silenced"`
}

type linuxDoLoginState struct {
	claimHash string
	Purpose   string
	UserID    string
	ExpiresAt time.Time
}

type linuxDoRegistrationChallenge struct {
	Subject     string
	Username    string
	DisplayName string
	ExpiresAt   time.Time
}

type linuxDoIdentity struct {
	Linked   bool   `json:"linked"`
	Username string `json:"username,omitempty"`
}

func newLinuxDoHTTPClient() linuxDoOAuthClient {
	return &linuxDoHTTPClient{client: &http.Client{
		Timeout: 15 * time.Second,
		// 令牌请求体里有 client_secret。默认客户端会在 307/308 时把表单
		// 重放到 Location 指定的主机，Go 只会剥离 Authorization/Cookie。
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *linuxDoHTTPClient) AuthorizationURL(clientID, redirectURI, state string) string {
	values := url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {"user"},
		"state":         {state},
	}
	return linuxDoAuthorizeURL + "?" + values.Encode()
}

func (c *linuxDoHTTPClient) ExchangeProfile(ctx context.Context, code, redirectURI, clientID, clientSecret string) (linuxDoProfile, error) {
	form := url.Values{
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"grant_type":    {"authorization_code"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, linuxDoTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return linuxDoProfile{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := c.doJSON(req, &token); err != nil {
		return linuxDoProfile{}, fmt.Errorf("token exchange: %w", err)
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return linuxDoProfile{}, errors.New("token response missing access_token")
	}

	req, err = http.NewRequestWithContext(ctx, http.MethodGet, linuxDoUserInfoURL, nil)
	if err != nil {
		return linuxDoProfile{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Accept", "application/json")
	var payload linuxDoUserInfo
	if err := c.doJSON(req, &payload); err != nil {
		return linuxDoProfile{}, fmt.Errorf("user info: %w", err)
	}
	return linuxDoProfileFromUserInfo(payload)
}

func linuxDoProfileFromUserInfo(payload linuxDoUserInfo) (linuxDoProfile, error) {
	subject, err := linuxDoSubject(payload.ID)
	if err != nil {
		return linuxDoProfile{}, err
	}
	username := strings.TrimSpace(payload.Username)
	if len(subject) > 255 || username == "" || len([]rune(username)) > 255 || payload.Active == nil || payload.Silenced == nil {
		return linuxDoProfile{}, errors.New("user info missing required fields")
	}
	if !*payload.Active || *payload.Silenced {
		return linuxDoProfile{}, errLinuxDoIneligible
	}
	name := strings.TrimSpace(payload.Name)
	if name == "" {
		name = username
	}
	if len([]rune(name)) > 255 {
		return linuxDoProfile{}, errors.New("user info contains oversized fields")
	}
	return linuxDoProfile{Subject: subject, Username: username, DisplayName: name}, nil
}

func (c *linuxDoHTTPClient) doJSON(req *http.Request, dst any) error {
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, linuxDoMaxResponseBodySize+1))
	if err != nil {
		return err
	}
	if len(body) > linuxDoMaxResponseBodySize {
		return errors.New("response body too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return errors.New("invalid JSON response")
	}
	return nil
}

func linuxDoSubject(raw json.RawMessage) (string, error) {
	value := strings.TrimSpace(string(raw))
	if value == "" || value == "null" {
		return "", errors.New("user info missing id")
	}
	if strings.HasPrefix(value, "\"") {
		var subject string
		if err := json.Unmarshal(raw, &subject); err != nil || strings.TrimSpace(subject) == "" {
			return "", errors.New("invalid user id")
		}
		return strings.TrimSpace(subject), nil
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return "", errors.New("invalid user id")
		}
	}
	return value, nil
}

// linuxDoCallbackURLForConfig 让调用方基于同一份配置快照算回调地址，
// 避免与同一响应里的其它字段来自不同的 a.config() 取值。
func linuxDoCallbackURLForConfig(cfg Config) string {
	return strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/") + "/api/auth/linuxdo/callback"
}

func linuxDoEnabled(cfg *Config) bool {
	return cfg.LinuxDoSSOEnabled && validateLinuxDoSettings(*cfg) == nil
}

// A callback can spend seconds at the provider while settings are updated.
// Unrelated settings changes should not invalidate the exchange.
func sameLinuxDoClient(previous, current *Config) bool {
	return linuxDoEnabled(current) && previous.LinuxDoClientID == current.LinuxDoClientID &&
		previous.LinuxDoClientSecret == current.LinuxDoClientSecret && linuxDoCallbackURLForConfig(*previous) == linuxDoCallbackURLForConfig(*current)
}

func validateLinuxDoSettings(cfg Config) error {
	if !cfg.LinuxDoSSOEnabled {
		return nil
	}
	if strings.TrimSpace(cfg.LinuxDoClientID) == "" || strings.TrimSpace(cfg.LinuxDoClientSecret) == "" {
		return errors.New("Linux.do Client ID 和 Client Secret 未完整配置")
	}
	parsed, err := url.Parse(strings.TrimSpace(cfg.PublicBaseURL))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return errors.New("Linux.do SSO 需要有效的公网基础地址")
	}
	if !cfg.AllowInsecureHTTP && parsed.Scheme != "https" {
		return errors.New("Linux.do SSO 在安全模式下必须使用 HTTPS 公网地址")
	}
	return nil
}

func (a *App) handleLinuxDoLoginStart(w http.ResponseWriter, r *http.Request) {
	cfg := a.config()
	if !linuxDoEnabled(cfg) {
		respondError(w, http.StatusNotFound, "Linux.do SSO 未启用")
		return
	}
	state, err := a.createLinuxDoLoginState(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, "无法启动 Linux.do 登录")
		return
	}
	a.setLinuxDoCookie(w, "state", state, "/api/auth/linuxdo/callback", linuxDoOAuthStateTTL)
	http.Redirect(w, r, a.linuxDoOAuth.AuthorizationURL(cfg.LinuxDoClientID, linuxDoCallbackURLForConfig(*cfg), state), http.StatusFound)
}

func (a *App) writeLinuxDoLink(w http.ResponseWriter, r *http.Request, user *User, password, code string, write func(*sql.Tx) bool) bool {
	return a.runSessionReauth(w, r, user, password, code, sessionReauthAction{
		rejectCredentials: func() { respondError(w, http.StatusUnauthorized, "密码或双因素验证码错误") },
		write:             write,
	})
}

func (a *App) handleLinuxDoLinkStart(w http.ResponseWriter, r *http.Request) {
	cfg := a.config()
	if !linuxDoEnabled(cfg) {
		respondError(w, http.StatusBadRequest, "Linux.do SSO 未启用")
		return
	}
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		TwoFactorCode   string `json:"twoFactorCode"`
	}
	if err := decodeJSONWithLimit(r, &req, 16<<10); err != nil {
		badRequest(w, err)
		return
	}
	user := currentUser(r)
	var state string
	if !a.writeLinuxDoLink(w, r, user, req.CurrentPassword, req.TwoFactorCode, func(tx *sql.Tx) bool {
		var err error
		state, err = a.createLinuxDoStateIn(r.Context(), tx, "link", user.ID, a.linuxDoSessionHash(r))
		if err != nil {
			respondError(w, http.StatusInternalServerError, "无法启动 Linux.do 绑定")
			return false
		}
		return true
	}) {
		return
	}
	a.setLinuxDoCookie(w, "state", state, "/api/auth/linuxdo/callback", linuxDoOAuthStateTTL)
	respondJSON(w, http.StatusOK, map[string]string{"url": a.linuxDoOAuth.AuthorizationURL(cfg.LinuxDoClientID, linuxDoCallbackURLForConfig(*cfg), state)})
}

func (a *App) handleLinuxDoCallback(w http.ResponseWriter, r *http.Request) {
	stateValue := strings.TrimSpace(r.URL.Query().Get("state"))
	cookie, err := r.Cookie(a.linuxDoCookieName("state"))
	if err != nil || stateValue == "" || subtle.ConstantTimeCompare([]byte(stateValue), []byte(cookie.Value)) != 1 {
		a.redirectLinuxDoResult(w, r, "/login", "state")
		return
	}
	state, err := a.consumeLinuxDoState(r.Context(), stateValue, a.linuxDoSessionHash(r))
	a.clearLinuxDoCookie(w, "state", "/api/auth/linuxdo/callback")
	if err != nil {
		a.redirectLinuxDoResult(w, r, "/login", "state")
		return
	}
	target := "/login"
	if state.Purpose == "link" {
		target = "/profile"
		// The public state is spent. Discard the private claim on provider failure,
		// cancellation or a failed commit. Normal expiry also covers process exits.
		defer func() {
			if state.claimHash == "" {
				return
			}
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			if _, err := a.db.ExecContext(cleanup, `DELETE FROM oauth_login_states WHERE token_hash=? AND purpose='link' AND user_id=?`, state.claimHash, state.UserID); err != nil {
				a.log.Warn("failed to discard Linux.do link state", "error", err)
			}
		}()
	}
	cfg := a.config()
	if !linuxDoEnabled(cfg) {
		a.redirectLinuxDoResult(w, r, target, "configuration")
		return
	}
	if strings.TrimSpace(r.URL.Query().Get("error")) != "" {
		a.redirectLinuxDoResult(w, r, target, "cancelled")
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		a.redirectLinuxDoResult(w, r, target, "code")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	profile, err := a.linuxDoOAuth.ExchangeProfile(ctx, code, linuxDoCallbackURLForConfig(*cfg), cfg.LinuxDoClientID, cfg.LinuxDoClientSecret)
	if err != nil {
		if errors.Is(err, errLinuxDoIneligible) {
			a.redirectLinuxDoResult(w, r, target, "ineligible")
		} else {
			a.redirectLinuxDoResult(w, r, target, "upstream")
		}
		return
	}
	guard := linuxDoCallbackGuard{cfg, state.ExpiresAt}
	if err := guard.check(a); err != nil {
		a.redirectLinuxDoResult(w, r, target, linuxDoCallbackFailure(err, "state"))
		return
	}
	if state.Purpose == "link" {
		result := a.finishLinuxDoLink(r, state, profile, guard)
		if result == "linked" {
			state.claimHash = ""
		}
		a.redirectLinuxDoResult(w, r, target, result)
		return
	}
	a.finishLinuxDoLogin(w, r, profile, guard)
}

// The callback can wait for local locks after the provider has replied.
// Carry the original expiry and client through every commit path.
type linuxDoCallbackGuard struct {
	client    *Config
	expiresAt time.Time
}

var (
	errLinuxDoStateExpired  = errors.New("Linux.do state expired")
	errLinuxDoClientChanged = errors.New("Linux.do client changed")
)

func (g linuxDoCallbackGuard) check(a *App) error {
	if !g.expiresAt.After(a.now()) {
		return errLinuxDoStateExpired
	}
	if !sameLinuxDoClient(g.client, a.config()) {
		return errLinuxDoClientChanged
	}
	return nil
}

func linuxDoCallbackFailure(err error, fallback string) string {
	switch err {
	case errLinuxDoStateExpired:
		return "state"
	case errLinuxDoClientChanged:
		return "configuration"
	}
	return fallback
}

// Do not hold database locks during the provider exchange. Serialize the final
// write with password changes and unlink, in the same user → session order.
func (a *App) finishLinuxDoLink(r *http.Request, state linuxDoLoginState, profile linuxDoProfile, guard linuxDoCallbackGuard) string {
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "save"
	}
	defer tx.Rollback()
	var active int
	var session lockedSession
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM users WHERE id=? AND disabled=0`+a.permissionGroupWriteLock(), state.UserID).Scan(&active)
	if err == nil {
		session, err = a.lockSessionTx(r, tx, state.UserID)
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errAuthenticationFailed) {
		return "session"
	}
	if err != nil {
		return "save"
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM oauth_login_states WHERE token_hash=? AND purpose='link' AND user_id=?`, state.claimHash, state.UserID)
	if err != nil {
		return "save"
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "save"
	}
	if n != 1 {
		return "state"
	}
	if err := a.bindLinuxDoIdentityTx(ctx, tx, state.UserID, profile); err != nil {
		if errors.Is(err, errLinuxDoIdentityConflict) {
			return "conflict"
		}
		return "save"
	}
	// A competing identity write can hold the unique index until expiry.
	if err := guard.check(a); err != nil {
		return linuxDoCallbackFailure(err, "save")
	}
	if !session.expiresAt.After(a.now()) {
		return "session"
	}
	if err := tx.Commit(); err != nil {
		return "save"
	}
	return "linked"
}

func (a *App) finishLinuxDoLogin(w http.ResponseWriter, r *http.Request, profile linuxDoProfile, guard linuxDoCallbackGuard) {
	user, err := a.linuxDoLoginUser(r.Context(), profile.Subject)
	if err == nil {
		if user.Disabled {
			a.redirectLinuxDoResult(w, r, "/login", "disabled")
			return
		}
		cookie, challenge, loginErr := a.finishFirstFactor(r, user, "", &profile, func() error { return guard.check(a) })
		if loginErr != nil {
			a.redirectLinuxDoResult(w, r, "/login", linuxDoCallbackFailure(loginErr, "session"))
			return
		}
		if challenge != "" {
			a.setLinuxDoCookie(w, "2fa", challenge, "/api/auth/linuxdo", 5*time.Minute)
			a.redirectLinuxDoResult(w, r, "/login", "2fa")
			return
		}
		http.SetCookie(w, cookie)
		if actor, err := a.userByIDWith(r.Context(), a.db, user.ID); err == nil {
			a.auditAdminLogin(r, actor, "linuxdo")
		} else {
			a.log.Warn("failed to load LinuxDo audit actor", "error", err)
		}
		a.redirectLinuxDoResult(w, r, "/", "success")
		return
	}
	if !errors.Is(err, errNotFound) {
		a.redirectLinuxDoResult(w, r, "/login", "lookup")
		return
	}
	if !a.config().LinuxDoRegistrationEnabled {
		a.redirectLinuxDoResult(w, r, "/login", "unbound")
		return
	}
	token, err := a.createGuardedLinuxDoRegistrationChallenge(r.Context(), profile, guard)
	if err != nil {
		a.redirectLinuxDoResult(w, r, "/login", linuxDoCallbackFailure(err, "registration"))
		return
	}
	a.setLinuxDoCookie(w, "registration", token, "/api/auth/linuxdo", linuxDoRegistrationTTL)
	a.redirectLinuxDoResult(w, r, "/register", "complete")
}

func (a *App) handleLinuxDoPendingRegistration(w http.ResponseWriter, r *http.Request) {
	cfg := a.config()
	if !linuxDoEnabled(cfg) || !cfg.LinuxDoRegistrationEnabled {
		respondError(w, http.StatusForbidden, "Linux.do 注册未启用")
		return
	}
	challenge, _, err := a.linuxDoRegistrationFromRequest(r)
	if err != nil {
		respondLinuxDoChallengeError(w, err)
		return
	}
	domains, err := a.activePublicDomains(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, "无法加载邮箱域名")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"username":    challenge.Username,
		"displayName": challenge.DisplayName,
		"domains":     domains,
	})
}

func (a *App) handleLinuxDoRegister(w http.ResponseWriter, r *http.Request) {
	cfg := a.config()
	if !linuxDoEnabled(cfg) || !cfg.LinuxDoRegistrationEnabled {
		respondError(w, http.StatusForbidden, "Linux.do 注册未启用")
		return
	}
	var req struct {
		DomainID       string `json:"domainId"`
		LocalPart      string `json:"localPart"`
		DisplayName    string `json:"displayName"`
		Password       string `json:"password"`
		TurnstileToken string `json:"turnstileToken"`
	}
	if err := decodeJSONWithLimit(r, &req, 32<<10); err != nil {
		badRequest(w, err)
		return
	}
	challenge, token, err := a.linuxDoRegistrationFromRequest(r)
	if err != nil {
		respondLinuxDoChallengeError(w, err)
		return
	}
	if err := a.verifyTurnstileWithConfig(r.Context(), cfg, req.TurnstileToken, r.RemoteAddr); err != nil {
		respondTurnstileError(w, err)
		return
	}
	if strings.TrimSpace(req.DomainID) == "" {
		badRequest(w, errors.New("请选择邮箱域名并填写邮箱前缀"))
		return
	}
	localPart, err := requireCleanLocalPart(req.LocalPart)
	if err != nil {
		badRequest(w, err)
		return
	}
	if !checkRegistrationPolicy(w, cfg, cfg, localPart) {
		return
	}
	if err := validatePasswordForAccount(req.Password, localPart); err != nil {
		badRequest(w, err)
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = challenge.DisplayName
	}
	if err := validateDisplayText(displayName, 0, false); err != nil {
		badRequest(w, errors.New("显示名称包含不允许的字符"))
		return
	}
	if len([]rune(displayName)) > 80 {
		badRequest(w, errors.New("显示名称不能超过 80 个字符"))
		return
	}
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	defer tx.Rollback()
	domainID := strings.TrimSpace(req.DomainID)
	domain, err := a.lockAddressDomainTx(r.Context(), tx, domainID, true)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = errInactiveDomain
		}
		a.respondLinuxDoRegistrationDBError(w, err)
		return
	}
	email := localPart + "@" + domain
	now := a.now().UTC().Format(time.RFC3339Nano)
	userID := newID("usr")
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO users(id,email,display_name,role,password_hash,disabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`, userID, email, displayName, "user", string(passwordHash), 0, now, now); err != nil {
		a.respondLinuxDoRegistrationDBError(w, err)
		return
	}
	// The account was inserted moments ago inside this transaction, so its
	// mailbox counter is 0 and no quota could reject the very first mailbox.
	// Loading a *User here would also have to read permission groups outside
	// this transaction, where the new row is not yet visible. The counter is
	// still incremented by the call below.
	if _, err := a.createMailboxWithPasswordHashTx(r.Context(), tx, userID, domainID, localPart, displayName, string(passwordHash), 1024, "active", nil); err != nil {
		a.respondLinuxDoRegistrationDBError(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO oauth_identities(provider,subject,user_id,username,created_at,updated_at) VALUES(?,?,?,?,?,?)`, linuxDoProvider, challenge.Subject, userID, challenge.Username, now, now); err != nil {
		a.respondLinuxDoRegistrationDBError(w, err)
		return
	}
	// Linux.do registrations may be placed into preconfigured permission groups.
	// Like the invite path, this has no actor, so the actor-based grant checks do
	// not apply; the IDs are validated here instead. A stale group ID is skipped
	// rather than fatal, because an administrator deleting a group should not break
	// the SSO sign-up flow.
	groupIDs, err := a.linuxDoRegistrationGroupIDs(r.Context(), tx)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	if len(groupIDs) > 0 {
		if err := a.writeUserPermissionGroups(r.Context(), tx, userID, groupIDs); err != nil {
			a.respondLinuxDoRegistrationDBError(w, err)
			return
		}
	}
	result, err := tx.ExecContext(r.Context(), `DELETE FROM oauth_registration_challenges WHERE token_hash=?`, hashToken(token))
	if err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	affected, err := result.RowsAffected()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	// Recheck after the delete, which can wait for a concurrent transaction.
	if affected != 1 || !challenge.ExpiresAt.After(a.now()) {
		respondError(w, http.StatusConflict, "Linux.do 注册信息已过期或已被使用，请重新授权")
		return
	}
	sessionCookie, err := a.insertSession(r, tx, userID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	user, err := a.userByIDWith(r.Context(), tx, userID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	// The provider challenge, mailbox and session still roll back together if
	// the registration policy changed during hashing or database lock waits.
	current := a.config()
	if !current.LinuxDoRegistrationEnabled || !linuxDoEnabled(current) {
		respondError(w, http.StatusForbidden, "Linux.do 注册未启用")
		return
	}
	if !checkRegistrationPolicy(w, cfg, current, localPart) {
		return
	}
	if !challenge.ExpiresAt.After(a.now()) || !sameLinuxDoClient(cfg, current) || current.LinuxDoRegistrationGroupIDs != cfg.LinuxDoRegistrationGroupIDs {
		respondError(w, http.StatusConflict, "Linux.do 注册信息或注册配置已变更，请重新授权")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	a.clearLinuxDoCookie(w, "registration", "/api/auth/linuxdo")
	http.SetCookie(w, sessionCookie)
	respondJSON(w, http.StatusCreated, map[string]any{"user": user})
}

func (a *App) respondLinuxDoRegistrationDBError(w http.ResponseWriter, err error) {
	switch {
	case isUniqueViolation(err), errors.Is(err, errMailboxAddressIsAlias):
		respondError(w, http.StatusConflict, "邮箱地址或 Linux.do 账号已被使用")
	case errors.Is(err, errInactiveDomain):
		respondError(w, http.StatusBadRequest, "邮箱域名不可用")
	case errors.Is(err, errReservedMailboxLocalPart), errors.Is(err, errInvalidMailboxLocalPart):
		respondError(w, http.StatusBadRequest, "邮箱前缀不可用，请使用其他前缀")
	default:
		respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
	}
}

func (a *App) handleLinuxDoTwoFactor(w http.ResponseWriter, r *http.Request) {
	cfg := a.config()
	if !linuxDoEnabled(cfg) {
		respondError(w, http.StatusNotFound, "Linux.do SSO 未启用")
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := decodeJSONWithLimit(r, &req, 8<<10); err != nil {
		badRequest(w, err)
		return
	}
	cookie, err := r.Cookie(a.linuxDoCookieName("2fa"))
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		respondError(w, http.StatusUnauthorized, "验证已过期，请重新登录")
		return
	}
	challenge, err := a.loginChallengeByToken(r.Context(), cookie.Value)
	if err != nil {
		if !errors.Is(err, errLoginChallengeInvalid) {
			respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
			return
		}
		a.clearLinuxDoCookie(w, "2fa", "/api/auth/linuxdo")
		respondError(w, http.StatusUnauthorized, "验证已过期，请重新登录")
		return
	}
	user, secret, stored, err := a.loadUserAuthForChallenge(r.Context(), challenge.UserID)
	if err != nil && !errors.Is(err, errNotFound) || err == nil && !user.Disabled && user.TwoFactorEnabled && strings.TrimSpace(secret) == "" {
		a.log.Warn("failed to load two-factor configuration", "stage", "linuxdo_totp", "error", err)
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	if err != nil || user.Disabled || !user.TwoFactorEnabled {
		respondError(w, http.StatusUnauthorized, "验证码错误")
		return
	}
	// 和密码登录共用同一套限速：Linux.do 这条路以前是完全裸的，
	// 拿到第一因子的人可以在凭证有效期里无限次猜 6 位 TOTP。
	clientIP := r.RemoteAddr
	if retryAfter, err := a.checkLoginRateLimit(r.Context(), user.Email, clientIP); err != nil {
		a.log.Warn("failed to check authentication rate limit", "stage", "linuxdo_totp", "error", err)
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	} else if retryAfter > 0 {
		a.auditLoginAttempt("linuxdo_totp", "rate_limited", user.Email, clientIP)
		respondLoginRateLimited(w, retryAfter)
		return
	}
	session, totpErr := a.completeLoginChallenge(r, challenge, user, secret, stored, req.Code, cfg)
	if errors.Is(totpErr, errLoginChallengeInvalid) {
		a.clearLinuxDoCookie(w, "2fa", "/api/auth/linuxdo")
		respondError(w, http.StatusUnauthorized, "验证已过期，请重新登录")
		return
	}
	if totpErr != nil {
		a.log.Warn("failed to verify two-factor code", "stage", "linuxdo_totp", "error", totpErr)
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	if session == nil {
		a.recordChallengeFailure(w, r, "linuxdo_totp", user.Email, challenge.ID)
		return
	}
	a.clearLinuxDoCookie(w, "2fa", "/api/auth/linuxdo")
	http.SetCookie(w, session)
	if err := a.clearSuccessfulLoginFailures(r.Context(), user.Email, clientIP); err != nil {
		a.log.Warn("failed to clear authentication failures", "stage", "linuxdo_totp", "error", err)
	}
	a.auditLoginAttempt("linuxdo_totp", "success", user.Email, clientIP)
	a.auditAdminLogin(r, user, "linuxdo_totp")
	respondJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (a *App) handleLinuxDoIdentity(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var username string
	err := a.db.QueryRowContext(r.Context(), `SELECT username FROM oauth_identities WHERE provider=? AND user_id=?`, linuxDoProvider, user.ID).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		respondJSON(w, http.StatusOK, linuxDoIdentity{})
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "无法加载 Linux.do 绑定状态")
		return
	}
	respondJSON(w, http.StatusOK, linuxDoIdentity{Linked: true, Username: username})
}

func (a *App) handleLinuxDoUnlink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		TwoFactorCode   string `json:"twoFactorCode"`
	}
	if err := decodeJSONWithLimit(r, &req, 16<<10); err != nil {
		badRequest(w, err)
		return
	}
	user := currentUser(r)
	var affected int64
	if !a.writeLinuxDoLink(w, r, user, req.CurrentPassword, req.TwoFactorCode, func(tx *sql.Tx) bool {
		var err error
		affected, err = unlinkLinuxDoIdentityTx(r.Context(), tx, user.ID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "解除绑定失败")
			return false
		}
		return true
	}) {
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "unlinked": affected > 0})
}

// The user lock serializes unlink with binding callbacks and login completion.
// Login challenges do not record the first factor, so revoke all pending
// challenges for this user while preserving established sessions.
func unlinkLinuxDoIdentityTx(ctx context.Context, tx *sql.Tx, userID string) (int64, error) {
	result, err := tx.ExecContext(ctx, `DELETE FROM oauth_identities WHERE provider=? AND user_id=?`, linuxDoProvider, userID)
	if err != nil {
		return 0, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_login_states WHERE user_id=? AND purpose='link'`, userID); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_challenges WHERE user_id=?`, userID); err != nil {
		return 0, err
	}
	var remaining bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM oauth_identities WHERE provider=? AND user_id=?)
		OR EXISTS(SELECT 1 FROM oauth_login_states WHERE user_id=? AND purpose='link')
		OR EXISTS(SELECT 1 FROM login_challenges WHERE user_id=?)`, linuxDoProvider, userID, userID, userID).Scan(&remaining); err != nil {
		return 0, err
	}
	if remaining {
		return 0, errors.New("incomplete Linux.do unlink")
	}
	return affected, nil
}

var errLinuxDoIdentityConflict = errors.New("linux.do identity conflict")

func (a *App) bindLinuxDoIdentityTx(ctx context.Context, tx *sql.Tx, userID string, profile linuxDoProfile) error {
	var existingUserID string
	err := tx.QueryRowContext(ctx, `SELECT user_id FROM oauth_identities WHERE provider=? AND subject=?`, linuxDoProvider, profile.Subject).Scan(&existingUserID)
	if err == nil && existingUserID != userID {
		return errLinuxDoIdentityConflict
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var existingSubject string
	err = tx.QueryRowContext(ctx, `SELECT subject FROM oauth_identities WHERE provider=? AND user_id=?`, linuxDoProvider, userID).Scan(&existingSubject)
	if err == nil && existingSubject != profile.Subject {
		return errLinuxDoIdentityConflict
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	if existingUserID == userID {
		_, err = tx.ExecContext(ctx, `UPDATE oauth_identities SET username=?,updated_at=? WHERE provider=? AND subject=? AND user_id=?`, profile.Username, now, linuxDoProvider, profile.Subject, userID)
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO oauth_identities(provider,subject,user_id,username,created_at,updated_at) VALUES(?,?,?,?,?,?)`, linuxDoProvider, profile.Subject, userID, profile.Username, now, now)
	if isUniqueViolation(err) {
		return errLinuxDoIdentityConflict
	}
	return err
}

// The callback returns a redirect, so only load the account fields needed
// by finishFirstFactor. A dangling binding must never enable registration.
func (a *App) linuxDoLoginUser(ctx context.Context, subject string) (*User, error) {
	var user User
	var disabled, enabled int
	err := a.db.QueryRowContext(ctx, `SELECT oi.user_id,COALESCE(u.email,''),COALESCE(u.disabled,1),COALESCE(u.two_factor_enabled,0)
  FROM oauth_identities oi LEFT JOIN users u ON u.id=oi.user_id
  WHERE oi.provider=? AND oi.subject=?`, linuxDoProvider, subject).Scan(&user.ID, &user.Email, &disabled, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	user.Disabled = intBool(disabled)
	user.TwoFactorEnabled = intBool(enabled)
	return &user, nil
}

func (a *App) verifyLinuxDoReauthentication(ctx context.Context, userID, password, code, clientIP string) error {
	var email, passwordHash, secret string
	var enabled int
	if err := a.db.QueryRowContext(ctx, `SELECT email,password_hash,two_factor_secret,two_factor_enabled FROM users WHERE id=? AND disabled=0`, userID).Scan(&email, &passwordHash, &secret, &enabled); err != nil {
		return err
	}
	if err := a.beginReauth(ctx, email, clientIP); err != nil {
		return err
	}
	defer a.releaseReauthAttempt(email, clientIP)
	// 失败计数属于安全状态：客户端中途断连时 r.Context() 会被取消，
	// 但凭证失败仍必须落库，否则「打一发就断」可以无限试密码。
	stateCtx := context.WithoutCancel(ctx)
	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)); err != nil {
		if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) || errors.Is(err, bcrypt.ErrPasswordTooLong) {
			return a.recordLinuxDoReauthFailure(stateCtx, email, clientIP)
		}
		return fmt.Errorf("verify password: %w", err)
	}
	if intBool(enabled) {
		plainSecret, err := a.decryptTOTPSecret(secret)
		if err != nil {
			return err
		}
		ok, err := a.consumeTOTP(stateCtx, userID, plainSecret, code)
		if err != nil {
			return fmt.Errorf("verify two-factor code: %w", err)
		}
		if !ok {
			return a.recordLinuxDoReauthFailure(stateCtx, email, clientIP)
		}
	}
	if err := a.clearLoginAccountFailures(stateCtx, email); err != nil {
		a.log.Warn("failed to clear reauthentication failures", "error", err)
	}
	return nil
}

func (a *App) recordLinuxDoReauthFailure(ctx context.Context, email, clientIP string) error {
	if err := a.recordReauthFailure(ctx, email, clientIP); err != nil {
		if errors.Is(err, errReauthRateLimited) {
			return err
		}
		return fmt.Errorf("record reauthentication failure: %w", err)
	}
	return errLinuxDoInvalidCredentials
}

func (a *App) createLinuxDoLoginState(ctx context.Context) (string, error) {
	return a.createLinuxDoStateIn(ctx, a.db, "login", "", "")
}

func (a *App) createLinuxDoStateIn(ctx context.Context, db sqlExecer, purpose, userID, sessionHash string) (string, error) {
	if purpose != "login" && (purpose != "link" || sessionHash == "" || userID == "") {
		return "", errors.New("invalid oauth purpose")
	}
	now := a.now().UTC()
	if _, err := db.ExecContext(ctx, `DELETE FROM oauth_login_states WHERE expires_at<=?`, queueTimestamp(now)); err != nil {
		return "", err
	}
	token := randomToken()
	hash := hashToken(token)
	if purpose == "link" {
		hash = linuxDoLinkHash(token, sessionHash)
	}
	_, err := db.ExecContext(ctx, `INSERT INTO oauth_login_states(token_hash,purpose,user_id,expires_at,created_at) VALUES(?,?,?,?,?)`, hash, purpose, nullableString(userID), queueTimestamp(now.Add(linuxDoOAuthStateTTL)), queueTimestamp(now))
	return token, err
}

func (a *App) linuxDoSessionHash(r *http.Request) string {
	cookie, err := a.sessionCookieValue(r)
	if err != nil {
		return ""
	}
	return hashToken(cookie.Value)
}

func linuxDoLinkHash(token, sessionHash string) string {
	return hashToken("linuxdo-link:" + sessionHash + ":" + token)
}

func (a *App) consumeLinuxDoState(ctx context.Context, token, sessionHash string) (linuxDoLoginState, error) {
	var state linuxDoLoginState
	var userID sql.NullString
	var hash, expires string
	if err := a.db.QueryRowContext(ctx, `SELECT token_hash,purpose,user_id,expires_at FROM oauth_login_states
		WHERE (purpose='login' AND token_hash=?) OR (purpose='link' AND token_hash=?)`, hashToken(token), linuxDoLinkHash(token, sessionHash)).Scan(&hash, &state.Purpose, &userID, &expires); err != nil {
		return state, err
	}
	state.UserID = userID.String
	state.ExpiresAt = parseTime(expires)
	expired := !state.ExpiresAt.After(a.now())
	var result sql.Result
	var err error
	if state.Purpose == "link" && !expired {
		if sessionHash == "" || state.UserID == "" {
			return state, errAuthenticationFailed
		}
		// Rotate the public state once. A concurrent callback cannot reuse it,
		// while unlink and password changes can still revoke the row by user ID.
		state.claimHash = hashToken(randomToken())
		result, err = a.db.ExecContext(ctx, `UPDATE oauth_login_states SET token_hash=? WHERE token_hash=? AND purpose='link' AND user_id=?`, state.claimHash, hash, state.UserID)
	} else {
		result, err = a.db.ExecContext(ctx, `DELETE FROM oauth_login_states WHERE token_hash=? AND purpose=?`, hash, state.Purpose)
	}
	if err != nil {
		return state, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return state, err
	} else if n != 1 {
		return state, errors.New("oauth state already consumed")
	}
	if expired {
		return state, errors.New("oauth state expired")
	}
	return state, nil
}

func (a *App) createGuardedLinuxDoRegistrationChallenge(ctx context.Context, profile linuxDoProfile, guard linuxDoCallbackGuard) (string, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	token, err := a.insertLinuxDoRegistrationChallenge(ctx, tx, profile)
	if err != nil {
		return "", err
	}
	if err := guard.check(a); err != nil {
		return "", err
	}
	if !a.config().LinuxDoRegistrationEnabled {
		return "", errLinuxDoClientChanged
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return token, nil
}

func (a *App) insertLinuxDoRegistrationChallenge(ctx context.Context, db sqlExecer, profile linuxDoProfile) (string, error) {
	now := a.now().UTC()
	_, _ = db.ExecContext(ctx, `DELETE FROM oauth_registration_challenges WHERE expires_at<=?`, queueTimestamp(now))
	token := randomToken()
	_, err := db.ExecContext(ctx, `INSERT INTO oauth_registration_challenges(token_hash,provider,subject,username,display_name,expires_at,created_at) VALUES(?,?,?,?,?,?,?)`, hashToken(token), linuxDoProvider, profile.Subject, profile.Username, profile.DisplayName, queueTimestamp(now.Add(linuxDoRegistrationTTL)), queueTimestamp(now))
	return token, err
}

func respondLinuxDoChallengeError(w http.ResponseWriter, err error) {
	if errors.Is(err, errLinuxDoRegistrationInvalid) {
		respondError(w, http.StatusUnauthorized, "Linux.do 注册信息已过期，请重新授权")
		return
	}
	respondError(w, http.StatusInternalServerError, "注册失败，请稍后重试")
}

func (a *App) linuxDoRegistrationFromRequest(r *http.Request) (linuxDoRegistrationChallenge, string, error) {
	var challenge linuxDoRegistrationChallenge
	cookie, err := r.Cookie(a.linuxDoCookieName("registration"))
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return challenge, "", errLinuxDoRegistrationInvalid
	}
	var provider, expires string
	err = a.db.QueryRowContext(r.Context(), `SELECT provider,subject,username,display_name,expires_at FROM oauth_registration_challenges WHERE token_hash=?`, hashToken(cookie.Value)).Scan(&provider, &challenge.Subject, &challenge.Username, &challenge.DisplayName, &expires)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return challenge, "", err
	}
	if err != nil || provider != linuxDoProvider {
		return challenge, "", errLinuxDoRegistrationInvalid
	}
	challenge.ExpiresAt = parseTime(expires)
	if !challenge.ExpiresAt.After(a.now().UTC()) {
		_, _ = a.db.ExecContext(r.Context(), `DELETE FROM oauth_registration_challenges WHERE token_hash=?`, hashToken(cookie.Value))
		return challenge, "", errLinuxDoRegistrationInvalid
	}
	return challenge, cookie.Value, nil
}

func (a *App) activePublicDomains(ctx context.Context) ([]PublicDomain, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id,name FROM domains WHERE status='active' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	domains := []PublicDomain{}
	for rows.Next() {
		var domain PublicDomain
		if err := rows.Scan(&domain.ID, &domain.Name); err != nil {
			return nil, err
		}
		domains = append(domains, domain)
	}
	return domains, rows.Err()
}

func (a *App) linuxDoCookieName(kind string) string {
	return a.config().CookieName + "_linuxdo_" + kind
}

func (a *App) setLinuxDoCookie(w http.ResponseWriter, kind, value, path string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: a.linuxDoCookieName(kind), Value: value, Path: path, Expires: a.now().UTC().Add(ttl), MaxAge: int(ttl.Seconds()), HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.secureCookies()})
}

func (a *App) clearLinuxDoCookie(w http.ResponseWriter, kind, path string) {
	http.SetCookie(w, &http.Cookie{Name: a.linuxDoCookieName(kind), Value: "", Path: path, MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.secureCookies()})
}

func (a *App) redirectLinuxDoResult(w http.ResponseWriter, r *http.Request, path, result string) {
	base, err := url.Parse(strings.TrimSpace(a.config().PublicBaseURL))
	if err != nil || base.Host == "" {
		respondError(w, http.StatusInternalServerError, "invalid public base URL")
		return
	}
	base.Path = strings.TrimRight(base.Path, "/") + path
	query := base.Query()
	query.Set("linuxdo", result)
	base.RawQuery = query.Encode()
	base.Fragment = ""
	http.Redirect(w, r, base.String(), http.StatusFound)
}

// linuxDoRegistrationGroupIDs returns the configured groups for Linux.do sign-ups,
// dropping any that no longer exist or are not assignable.
//
// Unknown IDs are skipped instead of failing: the setting is a static list that an
// administrator may leave stale after deleting a group, and blocking registration
// on that would be a worse outcome than granting only the groups that remain.
func (a *App) linuxDoRegistrationGroupIDs(ctx context.Context, tx *sql.Tx) ([]string, error) {
	configured := cleanIDList(strings.Split(a.config().LinuxDoRegistrationGroupIDs, ","))
	grants, err := a.loadGroupGrants(ctx, tx, configured)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(configured))
	for _, id := range configured {
		if _, ok := grants[id]; !ok || !isAssignablePermissionGroupID(id) {
			a.log.Warn("skipping unavailable Linux.do registration group", "group_id", id)
			continue
		}
		out = append(out, id)
	}
	return out, nil
}
