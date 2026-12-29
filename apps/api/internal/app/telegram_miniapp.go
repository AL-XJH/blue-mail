package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// telegramMiniAppUser 是 initData 里 user 字段的常用部分。
type telegramMiniAppUser struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

const telegramMiniAppMaxAge = time.Hour

const telegramMiniAppEligible = "enabled=1 AND bot_token_ciphertext<>''"
const telegramMiniAppCandidatesSQL = `SELECT user_id,bot_token_ciphertext,chat_id
 FROM telegram_notification_settings WHERE ` + telegramMiniAppEligible + " AND chat_id=?"

// verifyTelegramInitData 按 Telegram 的签名规则校验 initData：
// secret_key = HMAC_SHA256("WebAppData", bot_token)，
// hash = HMAC_SHA256(secret_key, 按 key 排序后的 data_check_string)。
func verifyTelegramInitData(initData, botToken string, now time.Time) (telegramMiniAppUser, error) {
	var user telegramMiniAppUser
	values, err := url.ParseQuery(initData)
	if err != nil || values.Get("hash") == "" {
		return user, errors.New("invalid init data")
	}
	provided := strings.ToLower(values.Get("hash"))
	authDate, err := strconv.ParseInt(values.Get("auth_date"), 10, 64)
	if err != nil {
		return user, errors.New("missing auth_date")
	}
	if delta := now.Sub(time.Unix(authDate, 0)); delta > telegramMiniAppMaxAge || delta < -5*time.Minute {
		return user, errors.New("init data expired")
	}
	values.Del("hash")
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		lines = append(lines, key+"="+values.Get(key))
	}
	secret := hmac.New(sha256.New, []byte("WebAppData"))
	_, _ = secret.Write([]byte(botToken))
	mac := hmac.New(sha256.New, secret.Sum(nil))
	_, _ = mac.Write([]byte(strings.Join(lines, "\n")))
	sum := hex.EncodeToString(mac.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(sum), []byte(provided)) != 1 {
		return user, errors.New("init data signature mismatch")
	}
	raw := values.Get("user")
	if raw == "" {
		return user, errors.New("missing user")
	}
	if err := json.Unmarshal([]byte(raw), &user); err != nil || user.ID == 0 {
		return user, errors.New("invalid user")
	}
	return user, nil
}

// telegramInitDataUserID 只读取未验签的 user.id 用来缩小候选范围；真正的身份
// 仍然由 verifyTelegramInitData 的 HMAC 校验决定，不能据此放行。
func telegramInitDataUserID(initData string) (int64, bool) {
	values, err := url.ParseQuery(initData)
	if err != nil {
		return 0, false
	}
	var user telegramMiniAppUser
	if err := json.Unmarshal([]byte(values.Get("user")), &user); err != nil || user.ID == 0 {
		return 0, false
	}
	return user.ID, true
}

func telegramInitDataDigest(initData string) string {
	values, err := url.ParseQuery(initData)
	if err != nil {
		sum := sha256.Sum256([]byte(initData))
		return hex.EncodeToString(sum[:])
	}
	values.Del("hash")
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		lines = append(lines, key+"="+values.Get(key))
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// handleTelegramMiniAppSession 用 Mini App 的 initData 换一个本系统的会话 Cookie。
// 只接受私聊绑定（settings.chat_id == Telegram user id）的账号。
func (a *App) handleTelegramMiniAppSession(w http.ResponseWriter, r *http.Request) {
	if !a.config().TelegramMiniAppEnabled {
		respondError(w, http.StatusForbidden, "Telegram Mini App 已被管理员关闭")
		return
	}
	var req struct {
		InitData string `json:"initData"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || strings.TrimSpace(req.InitData) == "" {
		badRequest(w, errors.New("missing initData"))
		return
	}
	clientIP := r.RemoteAddr
	if retryAfter, err := a.checkLoginRateLimit(r.Context(), "", clientIP); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to check rate limit")
		return
	} else if retryAfter > 0 {
		respondLoginRateLimited(w, retryAfter)
		return
	}
	fail := func(message string) {
		_, _ = a.recordLoginFailure(context.WithoutCancel(r.Context()), "", clientIP)
		respondError(w, http.StatusUnauthorized, message)
	}
	telegramUserID, ok := telegramInitDataUserID(req.InitData)
	if !ok {
		fail("Telegram 账号未绑定或 initData 无效")
		return
	}
	// chat_id 与 Telegram 用户 ID 相同，先按 chat_id 缩小范围，避免每次请求
	// 解密全库所有用户的 bot token。
	rows, err := a.db.QueryContext(r.Context(), telegramMiniAppCandidatesSQL, strconv.FormatInt(telegramUserID, 10))
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load Telegram settings")
		return
	}
	type candidate struct {
		userID     string
		ciphertext string
		chatID     string
	}
	candidates := []candidate{}
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.userID, &item.ciphertext, &item.chatID); err != nil {
			a.log.Warn("failed to scan telegram miniapp candidate", "error", err)
			continue
		}
		candidates = append(candidates, item)
	}
	rowsErr := rows.Err()
	_ = rows.Close()
	if rowsErr != nil {
		// 迭代中断时候选不完整，不能据此判定「未绑定」（BUG-029）。
		a.log.Warn("failed to iterate telegram miniapp candidates", "error", rowsErr)
		respondError(w, http.StatusInternalServerError, "failed to load Telegram settings")
		return
	}

	for _, item := range candidates {
		token, err := a.decryptNotificationSecret(item.ciphertext)
		if err != nil {
			continue
		}
		user, err := verifyTelegramInitData(req.InitData, token, a.now())
		if err != nil {
			continue
		}
		if strings.TrimSpace(item.chatID) != strconv.FormatInt(user.ID, 10) {
			continue
		}
		account, err := a.userByID(r.Context(), item.userID)
		if err != nil || account.Disabled {
			respondError(w, http.StatusForbidden, "account disabled")
			return
		}
		// Mini App 的 initData 里没有 TOTP；已开启两步验证的账号必须走密码登录，
		// 不能用机器人侧的签名直接绕过第二因素。
		if account.TwoFactorEnabled {
			respondError(w, http.StatusForbidden, "该账号已开启两步验证，请使用密码登录")
			return
		}
		digest := telegramInitDataDigest(req.InitData)
		now := a.now().UTC()
		// 一条 initData 只能换一次会话，防止截获后在有效期内反复重放。
		if _, err := a.db.ExecContext(r.Context(), `DELETE FROM telegram_miniapp_replays WHERE created_at<?`, queueTimestamp(now.Add(-2*telegramMiniAppMaxAge))); err != nil {
			a.log.Warn("failed to prune telegram miniapp replay cache", "error", err)
		}
		if _, err := a.db.ExecContext(r.Context(), `INSERT INTO telegram_miniapp_replays(token_hash,created_at) VALUES(?,?)`, digest, queueTimestamp(now)); err != nil {
			if isUniqueViolation(err) {
				respondError(w, http.StatusUnauthorized, "initData 已使用，请重新打开 Mini App")
				return
			}
			a.log.Warn("failed to record telegram miniapp replay", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to record login attempt")
			return
		}
		if err := a.issueSession(w, r, account.ID); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to create session")
			return
		}
		a.auditAdminLogin(r, account, "telegram")
		respondJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"user": map[string]any{"id": account.ID, "email": account.Email, "displayName": account.DisplayName},
		})
		return
	}
	fail("Telegram 账号未绑定或 initData 无效")
}
