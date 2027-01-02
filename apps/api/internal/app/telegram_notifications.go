package app

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

const (
	defaultTelegramAPIBaseURL        = "https://api.telegram.org"
	telegramNotificationMaxAttempts  = 10
	telegramNotificationTestCooldown = 10 * time.Second
	// 手动重推同一封邮件的最小间隔，避免重复请求堆积 outbox、连续外发。
	telegramNotificationManualCooldown = 10 * time.Second
	// 推送总长度（消息头 + 正文 + 时间）最多 200 字；超出部分截断。
	telegramNotificationTextBudget = 200
	// 推送里正文引用块最多显示 12 行；第 13 行固定是省略号。
	telegramBodyMaxLines = 12
	// 引用块按显示列宽折行：中文/全角算 2 列，英文算 1 列。32 列约等于
	// 手机 Telegram 气泡里的 16 个汉字或 32 个英文字符；先折行再数行，
	// 才能真的限制用户看到的行数，而不是只数正文里的换行符。
	telegramBodyLineMaxColumns = 32
	// 正文按可见字符分页，给标题、发件人、时间和页码留出空间。
	telegramPreviewBodyMaxRunes = 3000
	// 只留一个省略号：后面没有可点的地方，写「完整内容请点打开邮件」是废话。
	telegramTruncatedHint = "…"
	// 旧版纯文本卡片里分隔标题与正文的那一行。
	telegramCardDivider = "-----------"
)

var (
	telegramBotTokenPattern = regexp.MustCompile(`^[0-9]{5,20}:[A-Za-z0-9_-]{20,100}$`)
	telegramChatIDPattern   = regexp.MustCompile(`^(?:-?[0-9]{1,20}|@[A-Za-z0-9_]{5,32})$`)
	telegramHTMLTagPattern  = regexp.MustCompile(`<[^>]*>`)
)

type TelegramSettings struct {
	Available       bool       `json:"available"`
	Configured      bool       `json:"configured"`
	TokenSet        bool       `json:"tokenSet"`
	BotUsername     string     `json:"botUsername"`
	ChatID          string     `json:"chatId"`
	Enabled         bool       `json:"enabled"`
	LastDeliveredAt *time.Time `json:"lastDeliveredAt,omitempty"`
	LastError       string     `json:"lastError,omitempty"`
}

type telegramSettingsRecord struct {
	UserID             string
	BotTokenCiphertext string
	BotUsername        string
	ChatID             string
	Enabled            bool
	lastTestAt         string // 保留数据库原值，申请测试冷却期时作并发校验。
	LastDeliveredAt    time.Time
	LastError          string
	// WebhookSecret 是 Telegram 回调地址里的随机串，同时作为 secret_token 校验头。
	WebhookSecret string
}

type telegramNotificationPayload struct {
	Text string `json:"text"`
	// Parts 是整封邮件拆出来的多条消息（按顺序发）。为空时退回发 Text。
	Parts []string `json:"parts,omitempty"`
	// 已投递的译文卡片供「返回」还原，原始主题和全文仍供展开和摘要使用。
	TranslatedCard string `json:"translatedCard,omitempty"`
	URL            string `json:"url,omitempty"`
	// Code 是识别出的验证码，仅用于给消息挂「复制验证码」按钮。
	Code string `json:"code,omitempty"`
	// 下面四个是原文，发送前如果判定为外文会在 worker 里翻成中文重新拼 Parts。
	// 存原文而不是只存译文：翻译失败还能退回原文发，重试也不用重新收信。
	Subject string `json:"subject,omitempty"`
	Body    string `json:"body,omitempty"`
	Mailbox string `json:"mailbox,omitempty"`
	From    string `json:"from,omitempty"`
	// FromAddress 是发件人原始地址，卡片里显示成「名字 <地址>」。
	FromAddress string `json:"fromAddress,omitempty"`
	// SentAt 是收信时间（RFC3339Nano），用来在消息末尾显示「01/02 15:04」。
	SentAt string `json:"sentAt,omitempty"`
}

type telegramAPIResponse struct {
	OK          bool   `json:"ok"`
	Description string `json:"description"`
	// result 既可能是对象（sendMessage/getMe），也可能是 true（setWebhook/
	// setChatMenuButton）；用 RawMessage 接住，按方法各取所需。
	Result     json.RawMessage `json:"result"`
	Parameters struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

func (r telegramAPIResponse) resultTarget(chatID string) (string, int64) {
	var value struct {
		MessageID int64        `json:"message_id"`
		Chat      telegramChat `json:"chat"`
	}
	_ = json.Unmarshal(r.Result, &value)
	// sendMessage 接受 @用户名，后续回调和回复使用的是数字 chat.id。
	if value.Chat.ID != 0 {
		chatID = strconv.FormatInt(value.Chat.ID, 10)
	}
	return chatID, value.MessageID
}

func (r telegramAPIResponse) resultUsername() string {
	var value struct {
		Username string `json:"username"`
	}
	_ = json.Unmarshal(r.Result, &value)
	return value.Username
}

type telegramDeliveryError struct {
	message    string
	retryAfter time.Duration
	permanent  bool
}

func (e *telegramDeliveryError) Error() string { return e.message }

func (a *App) handleGetTelegramSettings(w http.ResponseWriter, r *http.Request) {
	item, err := a.telegramSettingsSnapshot(r.Context(), currentUser(r).ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load Telegram settings")
		return
	}
	respondJSON(w, http.StatusOK, item)
}

func (a *App) handleSaveTelegramSettings(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		respondError(w, http.StatusServiceUnavailable, "Telegram notifications are not available")
		return
	}
	user := currentUser(r)
	var req struct {
		BotToken        string `json:"botToken"`
		ChatID          string `json:"chatId"`
		Enabled         bool   `json:"enabled"`
		CurrentPassword string `json:"currentPassword"`
		TwoFactorCode   string `json:"twoFactorCode"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	chatID := strings.TrimSpace(req.ChatID)
	if !telegramChatIDPattern.MatchString(chatID) {
		badRequest(w, errors.New("invalid Telegram chat ID"))
		return
	}
	existing, err := a.telegramSettingsRecord(r.Context(), user.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusInternalServerError, "failed to load Telegram settings")
		return
	}
	// 建立或改指「把邮件持续外发到第三方」的通道，跟改密/2FA/API token 同级：
	// 光有会话不足以证明是本人。只停用（enabled 由真变假且目标没动）保持免密，
	// 否则发现通道被人改掉时无法第一时间掐断。
	targetChanged := strings.TrimSpace(req.BotToken) != "" || chatID != existing.ChatID
	if targetChanged || (req.Enabled && !existing.Enabled) {
		if err := a.verifyLinuxDoReauthentication(r.Context(), user.ID, req.CurrentPassword, req.TwoFactorCode, r.RemoteAddr); err != nil {
			switch {
			case errors.Is(err, errReauthRateLimited):
				respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			case errors.Is(err, errLinuxDoInvalidCredentials):
				respondError(w, http.StatusUnauthorized, "密码或双因素验证码错误")
			default:
				a.log.Warn("failed to verify telegram reauthentication", "error", err)
				respondError(w, http.StatusInternalServerError, "验证失败，请稍后重试")
			}
			return
		}
	}
	token := strings.TrimSpace(req.BotToken)
	ciphertext := existing.BotTokenCiphertext
	if token == "" {
		if ciphertext == "" {
			badRequest(w, errors.New("Telegram bot token is required"))
			return
		}
		token, err = a.decryptNotificationSecret(ciphertext)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to read Telegram credentials")
			return
		}
	} else {
		if !telegramBotTokenPattern.MatchString(token) {
			badRequest(w, errors.New("invalid Telegram bot token"))
			return
		}
		ciphertext, err = a.encryptNotificationSecret(token)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to protect Telegram credentials")
			return
		}
	}
	botUsername := existing.BotUsername
	if req.Enabled || strings.TrimSpace(req.BotToken) != "" || existing.BotTokenCiphertext == "" {
		botUsername, err = a.lookupTelegramBot(r.Context(), token)
		if err != nil {
			respondError(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	// 决策2-4：库里只存 sha256:<hex>。启用时每次保存都轮换新 secret 并重新
	// setWebhook（明文只在本次请求内存中出现，之后不可回读）；停用时保留
	// 原值，若仍是历史明文则顺手哈希。
	webhookSecret := ""
	storedWebhookSecret := strings.TrimSpace(existing.WebhookSecret)
	if req.Enabled {
		webhookSecret = randomToken()
		storedWebhookSecret = hashTelegramWebhookSecret(webhookSecret)
	} else if storedWebhookSecret != "" && !telegramWebhookSecretHashed(storedWebhookSecret) {
		storedWebhookSecret = hashTelegramWebhookSecret(storedWebhookSecret)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save Telegram settings")
		return
	}
	defer tx.Rollback()
	// 重新认证和 getMe 都在事务外。只允许写回验证时的绑定，防止旧请求
	// 在停用或删除后免密重新启用。投递进度会改 updated_at，不能拿它当配置版本。
	var result sql.Result
	if existing.UserID == "" {
		result, err = tx.ExecContext(r.Context(), `INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,bot_username,chat_id,enabled,last_error,webhook_secret,created_at,updated_at)
            VALUES(?,?,?,?,?,'',?,?,?) ON CONFLICT(user_id) DO NOTHING`,
			user.ID, ciphertext, botUsername, chatID, boolInt(req.Enabled), storedWebhookSecret, now, now)
	} else {
		result, err = tx.ExecContext(r.Context(), `UPDATE telegram_notification_settings
            SET bot_token_ciphertext=?,bot_username=?,chat_id=?,enabled=?,last_error='',webhook_secret=?,updated_at=?
            WHERE user_id=? AND bot_token_ciphertext=? AND chat_id=? AND enabled=? AND webhook_secret=?`,
			ciphertext, botUsername, chatID, boolInt(req.Enabled), storedWebhookSecret, now,
			user.ID, existing.BotTokenCiphertext, existing.ChatID, boolInt(existing.Enabled), existing.WebhookSecret)
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save Telegram settings")
		return
	}
	if changed, err := result.RowsAffected(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save Telegram settings")
		return
	} else if changed != 1 {
		respondError(w, http.StatusConflict, "Telegram settings changed; reload before saving")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM telegram_notification_outbox WHERE user_id=? AND delivered_at IS NULL`, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reset pending Telegram notifications")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save Telegram settings")
		return
	}
	a.log.Info("telegram notification settings updated", "user_id", user.ID,
		"enabled", req.Enabled, "target_changed", targetChanged, "client_ip", r.RemoteAddr)
	// 注册回调地址失败不影响推送本身，只影响预览/摘要/回复按钮；记日志便于排查。
	if req.Enabled {
		if err := a.setTelegramWebhook(r.Context(), token, webhookSecret); err != nil {
			a.log.Warn("failed to register Telegram webhook", "error", err)
		}
		if err := a.setTelegramMenuButton(r.Context(), token); err != nil {
			a.log.Warn("failed to set Telegram menu button", "error", err)
		}
	}
	item, err := a.telegramSettingsSnapshot(r.Context(), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load Telegram settings")
		return
	}
	respondJSON(w, http.StatusOK, item)
}

