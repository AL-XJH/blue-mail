package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"
)

const defaultAPITokenTTL = 90 * 24 * time.Hour

var validAPITokenScopes = map[string]bool{
	"*":                    true,
	"domains:read":         true,
	"domains:write":        true,
	"mailboxes:read":       true,
	"mailboxes:write":      true,
	"messages:read":        true,
	"messages:send":        true,
	"messages:manage":      true,
	"users:reset-password": true,
	"aliases:read":         true,
	"aliases:write":        true,
	"dns:read":             true,
	"dns:check":            true,
}

func (a *App) handleListAPITokens(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,name,last_used_at,expires_at,disabled,scopes_json,created_at,updated_at
		FROM api_tokens WHERE user_id=? ORDER BY created_at DESC`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list api tokens")
		return
	}
	defer rows.Close()
	items := []APIToken{}
	for rows.Next() {
		item, err := scanAPIToken(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan api tokens")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list api tokens")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// reauthenticateForToken 是签发/加强 API token 前的统一再认证：密码 + 开了
// 两步验证时的动态码，共用改密/2FA 的失败计数与锁定。只验密码等于给 2FA 用户
// 留一条 90 天的绕过路径——偷到会话的人可以签一枚 token 然后彻底不需要 2FA。
func (a *App) reauthenticateForToken(w http.ResponseWriter, r *http.Request, user *User, password, code string) bool {
	// 失败计数与锁定是安全状态：客户端中途断连（r.Context() 被 cancel）也必须写进去，
	// 否则「打一发就断」可以无限试密码而不涨计数。
	stateCtx := context.WithoutCancel(r.Context())
	clientIP := r.RemoteAddr
	if err := a.beginReauth(r.Context(), user.Email, clientIP); err != nil {
		if errors.Is(err, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			return false
		}
		respondError(w, http.StatusInternalServerError, "failed to check rate limit")
		return false
	}
	defer a.releaseReauthAttempt(user.Email, clientIP)
	// 空口令与超过 bcrypt 输入上限的口令都不可能匹配，属于客户端输入错误：
	// 保持既有 401 契约，但不写入与登录共享的失败计数。
	if strings.TrimSpace(password) == "" {
		respondError(w, http.StatusUnauthorized, "当前密码错误")
		return false
	}
	if err := a.verifyCurrentPassword(r.Context(), user.ID, password); err != nil {
		if errors.Is(err, bcrypt.ErrPasswordTooLong) {
			respondError(w, http.StatusUnauthorized, "当前密码错误")
			return false
		}
		// 只有真正的 bcrypt 不匹配才算一次凭证失败。查询失败、请求断连
		// （context.Canceled）或存储的哈希损坏都是基础设施错误：记日志并
		// 返回 500，绝不能占用登录锁定的计数窗口。
		if !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			a.log.Warn("failed to verify current password", "stage", "api_token", "error", err)
			respondError(w, http.StatusInternalServerError, "验证失败，请稍后重试")
			return false
		}
		if recordErr := a.recordReauthFailure(stateCtx, user.Email, clientIP); errors.Is(recordErr, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			return false
		}
		respondError(w, http.StatusUnauthorized, "当前密码错误")
		return false
	}
	current, secret, err := a.loadUserAuthByID(r.Context(), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return false
	}
	// #28：已开启两步验证却读不到种子（解密失败/数据异常）必须失败封闭，不能跳过二次验证。
	if current.TwoFactorEnabled && strings.TrimSpace(secret) == "" {
		a.log.Warn("two-factor enabled but secret unavailable", "stage", "api_token")
		respondError(w, http.StatusInternalServerError, "验证失败，请稍后重试")
		return false
	}
	if current.TwoFactorEnabled {
		if strings.TrimSpace(code) == "" {
			respondError(w, http.StatusUnauthorized, "该账号已开启两步验证，请填写动态验证码")
			return false
		}
		totpOK, totpErr := a.consumeTOTP(r.Context(), user.ID, secret, code)
		if totpErr != nil {
			a.log.Warn("failed to verify two-factor code", "stage", "api_token", "error", totpErr)
			respondError(w, http.StatusInternalServerError, "验证失败，请稍后重试")
			return false
		}
		if !totpOK {
			if recordErr := a.recordReauthFailure(stateCtx, user.Email, clientIP); errors.Is(recordErr, errReauthRateLimited) {
				respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
				return false
			}
			respondError(w, http.StatusUnauthorized, "动态验证码错误")
			return false
		}
	}
	if err := a.clearLoginAccountFailures(stateCtx, user.Email); err != nil {
		a.log.Warn("failed to clear reauthentication failures", "error", err)
	}
	return true
}

func (a *App) handleCreateAPIToken(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		Name            string          `json:"name"`
		ExpiresAt       string          `json:"expiresAt"`
		Scopes          json.RawMessage `json:"scopes"`
		CurrentPassword string          `json:"currentPassword"`
		TwoFactorCode   string          `json:"twoFactorCode"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	// API token 绕过 2FA 且默认活 90 天：只凭会话就能签发，等于给被盗会话
	// （同站子域 XSS、未锁屏的浏览器）留一条比改密更长寿的全权后门。
	// 签发必须再认证（密码 + 开了 2FA 时的动态码），并沿用 2FA/改密的同一套限速。
	if !a.reauthenticateForToken(w, r, user, req.CurrentPassword, req.TwoFactorCode) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		badRequest(w, errors.New("name is required"))
		return
	}
	if len([]rune(name)) > 80 {
		badRequest(w, errors.New("name cannot exceed 80 characters"))
		return
	}
	expiresAt, err := parseOptionalFutureTime(req.ExpiresAt, a.now().UTC())
	if err != nil {
		badRequest(w, err)
		return
	}
	if expiresAt == nil {
		defaultExpiry := a.now().UTC().Add(defaultAPITokenTTL)
		expiresAt = &defaultExpiry
	}
	var requestedScopes []string
	if len(req.Scopes) > 0 {
		if string(req.Scopes) == "null" || json.Unmarshal(req.Scopes, &requestedScopes) != nil {
			badRequest(w, errors.New("scopes must be an array of strings"))
			return
		}
	} else {
		requestedScopes = nil
	}
	scopes, err := normalizeAPITokenScopes(requestedScopes)
	if err != nil {
		badRequest(w, err)
		return
	}
	if err := authorizeAPITokenScopes(user, scopes); err != nil {
		respondError(w, http.StatusForbidden, err.Error())
		return
	}
	id := newID("apt")
	token := "lq_" + randomToken()
	nowTime := a.now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	var expiresValue any
	if expiresAt != nil {
		expiresValue = expiresAt.UTC().Format(time.RFC3339Nano)
	}
	if _, err := a.db.ExecContext(r.Context(), `INSERT INTO api_tokens(id,user_id,name,token_hash,expires_at,disabled,scopes_json,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, id, user.ID, name, hashToken(token), expiresValue, 0, jsonEncode(scopes), now, now); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create api token")
		return
	}
	item, err := a.apiTokenByID(r.Context(), user.ID, id)
	if err != nil {
		// token 已经落库，明文只在这次响应里出现一次：读回失败不能把 201 变成
		// 500，否则用户拿不到 token，库里却留下一条永远无法使用的记录。
		a.log.Warn("failed to read back created api token", "id", id, "error", err)
		item = APIToken{ID: id, Name: name, ExpiresAt: expiresAt, Scopes: scopes, CreatedAt: nowTime, UpdatedAt: nowTime}
	}
	respondJSON(w, http.StatusCreated, map[string]any{"token": token, "item": item})
}

func (a *App) handleUpdateAPIToken(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		respondError(w, http.StatusNotFound, "api token not found")
		return
	}
	var req struct {
		Name            *string   `json:"name"`
		ExpiresAt       *string   `json:"expiresAt"`
		Disabled        *bool     `json:"disabled"`
		Scopes          *[]string `json:"scopes"`
		CurrentPassword string    `json:"currentPassword"`
		TwoFactorCode   string    `json:"twoFactorCode"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	current, err := a.apiTokenByID(r.Context(), user.ID, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "api token not found")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to load api token")
		return
	}
	name := current.Name
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
		if name == "" {
			badRequest(w, errors.New("name is required"))
			return
		}
		if len([]rune(name)) > 80 {
			badRequest(w, errors.New("name cannot exceed 80 characters"))
			return
		}
	}
	var nextExpiresAt *time.Time
	var expiresValue any
	if current.ExpiresAt != nil {
		expiresValue = current.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	if req.ExpiresAt != nil {
		if strings.TrimSpace(*req.ExpiresAt) == "" {
			badRequest(w, errors.New("expiresAt must be an RFC3339 timestamp"))
			return
		}
		expiresAt, err := parseOptionalFutureTime(*req.ExpiresAt, a.now().UTC())
		if err != nil {
			badRequest(w, err)
			return
		}
		nextExpiresAt = expiresAt
		expiresValue = nil
		if expiresAt != nil {
			expiresValue = expiresAt.UTC().Format(time.RFC3339Nano)
		}
	}
	disabled := current.Disabled
	if req.Disabled != nil {
		disabled = *req.Disabled
	}
	scopes := current.Scopes
	if req.Scopes != nil {
		scopes, err = normalizeAPITokenScopes(*req.Scopes)
		if err != nil {
			badRequest(w, err)
			return
		}
		if err := authorizeAPITokenScopes(user, scopes); err != nil {
			respondError(w, http.StatusForbidden, err.Error())
			return
		}
	}
	// 改权限、延长有效期、重新启用都是把一枚已存在的 token 变得更强；
	// 只凭会话就能做等于绕过 .171 给创建路径加的再认证：被盗会话可以把
	// 一枚已泄露的低权 token 升成 "*" 或让已撤销的 token 复活。降权、
	// 改名、禁用是纯收敛操作，不要求密码。
	// 只有把有效期往后推才要求再认证；缩短有效期、给永久 token 加期限都是
	// 收敛操作，和降权一样不该额外索要密码。
	expiryExtended := false
	if req.ExpiresAt != nil {
		switch {
		case nextExpiresAt == nil:
			expiryExtended = current.ExpiresAt != nil
		case current.ExpiresAt == nil:
			expiryExtended = false
		default:
			expiryExtended = nextExpiresAt.After(*current.ExpiresAt)
		}
	}
	needsReauth := expiryExtended
	// #27：只有扩权（出现当前没有的 scope）才要求再认证；收窄是收敛操作。
	if req.Scopes != nil && !apiTokenScopesSubset(scopes, current.Scopes) {
		needsReauth = true
	}
	if req.Disabled != nil && current.Disabled && !disabled {
		needsReauth = true
	}
	if needsReauth {
		if !a.reauthenticateForToken(w, r, user, req.CurrentPassword, req.TwoFactorCode) {
			return
		}
	}
	// 只写请求里真的带来的列。以前按 current 快照全列重写，别人刚禁用的 token
	// 会被这次「改个名字」顺带复活，并发更新之间也会互相覆盖。
	sets := make([]string, 0, 5)
	args := make([]any, 0, 6)
	if req.Name != nil {
		sets = append(sets, "name=?")
		args = append(args, name)
	}
	if req.ExpiresAt != nil {
		sets = append(sets, "expires_at=?")
		args = append(args, expiresValue)
	}
	if req.Disabled != nil {
		sets = append(sets, "disabled=?")
		args = append(args, boolInt(disabled))
	}
	if req.Scopes != nil {
		sets = append(sets, "scopes_json=?")
		args = append(args, jsonEncode(scopes))
	}
	if len(sets) == 0 {
		item, err := a.apiTokenByID(r.Context(), user.ID, id)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load api token")
			return
		}
		respondJSON(w, http.StatusOK, item)
		return
	}
	sets = append(sets, "updated_at=?")
	args = append(args, a.now().UTC().Format(time.RFC3339Nano))
	// 再认证只对读到的快照成立；把决定所依赖的前置状态一并写进 WHERE，
	// 否则并发禁用/降权后，本请求会按旧快照复活 token 或覆盖降权结果。
	where := "id=? AND user_id=?"
	whereArgs := []any{id, user.ID}
	guarded := false
	if req.Disabled != nil && !disabled {
		where += " AND disabled=?"
		whereArgs = append(whereArgs, boolInt(current.Disabled))
		guarded = true
	}
	if req.Scopes != nil {
		where += " AND scopes_json=?"
		whereArgs = append(whereArgs, jsonEncode(current.Scopes))
		guarded = true
	}
	if req.ExpiresAt != nil {
		if current.ExpiresAt == nil {
			where += " AND expires_at IS NULL"
		} else {
			where += " AND expires_at=?"
			whereArgs = append(whereArgs, current.ExpiresAt.UTC().Format(time.RFC3339Nano))
		}
		guarded = true
	}
	args = append(args, whereArgs...)
	res, err := a.db.ExecContext(r.Context(), `UPDATE api_tokens SET `+strings.Join(sets, ",")+` WHERE `+where, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update api token")
		return
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		if guarded {
			respondError(w, http.StatusConflict, "api token changed concurrently; refresh and try again")
			return
		}
		respondError(w, http.StatusNotFound, "api token not found")
		return
	}
	item, err := a.apiTokenByID(r.Context(), user.ID, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load api token")
		return
	}
	respondJSON(w, http.StatusOK, item)
}

