package app

import (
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
	rows, err := a.db.QueryContext(r.Context(), `SELECT user_id,bot_token_ciphertext,chat_id
		FROM telegram_notification_settings WHERE enabled=1 AND bot_token_ciphertext<>''`)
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
		if err := a.issueSession(w, r, account.ID); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to create session")
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"user": map[string]any{"id": account.ID, "email": account.Email, "displayName": account.DisplayName},
		})
		return
	}
	respondError(w, http.StatusUnauthorized, "Telegram 账号未绑定或 initData 无效")
}