func (a *App) handleDeleteTelegramSettings(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete Telegram settings")
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM telegram_notification_outbox WHERE user_id=? AND delivered_at IS NULL`, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete Telegram settings")
		return
	}
	result, err := tx.ExecContext(r.Context(), `DELETE FROM telegram_notification_settings WHERE user_id=?`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete Telegram settings")
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		respondError(w, http.StatusNotFound, "Telegram settings not found")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete Telegram settings")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleTestTelegramSettings(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		respondError(w, http.StatusServiceUnavailable, "Telegram notifications are not available")
		return
	}
	user := currentUser(r)
	settings, err := a.telegramSettingsRecord(r.Context(), user.ID)
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "Telegram settings not found")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load Telegram settings")
		return
	}
	// 旧时间戳为变宽 RFC3339Nano，按字典序比较可能提前放行整秒边界上的请求。
	checkCooldown := func(last string, now time.Time) bool {
		wait := parseTime(last).Add(telegramNotificationTestCooldown).Sub(now)
		if wait <= 0 {
			return false
		}
		w.Header().Set("Retry-After", strconv.FormatInt(int64((wait-1)/time.Second)+1, 10))
		respondError(w, http.StatusTooManyRequests, "please wait before testing Telegram again")
		return true
	}
	now := a.now().UTC()
	if checkCooldown(settings.lastTestAt, now) {
		return
	}
	nowText := queueTimestamp(now)
	// 申请冷却期和保存回执都必须匹配同一次绑定、同一次测试。
	const guard = ` WHERE user_id=? AND bot_token_ciphertext=? AND chat_id=? AND enabled=? AND webhook_secret=? AND COALESCE(last_test_at,'')=?`
	result, err := a.db.ExecContext(r.Context(), `UPDATE telegram_notification_settings SET last_test_at=?,updated_at=?`+guard,
		nowText, nowText, user.ID, settings.BotTokenCiphertext, settings.ChatID, boolInt(settings.Enabled), settings.WebhookSecret, settings.lastTestAt)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to test Telegram settings")
		return
	}
	if affected, err := result.RowsAffected(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to test Telegram settings")
		return
	} else if affected == 0 {
		current, err := a.telegramSettingsRecord(r.Context(), user.ID)
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "Telegram settings not found")
		} else if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to test Telegram settings")
		} else if !checkCooldown(current.lastTestAt, a.now().UTC()) {
			respondError(w, http.StatusConflict, "Telegram settings changed; reload before testing")
		}
		return
	}
	sendErr := a.deliverTelegramMessage(r.Context(), settings, telegramNotificationPayload{Text: ProductName + " Telegram 通知测试成功。"}, "", "", 0)
	stamp := a.now().UTC().Format(time.RFC3339Nano)
	var lastError string
	if sendErr != nil {
		lastError = truncateWebhookError(sendErr.Error())
	}
	_, _ = a.db.ExecContext(r.Context(), `UPDATE telegram_notification_settings SET last_error=?,updated_at=?,
 last_delivered_at=CASE WHEN ? THEN ? ELSE last_delivered_at END`+guard,
		lastError, stamp, sendErr == nil, stamp, user.ID, settings.BotTokenCiphertext, settings.ChatID, boolInt(settings.Enabled), settings.WebhookSecret, nowText)
	if sendErr != nil {
		respondError(w, http.StatusBadGateway, sendErr.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleResendTelegramNotification 手动把某一封已有邮件重新推进 Telegram 队列。
// 只允许邮箱主人、且具备收件规则权限；事件 key 用一次性 ruleID，避免与原
// 规则已经发过的 outbox 行冲突。
func (a *App) handleResendTelegramNotification(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		respondError(w, http.StatusServiceUnavailable, "Telegram notifications are not available")
		return
	}
	user := currentUser(r)
	messageID := strings.TrimSpace(chi.URLParam(r, "id"))
	if messageID == "" {
		badRequest(w, errors.New("message id is required"))
		return
	}
	var mailboxID string
	err := a.db.QueryRowContext(r.Context(), `SELECT m.mailbox_id FROM messages m
		JOIN mailboxes mb ON mb.id=m.mailbox_id
		WHERE m.id=? AND mb.user_id=?`, messageID, user.ID).Scan(&mailboxID)
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load message")
		return
	}
	now := a.now().UTC()
	checkCooldown := func(at time.Time) bool {
		wait, err := a.telegramManualCooldownRemaining(r.Context(), user.ID, messageID, at)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to enqueue Telegram notification")
			return true
		}
		if wait <= 0 {
			return false
		}
		w.Header().Set("Retry-After", strconv.FormatInt(int64((wait-1)/time.Second)+1, 10))
		respondError(w, http.StatusTooManyRequests, "please wait before sending this Telegram notification again")
		return true
	}
	if checkCooldown(now) {
		return
	}
	// 同一个 10 秒窗口内使用固定 ruleID，event_key 唯一约束会挡住并发重复请求。
	manualRuleID := "manual:" + now.Truncate(telegramNotificationManualCooldown).Format("20060102150405")
	enqueued, err := a.enqueueTelegramNotification(r.Context(), user.ID, mailboxID, messageID, manualRuleID, true)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to enqueue Telegram notification")
		return
	}
	if !enqueued {
		// 并发请求可能在首次检查之后已经成功入队，优先返回实际等待时间。
		if checkCooldown(a.now().UTC()) {
			return
		}
		// 没有权限或未配置时不会写 outbox，不能回成功让用户以为已经推送。
		respondError(w, http.StatusConflict, "Telegram notification was not queued; check notification settings and mail permissions")
		return
	}
	respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

const telegramNotificationRecentQuery = `SELECT created_at FROM telegram_notification_outbox
 WHERE user_id=? AND message_id=? AND created_at>? ORDER BY created_at DESC LIMIT 1`

// 按用户、邮件和定宽 UTC 时间查找。多条规则同时命中时，以最近一次入队为准。
func (a *App) telegramManualCooldownRemaining(ctx context.Context, userID, messageID string, now time.Time) (time.Duration, error) {
	var created string
	cutoff := now.Add(-telegramNotificationManualCooldown)
	err := a.db.QueryRowContext(ctx, telegramNotificationRecentQuery, userID, messageID, queueTimestamp(cutoff)).Scan(&created)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	queuedAt, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return 0, err
	}
	return queuedAt.Sub(cutoff), nil
}

func (a *App) telegramSettingsSnapshot(ctx context.Context, userID string) (TelegramSettings, error) {
	out := TelegramSettings{Available: strings.TrimSpace(a.config().NotificationSecretKey) != ""}
	record, err := a.telegramSettingsRecord(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return TelegramSettings{}, err
	}
	out.Configured = record.BotTokenCiphertext != "" && record.ChatID != ""
	out.TokenSet = record.BotTokenCiphertext != ""
	out.BotUsername = record.BotUsername
	out.ChatID = record.ChatID
	out.Enabled = record.Enabled
	if !record.LastDeliveredAt.IsZero() {
		value := record.LastDeliveredAt
		out.LastDeliveredAt = &value
	}
	out.LastError = record.LastError
	return out, nil
}

func (a *App) telegramSettingsRecord(ctx context.Context, userID string) (telegramSettingsRecord, error) {
	var item telegramSettingsRecord
	var enabled int
	var lastDelivered sql.NullString
	err := a.db.QueryRowContext(ctx, `SELECT user_id,bot_token_ciphertext,bot_username,chat_id,enabled,COALESCE(last_test_at,''),last_delivered_at,last_error,webhook_secret
		FROM telegram_notification_settings WHERE user_id=?`, userID).
		Scan(&item.UserID, &item.BotTokenCiphertext, &item.BotUsername, &item.ChatID, &enabled, &item.lastTestAt, &lastDelivered, &item.LastError, &item.WebhookSecret)
	item.Enabled = intBool(enabled)
	if lastDelivered.Valid {
		item.LastDeliveredAt = parseTime(lastDelivered.String)
	}
	return item, err
}

func (a *App) telegramConfiguredForUser(ctx context.Context, userID string) (bool, error) {
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		return false, nil
	}
	var count int
	err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM telegram_notification_settings WHERE user_id=? AND enabled=1 AND bot_token_ciphertext<>'' AND chat_id<>''`, userID).Scan(&count)
	return count > 0, err
}