func (a *App) handleDeleteAPIToken(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	res, err := a.db.ExecContext(r.Context(), `DELETE FROM api_tokens WHERE id=? AND user_id=?`, chi.URLParam(r, "id"), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete api token")
		return
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		respondError(w, http.StatusNotFound, "api token not found")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) apiTokenByID(ctx context.Context, userID, id string) (APIToken, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,name,last_used_at,expires_at,disabled,scopes_json,created_at,updated_at
		FROM api_tokens WHERE id=? AND user_id=?`, id, userID)
	return scanAPIToken(row)
}

type apiTokenScanner interface{ Scan(dest ...any) error }

func scanAPIToken(row apiTokenScanner) (APIToken, error) {
	var item APIToken
	var lastUsed, expires sql.NullString
	var disabled int
	var scopesJSON, created, updated string
	if err := row.Scan(&item.ID, &item.Name, &lastUsed, &expires, &disabled, &scopesJSON, &created, &updated); err != nil {
		return item, err
	}
	item.LastUsedAt = nullableTime(lastUsed)
	item.ExpiresAt = nullableTime(expires)
	item.Disabled = intBool(disabled)
	item.Scopes = jsonDecodeSlice(scopesJSON)
	item.CreatedAt = parseTime(created)
	item.UpdatedAt = parseTime(updated)
	return item, nil
}

func normalizeAPITokenScopes(scopes []string) ([]string, error) {
	if scopes == nil {
		// 以前省略 scopes 会静默签发全权限 token：客户端丢个字段就拿到 "*"。
		// 要全权限必须显式写 ["*"]。
		return nil, errors.New(`scopes is required (use ["*"] for full access)`)
	}
	if len(scopes) == 0 {
		return nil, errors.New("at least one api token scope is required")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scope = strings.ToLower(strings.TrimSpace(scope))
		if !validAPITokenScopes[scope] {
			return nil, fmt.Errorf("invalid api token scope: %s", scope)
		}
		if !seen[scope] {
			seen[scope] = true
			out = append(out, scope)
		}
	}
	if seen["*"] && len(out) != 1 {
		return nil, errors.New("wildcard scope cannot be combined with other scopes")
	}
	return out, nil
}

// authorizeAPITokenScopes 确认用户自己具备 token scope 对应的权限，避免普通用户预先签发
// 管理类 token、日后被授权时自动生效（BUG-023）。
func authorizeAPITokenScopes(user *User, scopes []string) error {
	for _, scope := range scopes {
		switch {
		case scope == "*":
			// 决策4：只有具备管理权限的用户可以签发 "*"；普通用户直接 403，不再静默收窄。
			if !userHasAdminAccess(user) {
				return fmt.Errorf("insufficient permission for scope: %s", scope)
			}
		case scope == "users:reset-password":
			if !userHasPermission(user, PermissionUsersResetPassword) {
				return fmt.Errorf("insufficient permission for scope: %s", scope)
			}
		case strings.HasPrefix(scope, "messages:"):
		default:
			if !userHasAdminAccess(user) {
				return fmt.Errorf("insufficient permission for scope: %s", scope)
			}
		}
	}
	return nil
}

// apiTokenScopesSubset 判断 next 是否不超出 current 的权限范围。current 含 "*" 时
// 任意集合都是子集；next 含 "*" 而 current 没有即为扩权。
func apiTokenScopesSubset(next, current []string) bool {
	have := make(map[string]bool, len(current))
	for _, scope := range current {
		have[scope] = true
	}
	if have["*"] {
		return true
	}
	for _, scope := range next {
		if !have[scope] {
			return false
		}
	}
	return true
}

func sameAPITokenScopeSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, scope := range a {
		counts[scope]++
	}
	for _, scope := range b {
		counts[scope]--
		if counts[scope] < 0 {
			return false
		}
	}
	for _, n := range counts {
		if n != 0 {
			return false
		}
	}
	return true
}

func parseOptionalFutureTime(value string, now time.Time) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return nil, errors.New("expiresAt must be an RFC3339 timestamp")
	}
	t = t.UTC()
	if !t.After(now) {
		return nil, errors.New("expiresAt must be in the future")
	}
	return &t, nil
}