// telegramNotificationTooOld 判断这封信是不是「补同步进来的旧邮件」。
// 0 表示不限制；时间解析不出来时按新邮件处理，宁可多推一条也不吞掉。
func (a *App) telegramNotificationTooOld(receivedAt string) bool {
	return a.ruleDeliveryTooOld(parseTime(receivedAt))
}

// enqueueTelegramNotification 返回是否真的写入了 outbox；权限被收回、未配置、旧邮件等跳过场景返回 false。
func (a *App) enqueueTelegramNotification(ctx context.Context, userID, mailboxID, messageID, ruleID string, force bool) (bool, error) {
	// 规则保存后权限可能被收回：每次发送前重新校验，不能只看规则还在不在。
	user, err := a.userByID(ctx, userID)
	if err != nil {
		return false, err
	}
	if !canReceiveTelegramMail(user) {
		return false, nil
	}
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		return false, nil
	}
	// 随设置预检查事件键和收件时间，避免为重复事件或历史邮件加载正文、生成卡片。
	// 并发入队仍由 INSERT 的唯一约束裁决。
	eventKey := "telegram:" + ruleID + ":" + messageID
	var settings telegramSettingsRecord
	var receivedAt string
	err = a.db.QueryRowContext(ctx, `SELECT s.bot_token_ciphertext,s.chat_id,s.webhook_secret,
        COALESCE((SELECT m.received_at FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id
            WHERE m.id=? AND m.mailbox_id=? AND mb.user_id=s.user_id),'')
        FROM telegram_notification_settings s WHERE s.user_id=? AND s.enabled=1 AND s.bot_token_ciphertext<>'' AND s.chat_id<>''
        AND NOT EXISTS (SELECT 1 FROM telegram_notification_outbox WHERE event_key=?)`,
		messageID, mailboxID, userID, eventKey).Scan(&settings.BotTokenCiphertext, &settings.ChatID, &settings.WebhookSecret, &receivedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !force && a.telegramNotificationTooOld(receivedAt) {
		return false, nil
	}
	// 正文与外部账号深链取自同一快照，仍须按当前邮箱归属和域状态复核。
	var mailboxAddress, fromAddress, fromName, subject, snippet, bodyText, bodyHTML, externalAccountID string
	err = a.db.QueryRowContext(ctx, `SELECT mb.address,m.from_addr,COALESCE(m.from_name,''),m.subject,m.snippet,COALESCE(m.body_text,''),COALESCE(m.body_html,''),COALESCE(m.received_at,''),
        COALESCE((SELECT em.account_id FROM external_imap_messages em WHERE em.local_message_id=m.id LIMIT 1),'')
		FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id JOIN domains d ON d.id=mb.domain_id
        WHERE m.id=? AND m.mailbox_id=? AND mb.user_id=? AND mb.status='active' AND d.status='active'`, messageID, mailboxID, userID).
		Scan(&mailboxAddress, &fromAddress, &fromName, &subject, &snippet, &bodyText, &bodyHTML, &receivedAt, &externalAccountID)
	if err != nil {
		return false, err
	}
	// 外部 IMAP 首次同步、Maildir 补扫会把几周前的旧邮件整批导进来。这些不是
	// 「新到的信」，推 Telegram 只会刷屏；按到达时间拦掉，手动重推不受限。
	if !force && a.telegramNotificationTooOld(receivedAt) {
		return false, nil
	}
	// 验证码常在第 2、3 才出现，摘要里没有，所以正文一起扫。
	code := extractVerificationCode(subject, bodyText)
	// 直接推整封正文：纯文本优先，纯 HTML 邮件先转成可读文本。
	body := emailPlainBodyWithLayout(bodyText, bodyHTML, snippet, true)
	fromLabel := telegramCleanLine(fromName, "")
	if fromLabel == "" {
		fromLabel = telegramDisplayName(fromAddress)
	}
	actionURL := a.telegramMessageURLFor(mailboxID, messageID, externalAccountID)
	parts := telegramMessagePartsFor(telegramMessageContent{
		From:        fromLabel,
		FromAddress: fromAddress,
		Subject:     subject,
		Body:        body,
		Mailbox:     mailboxAddress,
		ReceivedAt:  receivedAt,
		Budget:      telegramNotificationTextBudget,
	})
	payload := telegramNotificationPayload{
		Text:        parts[0],
		Parts:       parts,
		URL:         actionURL,
		Code:        code,
		Subject:     subject,
		Body:        body,
		Mailbox:     mailboxAddress,
		From:        fromLabel,
		FromAddress: fromAddress,
		SentAt:      receivedAt,
	}
	at := a.now().UTC()
	now := queueTimestamp(at)
	// 保存设置会清空待发通知。若组装正文期间绑定已变，不能在清理后又把旧邮件排给新目标。
	// 同一目标重新启用也会轮换 webhook_secret，正常投递进度则只会改变 updated_at 等字段。
	query := `INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
   SELECT ?,?,?,?,?,?,?,?,?,? FROM telegram_notification_settings
   WHERE user_id=? AND enabled=1 AND bot_token_ciphertext=? AND chat_id=? AND webhook_secret=?`
	args := []any{newID("tgn"), eventKey, userID, mailboxID, messageID, ruleID, jsonEncode(payload), now, now, now,
		userID, settings.BotTokenCiphertext, settings.ChatID, settings.WebhookSecret}
	if force {
		// 两次手动请求可能跨过固定 ruleID 的窗口边界。SQLite 在同一写语句内
		// 再检查滚动冷却期，避免两者通过预检后各排入一条通知。
		query += " AND NOT EXISTS (" + telegramNotificationRecentQuery + ")"
		args = append(args, userID, messageID, queueTimestamp(at.Add(-telegramNotificationManualCooldown)))
	}
	result, err := a.db.ExecContext(ctx, insertIgnoreSQL(a.config().DBDriver, query, "(event_key)"), args...)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// telegramCleanLine 把多行/多空格压成一行，空值用 fallback。
func telegramCleanLine(value, fallback string) string {
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	if value == "" {
		return fallback
	}
	return value
}

// telegramDisplayName 处理历史混合字段和地址回退。只有完整邮箱才作为地址
// 处理，显示名中的独立 @ 保持原样；已拆分的名称直接用 telegramCleanLine。
func telegramDisplayName(from string) string {
	value := telegramCleanLine(from, "")
	if address, err := mail.ParseAddress(value); err == nil {
		if address.Name != "" {
			return telegramCleanLine(address.Name, "未知发件人")
		}
		local, _, _ := strings.Cut(address.Address, "@")
		return telegramCleanLine(local, "未知发件人")
	}
	// 兼容旧的 "Name email@example.com" 形式，单独的 @ 不是邮箱。
	fields := strings.Fields(value)
	for i, field := range fields {
		if !strings.Contains(field, "@") {
			continue
		}
		address, err := mail.ParseAddress(field)
		if err != nil {
			continue
		}
		if i > 0 {
			return telegramCleanLine(strings.Trim(strings.Join(fields[:i], " "), `"'`), "未知发件人")
		}
		local, _, _ := strings.Cut(address.Address, "@")
		return telegramCleanLine(local, "未知发件人")
	}
	return telegramCleanLine(strings.Trim(value, `"'`), "未知发件人")
}

// telegramReceivedStamp 收信时间：固定写绝对时间「12/04 17:41」。
// 不用「今天」这种相对说法——消息留在聊天里，第二天再看就是错的。
// 时间按 BLUE_MAIL_RULE_TIMEZONE 折算，和规则里的日期条件保持同一个时区。
func telegramReceivedStamp(receivedAt string) string {
	received := parseTime(strings.TrimSpace(receivedAt))
	if received.IsZero() {
		return ""
	}
	return received.In(ruleDateLocation()).Format("01/02 15:04")
}

// 只扫描需要的前缀，在 UTF-8 字符边界切开，长正文的剩余部分无需复制。
func splitTelegramRunes(value string, limit int) (string, string) {
	for i := range value {
		if limit == 0 {
			return value[:i], value[i:]
		}
		limit--
	}
	return value, ""
}

// telegramTruncateRunes 按可见字符数截断，超出时补省略号。
func telegramTruncateRunes(value string, max int) string {
	if max <= 0 {
		return value
	}
	prefix, tail := splitTelegramRunes(value, max)
	if tail == "" {
		return value
	}
	return strings.TrimSpace(prefix) + "…"
}

// telegramCardText 是历史 outbox 的纯文本回退卡片：旧 payload 只有 Text 时
// 仍能拼出可读内容。新推送不再用它，改走 telegramCardHTML。
// 版式取自 mail2telegram：标题、分隔线、From/To/Date 三行。
func telegramCardText(subject, from, fromAddress, mailbox, receivedAt string) string {
	// 主题再长也不能撑破 Telegram 4096 上限，卡片本身就要能独立发出去。
	lines := []string{telegramTruncateRunes(telegramCleanLine(subject, "(无主题)"), 180), telegramCardDivider}
	sender := telegramTruncateRunes(telegramCleanLine(from, "未知发件人"), 80)
	if address := strings.TrimSpace(fromAddress); address != "" && !strings.Contains(sender, address) {
		sender += " <" + address + ">"
	}
	lines = append(lines, "From\t:\t"+sender)
	if to := strings.TrimSpace(mailbox); to != "" {
		lines = append(lines, "To\t\t:\t"+to)
	}
	if stamp := telegramReceivedStamp(receivedAt); stamp != "" {
		lines = append(lines, "Date\t:\t"+stamp)
	}
	return strings.Join(lines, "\n")
}

// telegramMessageContent 一条推送要显示的全部内容。
type telegramMessageContent struct {
	From        string
	FromAddress string
	Subject     string
	Body        string
	Mailbox     string
	ReceivedAt  string
	Budget      int
}

// telegramMessagePartsFor 目前固定只发一条卡片；保留 Parts 结构是为了重试时
// 仍能按段记账，不排除以后把超长邮件再拆段。
func telegramMessagePartsFor(content telegramMessageContent) []string {
	return []string{telegramCardHTML(content, false)}
}

// telegramCardHTML 拼推送卡片：主题、发件人、最多 12 行正文引用、时间。
// 正文只截行数不截整封，用户点「展开」时再看全文。
func telegramCardHTML(content telegramMessageContent, full bool) string {
	subject := telegramTruncateRunes(telegramCleanLine(content.Subject, "(无主题)"), 180)
	// 卡片只显示发件人展示名：完整地址在手机窄屏上会折成好几行，把主题和正文
	// 挤下去，用户看到的就只剩一长串地址。地址仍保留在 payload 里供回复/排查。
	sender := telegramCleanLine(content.From, "")
	if sender == "" {
		sender = telegramDisplayName(content.FromAddress)
	} else if strings.TrimSpace(content.FromAddress) == "" {
		// 历史 payload 可能只保留了名称与邮箱混合的 From 字段。
		sender = telegramDisplayName(sender)
	}
	sender = telegramTruncateRunes(sender, 80)
	text := "<b>" + telegramEscapeText(subject) + "</b>\n" + telegramEscapeText(sender)
	if body := telegramBodyHTML(content.Body, full); body != "" {
		tag := "blockquote"
		if full && (strings.ContainsRune(content.Body, '\t') || strings.Contains(content.Body, "  ")) {
			tag = "pre"
		}
		text += "\n\n<" + tag + ">" + body + "</" + tag + ">"
	}
	if stamp := telegramReceivedStamp(content.ReceivedAt); stamp != "" {
		text += "\n<i>" + telegramEscapeText(stamp) + "</i>"
	}
	return text
}

// telegramLooksLikeHTML 只把新版卡片按 HTML 发；旧 outbox 里的纯文本卡片
// 不能被当成 HTML 解析，否则主题里的 & < 会整条发送失败。
func telegramLooksLikeHTML(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "<b>") && strings.Contains(text, "</b>")
}

// 展开时传入已经分页的正文。紧凑卡片一般最多 12 行，单个长 URL
// 可能独占整张卡片，仍需在 HTML 转义之前限制可见字数。
func telegramBodyHTML(body string, full bool) string {
	if strings.TrimSpace(body) == "" {
		return ""
	}
	takeChunk := takeTelegramFullChunk
	if !full {
		lines, truncated := telegramWrapBody(body, telegramBodyLineMaxColumns, telegramBodyMaxLines)
		if truncated {
			lines = append(lines, telegramTruncatedHint)
		}
		body = strings.Join(lines, "\n")
		takeChunk = takeTelegramChunk
	}
	chunk, rest := takeChunk(body)
	if rest != "" {
		chunk += "\n" + telegramTruncatedHint
	}
	return telegramChunkHTML(chunk)
}

// 折行时按需处理空白，避免为了 12 行预览把整封信再次 normalizePlainBody。
// 空行等到下一行有内容才写入，以便跳过首尾空行、重复空行和列表项前的空行。
func telegramWrapBody(body string, maxColumns, maxLines int) ([]string, bool) {
	maxColumns = max(maxColumns, 1)
	maxLines = max(maxLines, 1)
	lines := make([]string, 0, maxLines)
	used := 0
	blank := false
	for raw := range strings.SplitSeq(body, "\n") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			blank = true
			continue
		}
		if used == maxLines {
			return lines, true
		}
		if blank && used > 0 {
			rest, bullet := strings.CutPrefix(raw, "•")
			if !bullet || strings.TrimLeftFunc(rest, unicode.IsSpace) == rest {
				lines = append(lines, "")
				used++
			}
		}
		blank = false
		for text, cost := range telegramWrapLine(raw, maxColumns) {
			// 单个超长链接仍然保持完整，并占满整条卡片预算。
			cost = min(cost, maxLines)
			if used+cost > maxLines {
				return lines, true
			}
			lines = append(lines, text)
			used += cost
		}
	}
	return lines, false
}

// 按需返回折好的文本和显示行数。超长段落在预览用完时立即停止分词和折行。
func telegramWrapLine(line string, maxColumns int) iter.Seq2[string, int] {
	return func(yield func(string, int) bool) {
		var current strings.Builder
		width := 0
		flush := func() bool {
			if current.Len() == 0 {
				return true
			}
			ok := yield(current.String(), 1)
			current.Reset()
			width = 0
			return ok
		}
		for word := range strings.FieldsSeq(line) {
			if telegramIsLongURL(word) {
				cost := (telegramDisplayWidth(word) + maxColumns - 1) / maxColumns
				if !flush() || !yield(word, cost) {
					return
				}
				continue
			}
			for len(word) > 0 {
				chunk, columns := telegramWordPrefix(word, maxColumns)
				if current.Len() > 0 && width+1+columns > maxColumns && !flush() {
					return
				}
				if current.Len() > 0 {
					current.WriteByte(' ')
					width++
				}
				current.WriteString(chunk)
				width += columns
				word = word[len(chunk):]
				// 为标点提前换行时，剩余列数不能用来在同一词内补空格。
				if word != "" && !flush() {
					return
				}
			}
		}
		flush()
	}
}

func telegramIsLongURL(word string) bool {
	// HTML 转出的链接写作 (URL)，闭括号后可能紧跟正文标点。
	if strings.HasPrefix(word, "(") {
		end := strings.LastIndexByte(word, ')')
		if end < 0 {
			return false
		}
		word = word[1:end]
	}
	return len(word) >= 7 && strings.EqualFold(word[:7], "http://") || len(word) >= 8 && strings.EqualFold(word[:8], "https://")
}

// 优先在标点外侧换行，避免书名号落在行尾或句号单独占行。
// 连续标点找不到合适断点时仍按列宽折行，最少保留一个显示单元。
func telegramWordPrefix(word string, maxColumns int) (string, int) {
	width, cut, cutWidth := 0, 0, 0
	var prev rune
	for i := 0; i < len(word); {
		r, n, w := telegramDisplayCell(word[i:])
		if i > 0 {
			if !strings.ContainsRune("“‘（【《〈「『〔", prev) && !strings.ContainsRune("，。！？、：；”’）】》〉」』〕", r) {
				cut, cutWidth = i, width
			}
			if width+w > maxColumns {
				if cut > 0 {
					return word[:cut], cutWidth
				}
				return word[:i], width
			}
		}
		prev = r
		width += w
		i += n
	}
	return word, width
}

func telegramDisplayWidth(value string) int {
	width := 0
	for len(value) > 0 {
		_, n, w := telegramDisplayCell(value)
		width += w
		value = value[n:]
	}
	return width
}

// 预览按列估算宽度时把重音、肤色和常见的组合 emoji 留在同一行。
// 仅处理当前字符及紧跟的修饰符，不为整封邮件构造字符切片。
func telegramDisplayCell(text string) (first rune, size, width int) {
	first, size = utf8.DecodeRuneInString(text)
	width = telegramRuneColumns(first)
	if first >= 0x1f1e6 && first <= 0x1f1ff {
		if r, n := utf8.DecodeRuneInString(text[size:]); r >= 0x1f1e6 && r <= 0x1f1ff {
			return first, size + n, 2
		}
	}
	for size < len(text) && text[size] >= utf8.RuneSelf {
		r, n := utf8.DecodeRuneInString(text[size:])
		switch {
		case r == '\ufe0f':
			width = 2
		case r == '\u200d':
			next, extra := utf8.DecodeRuneInString(text[size+n:])
			width = max(width, telegramRuneColumns(next))
			n += extra
		case r >= 0x1f3fb && r <= 0x1f3ff, unicode.Is(unicode.M, r):
			// 附加符号不另占一列。
		default:
			return first, size, width
		}
		size += n
	}
	return first, size, width
}

// telegramRuneColumns 估算一个字符在手机 Telegram 气泡里占的列数。
// 东亚宽字符、假名、谚文和 emoji 算 2 列，其余算 1 列。
func telegramRuneColumns(r rune) int {
	if r == '	' {
		return 4
	}
	if r < 0x20 || r == 0x7f {
		return 0
	}
	if r >= 0x1100 && (r <= 0x115f || r == 0x2329 || r == 0x232a ||
		(r >= 0x2e80 && r <= 0xa4cf && r != 0x303f) ||
		(r >= 0xac00 && r <= 0xd7a3) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xfe10 && r <= 0xfe19) ||
		(r >= 0xfe30 && r <= 0xfe6f) ||
		(r >= 0xff00 && r <= 0xff60) ||
		(r >= 0xffe0 && r <= 0xffe6) ||
		(r >= 0x1f300 && r <= 0x1faff) ||
		(r >= 0x20000 && r <= 0x3fffd)) {
		return 2
	}
	return 1
}

// 分页保留完整显示单元，末尾五分之一内优先按空白分隔。使用原字符串的切片，
// 翻页时无需为整封信分配 []rune 或保存其他页。
func takeTelegramChunk(value string) (string, string) {
	return takeTelegramTextChunk(value, false)
}

func takeTelegramFullChunk(value string) (string, string) {
	return takeTelegramTextChunk(value, true)
}

func takeTelegramTextChunk(value string, preserveLayout bool) (string, string) {
	count, boundary := 0, 0
	cellBoundary, cellEnd := 0, 0
	for i, r := range value {
		if i == cellEnd {
			cellBoundary, cellEnd = i, i+1
			if r >= utf8.RuneSelf || cellEnd < len(value) && value[cellEnd] >= utf8.RuneSelf {
				_, size, _ := telegramDisplayCell(value[i:])
				cellEnd = i + size
			}
		}
		if count >= telegramPreviewBodyMaxRunes*4/5 && unicode.IsSpace(r) {
			boundary = i
		}
		if count == telegramPreviewBodyMaxRunes {
			if boundary == 0 {
				boundary = cellBoundary
				if boundary == 0 {
					// A single oversized cell must still fit the page and make progress.
					boundary = i
				}
			}
			if preserveLayout {
				return value[:boundary], value[boundary:]
			}
			return strings.TrimSpace(value[:boundary]), strings.TrimLeftFunc(value[boundary:], unicode.IsSpace)
		}
		count++
	}
	if preserveLayout {
		return value, ""
	}
	return strings.TrimSpace(value), ""
}

// telegramMessageURLFor 深链。外部邮箱导入的邮件在网页端只能从「外部账号」视图打开，
// 不带 externalAccountId 会落到普通 folder 视图、后端按「内容不存在」回 404
// ——这正是推送点进去打不开的原因。
func (a *App) telegramMessageURLFor(mailboxID, messageID, externalAccountID string) string {
	base, err := url.Parse(strings.TrimSpace(a.config().PublicBaseURL))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return ""
	}
	base.Path = "/"
	query := base.Query()
	query.Set("mailboxId", mailboxID)
	query.Set("messageId", messageID)
	if externalAccountID != "" {
		query.Set("externalAccountId", externalAccountID)
	}
	base.RawQuery = query.Encode()
	base.Fragment = ""
	return base.String()
}

const telegramNotificationScanInterval = 10 * time.Second

func (a *App) telegramNotificationWorker(ctx context.Context) {
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		return
	}
	a.log.Info("Telegram notification worker started")
	// 升级到「按钮版」后，老设置里还没有 webhook_secret，也没有注册过回调地址；
	// 启动时补一次，用户不必重新保存设置才能点「预览」。
	a.ensureTelegramWebhooks(ctx)
	ticker := time.NewTicker(telegramNotificationScanInterval)
	defer ticker.Stop()
	for {
		if err := a.processDueTelegramNotifications(ctx); err != nil && !errors.Is(err, context.Canceled) {
			a.log.Warn("Telegram notification worker failed", "error", err)
		}
		select {
		case <-ctx.Done():
			a.log.Info("Telegram notification worker stopped")
			return
		case <-ticker.C:
		}
	}
}

// julianday 会把同一毫秒内的不同时间舍入到一起，只用它排除无效值。
// 队列统一写 UTC，去掉 Z 后，旧的整秒和变宽小数也可与定宽的当前时间比较。
const telegramDueSQL = `julianday(next_attempt_at) IS NOT NULL AND RTRIM(next_attempt_at,'Z')<=RTRIM(?,'Z')
  AND (lease_until IS NULL OR (julianday(lease_until) IS NOT NULL AND RTRIM(lease_until,'Z')<=RTRIM(?,'Z')))`

var telegramPollSQL = `SELECT id FROM telegram_notification_outbox
  WHERE ` + telegramReadyWhere + ` AND next_attempt_at<? AND ` + telegramDueSQL + ` ORDER BY next_attempt_at,created_at LIMIT 20`

func (a *App) processDueTelegramNotifications(ctx context.Context) error {
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		return nil
	}
	started := time.Now()
	attempted := make(map[string]struct{})
	for {
		more, err := a.processDueTelegramNotificationBatch(ctx, attempted)
		if err != nil || !more {
			return err
		}
		if time.Since(started) >= telegramNotificationScanInterval {
			return ctx.Err()
		}
	}
}

func (a *App) processDueTelegramNotificationBatch(ctx context.Context, attempted map[string]struct{}) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// UTC 时间先按下一整秒取索引上界，再核验同秒内的变宽时间和无效值。
	// 直接用 julianday 包住列会让每次空轮询也遍历整张表和所有未来任务。
	now := a.now().UTC()
	nowText := queueTimestamp(now)
	rows, err := a.db.QueryContext(ctx, telegramPollSQL, queueTimestamp(now.Truncate(time.Second).Add(time.Second)), nowText, nowText)
	if err != nil {
		return false, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	// 单条领取或投递前检查故障不能阻塞后续通知，处理完这一批再向 worker 报错。
	var batchErr error
	claimed := false
	for _, id := range ids {
		// A released or unchanged row is left for a later wake instead of being
		// retried repeatedly while draining the current set of due work.
		if _, seen := attempted[id]; seen {
			continue
		}
		attempted[id] = struct{}{}
		value, err := a.claimTelegramNotification(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			batchErr = errors.Join(batchErr, fmt.Errorf("claim Telegram notification %s: %w", id, err))
			continue
		}
		claimed = true
		var payload telegramNotificationPayload
		if err := json.Unmarshal([]byte(value.payload), &payload); err != nil {
			a.failTelegramNotification(ctx, value.id, value.userID, value.attempt, value.leaseToken, &telegramDeliveryError{message: "invalid Telegram notification payload", permanent: true})
			continue
		}
		settings, err := a.telegramDeliverySettings(ctx, value)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			// 还没有对外发送。按 token 退还尝试并退避，让同批其他用户继续投递。
			releaseErr := a.deferTelegramPreflight(ctx, value)
			batchErr = errors.Join(batchErr, fmt.Errorf("check Telegram notification %s: %w", id, err), releaseErr)
			if ctx.Err() != nil {
				return false, batchErr
			}
			continue
		}
		if err := a.deliverTelegramMessage(ctx, settings, payload, value.id, value.leaseToken, value.deliveredParts); err != nil {
			if errors.Is(err, errTelegramPartNotSent) {
				// 前面的段已经保存进度。退还尚未发出的这一段，不能让停机或续租故障
				// 耗尽最后一次机会。任务已删除或换过 token 时条件更新不会命中。
				releaseErr := a.deferTelegramPreflight(ctx, value)
				if errors.Is(err, sql.ErrNoRows) {
					batchErr = errors.Join(batchErr, releaseErr)
				} else {
					batchErr = errors.Join(batchErr, fmt.Errorf("prepare Telegram notification %s: %w", id, err), releaseErr)
				}
				if ctx.Err() != nil {
					return false, errors.Join(batchErr, ctx.Err())
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				a.failTelegramNotification(ctx, value.id, value.userID, value.attempt, value.leaseToken, err)
			}
			continue
		}
		// 末段已原子记录投递状态。这里只更新同一绑定的展示信息。
		stamp := a.now().UTC().Format(time.RFC3339Nano)
		_, _ = a.db.ExecContext(ctx, `UPDATE telegram_notification_settings SET last_delivered_at=?,last_error='',updated_at=?
            WHERE user_id=? AND enabled=1 AND bot_token_ciphertext=? AND chat_id=? AND webhook_secret=?`,
			stamp, stamp, value.userID, settings.BotTokenCiphertext, settings.ChatID, settings.WebhookSecret)
	}
	return len(ids) == 20 && claimed, batchErr
}

type telegramNotificationOutboxItem struct {
	id, userID, mailboxID, messageID, payload, leaseToken string
	attempt, deliveredParts                               int
}

// 入队时的权限只是快照。撤权或停用时清理原任务，读取失败时保留信封。
func (a *App) telegramDeliverySettings(ctx context.Context, item telegramNotificationOutboxItem) (telegramSettingsRecord, error) {
	settings, err := a.telegramSettingsRecord(ctx, item.userID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return telegramSettingsRecord{}, err
	}
	if settings.Enabled {
		if err := a.checkTelegramDeliveryUser(ctx, item.id, item.userID, item.leaseToken); err != nil {
			return telegramSettingsRecord{}, err
		}
		var owned int
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM mailboxes m JOIN domains d ON d.id=m.domain_id
        WHERE m.id=? AND m.user_id=? AND m.status='active' AND d.status='active'`, item.mailboxID, item.userID).Scan(&owned); err != nil {
			return telegramSettingsRecord{}, err
		}
		if owned > 0 {
			return settings, nil
		}
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE id=? AND delivered_at IS NULL AND lease_token=?`, item.id, item.leaseToken); err != nil {
		return telegramSettingsRecord{}, err
	}
	return telegramSettingsRecord{}, sql.ErrNoRows
}

func (a *App) deferTelegramPreflight(parent context.Context, item telegramNotificationOutboxItem) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	now := a.now().UTC()
	_, err := a.db.ExecContext(ctx, `UPDATE telegram_notification_outbox SET attempt_count=attempt_count-1,
   next_attempt_at=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL
   WHERE id=? AND lease_token=? AND delivered_at IS NULL AND attempt_count>0`,
		queueTimestamp(now.Add(sendRetryDelay(1))), queueTimestamp(now), item.id, item.leaseToken)
	return err
}

func (a *App) claimTelegramNotification(ctx context.Context, id string) (telegramNotificationOutboxItem, error) {
	now := a.now().UTC()
	nowText := queueTimestamp(now)
	token := newID("lease")
	var item telegramNotificationOutboxItem
	err := a.db.QueryRowContext(ctx, `UPDATE telegram_notification_outbox
  SET attempt_count=attempt_count+1,updated_at=?,lease_owner=?,lease_token=?,lease_until=?
  WHERE id=? AND delivered_at IS NULL AND attempt_count<? AND `+telegramDueSQL+`
  RETURNING id,user_id,mailbox_id,message_id,payload_json,attempt_count,delivered_parts,lease_token`,
		nowText, a.workerID, token, queueTimestamp(now.Add(outboxLeaseDuration)), id, telegramNotificationMaxAttempts, nowText, nowText).
		Scan(&item.id, &item.userID, &item.mailboxID, &item.messageID, &item.payload, &item.attempt, &item.deliveredParts, &item.leaseToken)
	return item, err
}

func (a *App) failTelegramNotification(parent context.Context, id, userID string, attempt int, leaseToken string, sendErr error) {
	// 停机取消 worker 时，仍需保存服务端限流时间或永久失败，并释放本次租约。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	now := a.now().UTC()
	nextAttempt := attempt
	delay := sendRetryDelay(attempt)
	var deliveryErr *telegramDeliveryError
	if errors.As(sendErr, &deliveryErr) {
		if deliveryErr.retryAfter > 0 {
			delay = deliveryErr.retryAfter
		}
		if deliveryErr.permanent {
			nextAttempt = telegramNotificationMaxAttempts
		}
	}
	message := truncateWebhookError(sendErr.Error())
	res, err := a.db.ExecContext(ctx, `UPDATE telegram_notification_outbox SET attempt_count=?,next_attempt_at=?,last_error=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND delivered_at IS NULL AND lease_token=?`, nextAttempt, queueTimestamp(now.Add(delay)), message, queueTimestamp(now), id, leaseToken)
	if err != nil || res == nil {
		a.log.Warn("failed to record Telegram notification failure", "error", err, "outbox", id)
		return
	}
	if changed, err := res.RowsAffected(); err == nil && changed > 0 {
		// 保存新绑定会同时清除旧的未完成任务。两次写入之间若已换绑、
		// 取消或重试，不能再把上一次失败显示在当前设置中。
		if _, err := a.db.ExecContext(ctx, `UPDATE telegram_notification_settings SET last_error=?,updated_at=?
 WHERE user_id=? AND enabled=1 AND EXISTS (SELECT 1 FROM telegram_notification_outbox o
   WHERE o.id=? AND o.user_id=telegram_notification_settings.user_id AND o.delivered_at IS NULL
   AND o.lease_token='' AND o.updated_at=? AND o.attempt_count=? AND o.last_error=?)`,
			message, now.Format(time.RFC3339Nano), userID, id, queueTimestamp(now), nextAttempt, message); err != nil {
			a.log.Warn("failed to update Telegram notification error", "outbox", id, "error", err)
		}
	}
}

// Telegram controls retry_after. Cap it before storing a timestamp so malformed or
// unexpectedly large values cannot overflow time.Duration and turn into a hot loop.
func telegramRetryAfterDelay(seconds int) time.Duration {
	const maxSeconds = 24 * 60 * 60
	if seconds <= 0 {
		return 30 * time.Second
	}
	if seconds > maxSeconds {
		seconds = maxSeconds
	}
	return time.Duration(seconds) * time.Second
}

func (a *App) lookupTelegramBot(ctx context.Context, token string) (string, error) {
	response, err := a.callTelegramAPI(ctx, token, "getMe", map[string]any{})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(response.resultUsername()), nil
}

// 翻译之前和每次外发之前都核对当前权限。撤权后仅清理自己持有的未完成任务。
func canReceiveTelegramMail(user *User) bool {
	return user != nil && !user.Disabled && userHasPermission(user, PermissionMailRules) && userHasPermission(user, PermissionMailAccess) && userHasPermission(user, PermissionMailRead)
}

func (a *App) checkTelegramDeliveryUser(ctx context.Context, id, userID, token string) error {
	user, err := a.userByID(ctx, userID)
	if err != nil && !errors.Is(err, errNotFound) {
		return err
	}
	if err == nil && canReceiveTelegramMail(user) {
		return nil
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE id=? AND user_id=? AND delivered_at IS NULL AND lease_token=? AND lease_until>?`, id, userID, token, queueTimestamp(a.now())); err != nil {
		return err
	}
	return sql.ErrNoRows
}

// 翻译、分段间隔或按钮降级期间，任务可能已被清理或被另一进程接管。
// 每次请求前按当前段续租，不能让过期的旧 worker 用缓存的设置继续外发。
func (a *App) renewTelegramPartLease(ctx context.Context, id, userID, token string, part int) error {
	if err := a.checkTelegramDeliveryUser(ctx, id, userID, token); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return err
		}
		a.log.Warn("failed to verify Telegram delivery permissions", "outbox", id, "error", err)
		return errors.New("failed to verify Telegram delivery permissions")
	}
	now := a.now().UTC()
	var claimed string
	return a.db.QueryRowContext(ctx, `UPDATE telegram_notification_outbox SET lease_until=?
  WHERE id=? AND user_id=? AND delivered_at IS NULL AND lease_token=? AND lease_until>? AND delivered_parts=?
  AND EXISTS (SELECT 1 FROM mailboxes m JOIN domains d ON d.id=m.domain_id JOIN users u ON u.id=m.user_id
    WHERE m.id=telegram_notification_outbox.mailbox_id AND m.user_id=telegram_notification_outbox.user_id
      AND m.status='active' AND d.status='active' AND u.disabled=0) RETURNING id`,
		queueTimestamp(now.Add(outboxLeaseDuration)), id, userID, token, queueTimestamp(now), part).Scan(&claimed)
}

// Telegram 已接受的段必须在退出前记录。只要 token 未变，允许保存请求途中到期的租约。
func (a *App) saveTelegramPart(parent context.Context, id, token string, part, total int, chatID string, messageID int64, updatedPayload string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	now := a.now().UTC()
	first := part == 0 && messageID != 0
	// 末次尝试没有下一轮自动领取的机会，进度、回复目标和终态必须一起提交。
	next := part + 1
	if part >= total {
		next = part
	} // 兼容旧版已保存完全部段、尚未更新 delivered_at 的任务。
	state := "lease_until=?"
	stamp := queueTimestamp(now.Add(outboxLeaseDuration))
	if next >= total {
		state = "delivered_at=?,last_error='',lease_owner='',lease_token='',lease_until=NULL"
		stamp = queueTimestamp(now)
	}
	args := []any{next, queueTimestamp(now), first, messageID, first, chatID, stamp}
	if updatedPayload != "" {
		state += ",payload_json=?"
		args = append(args, updatedPayload)
	}
	args = append(args, id, token, part)
	// Telegram 已确认收信。只重试本地写入，租约或进度变化即停止。
	// 若始终无法记录进度，自动重发会让用户反复收到同一段；保留人工核对入口。
	for attempt := 0; attempt < 3; attempt++ {
		var saved string
		err := a.db.QueryRowContext(ctx, `UPDATE telegram_notification_outbox SET delivered_parts=?,updated_at=?,
  telegram_message_id=CASE WHEN ? THEN ? ELSE telegram_message_id END,
  chat_id=CASE WHEN ? THEN ? ELSE chat_id END,`+state+`
  WHERE id=? AND delivered_at IS NULL AND lease_token=? AND delivered_parts=? RETURNING id`,
			args...).Scan(&saved)
		if err == nil || errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if attempt == 2 || ctx.Err() != nil {
			break
		}
		select {
		case <-time.After(time.Duration(attempt+1) * 50 * time.Millisecond):
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	return &telegramDeliveryError{message: "Telegram accepted the message but delivery progress could not be saved; check the chat before retrying", permanent: true}
}

// 仅标记尚未发起请求的中断。请求发出后即使上下文取消也可能已经送达。
var errTelegramPartNotSent = errors.New("Telegram part not sent")

func (payload telegramNotificationPayload) messageParts() []string {
	if len(payload.Parts) > 0 {
		return payload.Parts
	}
	return []string{payload.Text}
}

// deliverTelegramMessage 发送拆段后的推送。alreadySent 是上次尝试已经发出去的
// 段数：重试时跳过它们，否则第 2 段失败会让用户把第 1 段再收一遍。
func (a *App) deliverTelegramMessage(ctx context.Context, settings telegramSettingsRecord, payload telegramNotificationPayload, outboxID, leaseToken string, alreadySent int) error {
	token, err := a.decryptNotificationSecret(settings.BotTokenCiphertext)
	if err != nil {
		return &telegramDeliveryError{message: "failed to decrypt Telegram credentials", permanent: true}
	}
	// 翻译或发送首段之前检查整条通知，避免发到一半才发现后续分段无效。
	parts := payload.messageParts()
	// 卡片构造器写入 Parts；历史仅有 Text 的通知始终按纯文本发送，
	// 不能用主题恰好出现的标签判断它的格式。
	htmlParts := len(payload.Parts) > 0
	if alreadySent < 0 || alreadySent > len(parts) {
		return &telegramDeliveryError{message: "invalid Telegram notification progress", permanent: true}
	}
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			return &telegramDeliveryError{message: "invalid Telegram notification payload", permanent: true}
		}
	}
	if outboxID != "" && alreadySent == len(parts) {
		return a.saveTelegramPart(ctx, outboxID, leaseToken, alreadySent, len(parts), "", 0, "")
	}
	// 已有进度的旧多段通知必须沿用原分段，重新翻译可能把剩余内容合并到第一段。
	cfg := a.config()
	if outboxID != "" && alreadySent == 0 && cfg.MailTranslateEnabled && cfg.TelegramTranslateEnabled &&
		(strings.TrimSpace(payload.Body) != "" || telegramNeedsTranslation(payload.Subject, 8)) {
		// 翻译服务同样会收到邮件内容。翻译前检查一次，返回后发送首段仍须重新检查。
		if err := a.renewTelegramPartLease(ctx, outboxID, settings.UserID, leaseToken, 0); err != nil {
			return fmt.Errorf("%w: %w", errTelegramPartNotSent, err)
		}
		translated := a.translateTelegramPayload(ctx, payload)
		if translated.messageParts()[0] != parts[0] {
			parts = translated.messageParts()
			htmlParts = len(translated.Parts) > 0
			payload.TranslatedCard = parts[0]
		}
	}
	for i, part := range parts {
		if i < alreadySent {
			continue
		}
		body := map[string]any{
			"chat_id":                  settings.ChatID,
			"text":                     part,
			"disable_web_page_preview": true,
		}
		if htmlParts && telegramLooksLikeHTML(part) {
			body["parse_mode"] = "HTML"
		}
		// 按钮只挂在第一条：预览 / 摘要 / 打开邮件。
		if i == 0 {
			if markup := telegramReplyMarkup(payload, outboxID, true, a.telegramSummaryConfigured()); markup != nil {
				body["reply_markup"] = markup
			}
		}
		sendPart := func() (telegramAPIResponse, error) {
			if outboxID != "" {
				if err := a.renewTelegramPartLease(ctx, outboxID, settings.UserID, leaseToken, i); err != nil {
					return telegramAPIResponse{}, fmt.Errorf("%w: %w", errTelegramPartNotSent, err)
				}
				if err := ctx.Err(); err != nil {
					return telegramAPIResponse{}, fmt.Errorf("%w: %w", errTelegramPartNotSent, err)
				}
			}
			return a.callTelegramAPI(ctx, token, "sendMessage", body)
		}
		response, sendErr := sendPart()
		if sendErr != nil && i == 0 && payload.Code != "" && telegramCopyButtonUnsupported(sendErr) {
			// Bot API 7.11 之前 / 某些第三方镜像不认 copy_text 按钮，
			// 退化成纯文字按钮，别让整条推送因为按钮格式被丢掉。
			if markup := telegramReplyMarkup(payload, outboxID, false, a.telegramSummaryConfigured()); markup != nil {
				body["reply_markup"] = markup
			} else {
				delete(body, "reply_markup")
			}
			response, sendErr = sendPart()
		}
		if sendErr != nil {
			return sendErr
		}
		// 回复目标与进度一同提交，旧 token 不能覆盖新 worker 的 message_id。
		if outboxID != "" {
			chatID, messageID := response.resultTarget(settings.ChatID)
			var updatedPayload string
			if i == 0 && payload.TranslatedCard != "" {
				updatedPayload = jsonEncode(payload)
			}
			if err := a.saveTelegramPart(ctx, outboxID, leaseToken, i, len(parts), chatID, messageID, updatedPayload); err != nil {
				return err
			}
		}
		if i < len(parts)-1 {
			select {
			case <-ctx.Done():
				return fmt.Errorf("%w: %w", errTelegramPartNotSent, ctx.Err())
			case <-time.After(400 * time.Millisecond):
			}
		}
	}
	return nil
}

// telegramReplyMarkup 组装消息底部的按钮：
// 第一行「预览 / 摘要」（callback，编辑同一条消息），第二行「打开邮件」，
// 验证码邮件再挂一行「复制验证码」。
func telegramReplyMarkup(payload telegramNotificationPayload, outboxID string, withCopy, withSummary bool) map[string]any {
	rows := [][]map[string]any{}
	if outboxID != "" {
		label := "展开"
		if payload.TranslatedCard != "" {
			label = "展开原文"
		}
		row := []map[string]any{{"text": label, "callback_data": "p:" + outboxID}}
		if withSummary {
			row = append(row, map[string]any{"text": "摘要", "callback_data": "s:" + outboxID})
		}
		rows = append(rows, row)
	}
	if payload.URL != "" {
		rows = append(rows, []map[string]any{{"text": "打开邮件", "url": payload.URL}})
	}
	if withCopy && payload.Code != "" {
		rows = append(rows, telegramCopyCodeRow(payload.Code))
	}
	if len(rows) == 0 {
		return nil
	}
	return map[string]any{"inline_keyboard": rows}
}

func telegramCopyCodeRow(code string) []map[string]any {
	return []map[string]any{{"text": "复制验证码 " + code, "copy_text": map[string]string{"text": code}}}
}

func telegramCopyButtonUnsupported(err error) bool {
	message := strings.ToLower(err.Error())
	for _, hint := range []string{"copy_text", "button_type_invalid", "button_text_invalid"} {
		if strings.Contains(message, hint) {
			return true
		}
	}
	return false
}

// telegramAPIClient 复用同一条到 api.telegram.org 的连接。每次请求都 new 一个
// http.Client 会重新做 DNS/TCP/TLS；这台机器对「新建出网连接」偶发黑洞，容器内
// 实测 10 次新连接有 2 次卡到 10s 超时（Telegram 按钮就卡在转圈上），复用连接
// 后 10/10 都在 0.15s 内完成。
var telegramAPIClient = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 32
	transport.MaxIdleConnsPerHost = 16
	transport.IdleConnTimeout = 90 * time.Second
	transport.TLSHandshakeTimeout = 5 * time.Second
	// api.telegram.org 同时有 A 和 AAAA 记录。这台机器到 Telegram 的 IPv6 能建 TCP
	// 连接但 TLS 握手卡死（2026-12-16 实测：IPv4 3/3 成功，IPv6 3/3 超时），Go 一旦
	// 连上 IPv6 不会再回退 IPv4，表现为「Telegram request failed」、推送和按钮回调
	// 全部 10 秒超时。明确只走 IPv4。
	dialer := &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return dialer.DialContext(ctx, "tcp4", addr)
	}
	// 307/308 会把正文和 setWebhook 密钥原样重发，其他跳转也可能通过 Referer 带出 token。
	return &http.Client{Timeout: 10 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}()

func (a *App) callTelegramAPI(ctx context.Context, token, method string, payload any) (telegramAPIResponse, error) {
	if !telegramBotTokenPattern.MatchString(token) {
		return telegramAPIResponse{}, &telegramDeliveryError{message: "invalid Telegram credentials", permanent: true}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return telegramAPIResponse{}, &telegramDeliveryError{message: "failed to encode Telegram request", permanent: true}
	}
	base := strings.TrimRight(a.telegramAPIBaseURL, "/")
	if base == "" {
		base = defaultTelegramAPIBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/bot"+token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return telegramAPIResponse{}, &telegramDeliveryError{message: "failed to create Telegram request", permanent: true}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", ProductName+"-Telegram/1.0")
	resp, err := telegramAPIClient.Do(req)
	if err != nil {
		return telegramAPIResponse{}, &telegramDeliveryError{message: "Telegram request failed"}
	}
	defer resp.Body.Close()
	// 限流网关可能只返回空正文或 HTML。先保留响应头的等待时间，
	// 再与 Bot API 的 retry_after 取较长值，避免提前重试。
	var retryAfter time.Duration
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		now := a.now().UTC()
		if retryAt := httpRetryAt(resp.Header.Get("Retry-After"), now); retryAt.After(now) {
			retryAfter = retryAt.Sub(now)
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return telegramAPIResponse{}, &telegramDeliveryError{message: "failed to read Telegram response", retryAfter: retryAfter}
	}
	var result telegramAPIResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return telegramAPIResponse{}, &telegramDeliveryError{message: fmt.Sprintf("Telegram returned HTTP %d with an invalid response", resp.StatusCode), retryAfter: retryAfter}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && result.OK {
		return result, nil
	}
	message := "Telegram rejected the request"
	// 代理返回的错误可能引用包含凭据的请求路径。先脱敏再截断，避免保存部分 token。
	if description := strings.TrimSpace(result.Description); description != "" && !strings.Contains(description, token) {
		message += ": " + truncateWebhookError(description)
	}
	if result.Parameters.RetryAfter > 0 || (resp.StatusCode == http.StatusTooManyRequests && retryAfter == 0) {
		retryAfter = max(retryAfter, telegramRetryAfterDelay(result.Parameters.RetryAfter))
	}
	deliveryErr := &telegramDeliveryError{message: message, retryAfter: retryAfter}
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
		deliveryErr.permanent = true
	}
	return telegramAPIResponse{}, deliveryErr
}

func (a *App) encryptNotificationSecret(value string) (string, error) {
	key, err := a.notificationEncryptionKey()
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := append(nonce, gcm.Seal(nil, nonce, []byte(value), nil)...)
	return base64.StdEncoding.EncodeToString(out), nil
}

func (a *App) decryptNotificationSecret(value string) (string, error) {
	key, err := a.notificationEncryptionKey()
	if err != nil {
		return "", err
	}
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return "", errors.New("invalid encrypted notification secret")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("invalid encrypted notification secret")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", errors.New("invalid encrypted notification secret")
	}
	return string(plain), nil
}

func (a *App) notificationEncryptionKey() ([]byte, error) {
	secret := strings.TrimSpace(a.config().NotificationSecretKey)
	if secret == "" {
		return nil, errors.New("BLUE_MAIL_NOTIFICATION_SECRET_KEY is required")
	}
	sum := sha256.Sum256([]byte(secret))
	return sum[:], nil
}
