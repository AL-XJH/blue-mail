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
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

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
	// 点「展开」时最多渲染这么多正文字符；再多 Telegram 也发不出去。
	telegramPreviewBodyMaxRunes = 3000
	// 只留一个省略号：后面没有可点的地方，写「完整内容请点打开邮件」是废话。
	telegramTruncatedHint = "…"
	// 摘要卡片里分隔标题与正文的那一行。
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
	LastTestAt         time.Time
	LastDeliveredAt    time.Time
	LastError          string
	// WebhookSecret 是 Telegram 回调地址里的随机串，同时作为 secret_token 校验头。
	WebhookSecret string
}

type telegramNotificationPayload struct {
	Text string `json:"text"`
	// Parts 是整封邮件拆出来的多条消息（按顺序发）。为空时退回发 Text。
	Parts []string `json:"parts,omitempty"`
	URL   string   `json:"url,omitempty"`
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

func (r telegramAPIResponse) resultMessageID() int64 {
	var value struct {
		MessageID int64 `json:"message_id"`
	}
	_ = json.Unmarshal(r.Result, &value)
	return value.MessageID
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
	query := upsertSQL(databaseDriverSQLite, `INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,bot_username,chat_id,enabled,last_error,webhook_secret,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, `(user_id)`,
		`bot_token_ciphertext=excluded.bot_token_ciphertext,bot_username=excluded.bot_username,chat_id=excluded.chat_id,enabled=excluded.enabled,last_error='',webhook_secret=excluded.webhook_secret,updated_at=excluded.updated_at`,
		`bot_token_ciphertext=VALUES(bot_token_ciphertext),bot_username=VALUES(bot_username),chat_id=VALUES(chat_id),enabled=VALUES(enabled),last_error='',webhook_secret=VALUES(webhook_secret),updated_at=VALUES(updated_at)`)
	if _, err := tx.ExecContext(r.Context(), query, user.ID, ciphertext, botUsername, chatID, boolInt(req.Enabled), "", storedWebhookSecret, now, now); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save Telegram settings")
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
	now := a.now().UTC()
	nowText := now.Format(time.RFC3339Nano)
	cooldownThreshold := now.Add(-telegramNotificationTestCooldown).Format(time.RFC3339Nano)
	result, err := a.db.ExecContext(r.Context(), `UPDATE telegram_notification_settings SET last_test_at=?,updated_at=?
		WHERE user_id=? AND (last_test_at IS NULL OR last_test_at<=?)`, nowText, nowText, user.ID, cooldownThreshold)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to test Telegram settings")
		return
	}
	if affected, err := result.RowsAffected(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to test Telegram settings")
		return
	} else if affected == 0 {
		respondError(w, http.StatusTooManyRequests, "please wait before testing Telegram again")
		return
	}
	if err := a.deliverTelegramMessage(r.Context(), settings, telegramNotificationPayload{Text: "BlueMail Email Telegram 通知测试成功。"}, "", "", 0); err != nil {
		a.recordTelegramSettingsError(r.Context(), user.ID, err)
		respondError(w, http.StatusBadGateway, err.Error())
		return
	}
	_, _ = a.db.ExecContext(r.Context(), `UPDATE telegram_notification_settings SET last_delivered_at=?,last_error='',updated_at=? WHERE user_id=?`, nowText, nowText, user.ID)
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
	var recent int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(1) FROM telegram_notification_outbox
		WHERE user_id=? AND message_id=? AND julianday(created_at)>julianday(?)`, user.ID, messageID, queueTimestamp(now.Add(-telegramNotificationManualCooldown))).Scan(&recent); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to enqueue Telegram notification")
		return
	}
	if recent > 0 {
		respondError(w, http.StatusTooManyRequests, "please wait before sending this Telegram notification again")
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
		// 没有权限或未配置时不会写 outbox，不能回成功让用户以为已经推送。
		respondError(w, http.StatusConflict, "Telegram notification was not queued; check notification settings and mail permissions")
		return
	}
	respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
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
	var lastTest, lastDelivered sql.NullString
	err := a.db.QueryRowContext(ctx, `SELECT user_id,bot_token_ciphertext,bot_username,chat_id,enabled,last_test_at,last_delivered_at,last_error,webhook_secret
		FROM telegram_notification_settings WHERE user_id=?`, userID).
		Scan(&item.UserID, &item.BotTokenCiphertext, &item.BotUsername, &item.ChatID, &enabled, &lastTest, &lastDelivered, &item.LastError, &item.WebhookSecret)
	item.Enabled = intBool(enabled)
	if lastTest.Valid {
		item.LastTestAt = parseTime(lastTest.String)
	}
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
	if user.Disabled || !userHasPermission(user, PermissionMailRules) || !userHasPermission(user, PermissionMailAccess) || !userHasPermission(user, PermissionMailRead) {
		return false, nil
	}
	configured, err := a.telegramConfiguredForUser(ctx, userID)
	if err != nil {
		return false, err
	}
	if !configured {
		return false, nil
	}
	var mailboxAddress, fromAddress, fromName, subject, snippet, bodyText, bodyHTML, receivedAt string
	err = a.db.QueryRowContext(ctx, `SELECT mb.address,m.from_addr,COALESCE(m.from_name,''),m.subject,m.snippet,COALESCE(m.body_text,''),COALESCE(m.body_html,''),COALESCE(m.received_at,'')
		FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id WHERE m.id=? AND m.mailbox_id=? AND mb.user_id=?`, messageID, mailboxID, userID).
		Scan(&mailboxAddress, &fromAddress, &fromName, &subject, &snippet, &bodyText, &bodyHTML, &receivedAt)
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
	body := emailPlainBody(bodyText, bodyHTML, snippet)
	fromLabel := telegramDisplayName(fromName)
	if strings.TrimSpace(fromName) == "" {
		fromLabel = telegramDisplayName(fromAddress)
	}
	// 外部邮箱导入的邮件在网页端只能从外部账号视图打开，深链要带上账号 id。
	var externalAccountID string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT account_id FROM external_imap_messages WHERE local_message_id=? LIMIT 1),'')`, messageID).Scan(&externalAccountID); err != nil {
		externalAccountID = ""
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
	now := queueTimestamp(a.now().UTC())
	eventKey := "telegram:" + ruleID + ":" + messageID
	query := insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, `(event_key)`)
	outboxID := newID("tgn")
	result, err := a.db.ExecContext(ctx, query, outboxID, eventKey, userID, mailboxID, messageID, ruleID, jsonEncode(payload), now, now, now)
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

// telegramDisplayName 只留发件人展示名：去掉 <email> 和裸邮箱，避免推送里出现
// 一长串地址；没有显示名时退回 @ 前的本地部分。
func telegramDisplayName(from string) string {
	value := strings.TrimSpace(from)
	if i := strings.Index(value, "<"); i >= 0 {
		value = strings.TrimSpace(value[:i])
	}
	value = strings.Trim(value, `"'`)
	// 兼容旧的 "Name email@example.com" 形式：邮箱前有名字时只留名字。
	fields := strings.Fields(value)
	for i, field := range fields {
		if strings.Contains(field, "@") {
			if i > 0 {
				value = strings.Join(fields[:i], " ")
			}
			break
		}
	}
	if at := strings.Index(value, "@"); at > 0 {
		value = strings.TrimSpace(value[:at])
	}
	return telegramCleanLine(value, "未知发件人")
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

// telegramTruncateRunes 按可见字符数截断，超出时补省略号。
func telegramTruncateRunes(value string, max int) string {
	if max <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return strings.TrimSpace(string(runes[:max])) + "…"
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
	rawSender := strings.TrimSpace(content.From)
	if rawSender == "" {
		rawSender = content.FromAddress
	}
	sender := telegramTruncateRunes(telegramDisplayName(rawSender), 80)
	text := "<b>" + telegramEscapeText(subject) + "</b>\n<code>" + telegramEscapeText(sender) + "</code>"
	if body := telegramBodyHTML(content.Body, full); body != "" {
		text += "\n<blockquote>" + body + "</blockquote>"
	}
	if stamp := telegramReceivedStamp(content.ReceivedAt); stamp != "" {
		text += "\n<code>" + telegramEscapeText(stamp) + "</code>"
	}
	return text
}

// telegramLooksLikeHTML 只把新版卡片按 HTML 发；旧 outbox 里的纯文本卡片
// 不能被当成 HTML 解析，否则主题里的 & < 会整条发送失败。
func telegramLooksLikeHTML(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "<b>") && strings.Contains(text, "</b>")
}

// telegramBodyHTML 把纯文本正文转成引用块里的 HTML。compact 模式按显示
// 列宽折行后只保留前 12 行，第 13 行固定是省略号；full 模式用于「展开」，
// 只按总字数截断，不再折行。
func telegramBodyHTML(body string, full bool) string {
	body = normalizePlainBody(body)
	if body == "" {
		return ""
	}
	if full {
		chunk, rest := takeTelegramChunk([]rune(body), telegramPreviewBodyMaxRunes)
		lines := strings.Split(chunk, "\n")
		if len(rest) > 0 {
			lines = append(lines, telegramTruncatedHint)
		}
		return telegramChunkHTML(strings.Join(lines, "\n"))
	}
	lines, truncated := telegramWrapBody(body, telegramBodyLineMaxColumns, telegramBodyMaxLines)
	if truncated {
		lines = append(lines, telegramTruncatedHint)
	}
	return telegramChunkHTML(strings.Join(lines, "\n"))
}

type telegramWrappedLine struct {
	text string
	// cost 是这一行在 Telegram 气泡里实际占用的显示行数。普通行是 1；
	// 超长 URL 不拆开，按列宽折算成多行，避免把链接截断成不能点的两半。
	cost int
}

// telegramWrapBody 按显示列宽把正文折成多行，最多占 maxLines 个显示行。
// truncated 表示还有内容没放进前 maxLines 行。
func telegramWrapBody(body string, maxColumns, maxLines int) ([]string, bool) {
	if maxColumns <= 0 {
		maxColumns = 1
	}
	if maxLines <= 0 {
		maxLines = 1
	}
	lines := make([]string, 0, maxLines)
	used := 0
	for _, raw := range strings.Split(body, "\n") {
		raw = strings.TrimRight(raw, " 	")
		if raw == "" {
			if used < maxLines && len(lines) > 0 && lines[len(lines)-1] != "" {
				lines = append(lines, "")
				used++
			}
			continue
		}
		for _, wrapped := range telegramWrapLine(raw, maxColumns) {
			cost := wrapped.cost
			// 极端情况下单个 URL 就超过 12 行：仍然保留完整链接，
			// 只把它记成占满预算，后面的正文全部截掉。
			if cost > maxLines {
				cost = maxLines
			}
			if used+cost > maxLines {
				return lines, true
			}
			lines = append(lines, wrapped.text)
			used += cost
		}
	}
	return lines, false
}

// telegramWrapLine 按空格切词，普通词超宽就硬折，URL 保持完整并按显示
// 行数计入预算。中文段落没有空格，会走普通词的硬折分支。
func telegramWrapLine(line string, maxColumns int) []telegramWrappedLine {
	words := strings.Fields(line)
	if len(words) == 0 {
		return nil
	}
	out := make([]telegramWrappedLine, 0, len(words))
	current := ""
	flush := func() {
		if current != "" {
			out = append(out, telegramWrappedLine{text: current, cost: 1})
			current = ""
		}
	}
	for _, word := range words {
		if telegramIsLongURL(word) {
			flush()
			cost := (telegramDisplayWidth(word) + maxColumns - 1) / maxColumns
			if cost < 1 {
				cost = 1
			}
			out = append(out, telegramWrappedLine{text: word, cost: cost})
			continue
		}
		for _, chunk := range telegramSplitWord(word, maxColumns) {
			if current == "" {
				current = chunk
				continue
			}
			if telegramDisplayWidth(current)+1+telegramDisplayWidth(chunk) <= maxColumns {
				current += " " + chunk
				continue
			}
			flush()
			current = chunk
		}
	}
	flush()
	return out
}

func telegramIsLongURL(word string) bool {
	lower := strings.ToLower(word)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func telegramSplitWord(word string, maxColumns int) []string {
	runes := []rune(word)
	out := make([]string, 0, len(runes)/maxColumns+1)
	for len(runes) > 0 {
		width := 0
		cut := 0
		for cut < len(runes) {
			w := telegramRuneColumns(runes[cut])
			if cut > 0 && width+w > maxColumns {
				break
			}
			width += w
			cut++
		}
		if cut == 0 {
			cut = 1
		}
		out = append(out, string(runes[:cut]))
		runes = runes[cut:]
	}
	return out
}

func telegramDisplayWidth(value string) int {
	width := 0
	for _, r := range value {
		width += telegramRuneColumns(r)
	}
	return width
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

// takeTelegramChunk 按 rune 数切一段，返回本段和剩余部分。
func takeTelegramChunk(value []rune, max int) (string, []rune) {
	if max <= 0 {
		max = 1
	}
	if len(value) <= max {
		return strings.TrimSpace(string(value)), nil
	}
	cut := max
	// 200 字截断时尽量停在空白处，别把 "84.00 n" 这种半个单词留下。
	if cut > 0 && cut < len(value) && !unicode.IsSpace(value[cut]) {
		for i := cut - 1; i > cut*4/5 && i > 0; i-- {
			if unicode.IsSpace(value[i]) {
				cut = i
				break
			}
		}
	}
	if cut <= 0 {
		cut = max
	}
	chunk := strings.TrimSpace(string(value[:cut]))
	rest := value[cut:]
	for len(rest) > 0 && unicode.IsSpace(rest[0]) {
		rest = rest[1:]
	}
	return chunk, rest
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

func (a *App) telegramNotificationWorker(ctx context.Context) {
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		return
	}
	a.log.Info("Telegram notification worker started")
	// 升级到「按钮版」后，老设置里还没有 webhook_secret，也没有注册过回调地址；
	// 启动时补一次，用户不必重新保存设置才能点「预览」。
	a.ensureTelegramWebhooks(ctx)
	ticker := time.NewTicker(10 * time.Second)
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

func (a *App) processDueTelegramNotifications(ctx context.Context) error {
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		return nil
	}
	_, _ = a.db.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE julianday(updated_at)<julianday(?) AND (delivered_at IS NOT NULL OR attempt_count>=?)`, a.now().UTC().Add(-30*24*time.Hour).Format(time.RFC3339Nano), telegramNotificationMaxAttempts)
	nowText := queueTimestamp(a.now().UTC())
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM telegram_notification_outbox
		WHERE delivered_at IS NULL AND attempt_count<? AND julianday(next_attempt_at)<=julianday(?) AND (lease_until IS NULL OR julianday(lease_until)<=julianday(?)) ORDER BY next_attempt_at,created_at LIMIT 20`, telegramNotificationMaxAttempts, nowText, nowText)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		value, err := a.claimTelegramNotification(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		var payload telegramNotificationPayload
		if err := json.Unmarshal([]byte(value.payload), &payload); err != nil {
			a.failTelegramNotification(ctx, value.id, value.userID, value.attempt, value.leaseToken, &telegramDeliveryError{message: "invalid Telegram notification payload", permanent: true})
			continue
		}
		settings, err := a.telegramSettingsRecord(ctx, value.userID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !settings.Enabled) {
			_, _ = a.db.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE id=? AND lease_token=?`, value.id, value.leaseToken)
			continue
		}
		if err != nil {
			return err
		}
		// enqueue 时校验过权限，但那只是快照：管理员停用账号、收回邮件权限或
		// 把邮箱换给别人后，已经排队的正文不能被继续外发。用户已删除或状态/
		// 权限不合格时删掉排队项；数据库瞬时错误保留队列，等下一轮重试。
		user, userErr := a.userByID(ctx, value.userID)
		if errors.Is(userErr, errNotFound) {
			_, _ = a.db.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE id=? AND lease_token=?`, value.id, value.leaseToken)
			continue
		}
		if userErr != nil {
			return userErr
		}
		if user.Disabled ||
			!userHasPermission(user, PermissionMailRules) ||
			!userHasPermission(user, PermissionMailAccess) ||
			!userHasPermission(user, PermissionMailRead) {
			_, _ = a.db.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE id=? AND lease_token=?`, value.id, value.leaseToken)
			continue
		}
		var mailboxOwned int
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM mailboxes WHERE id=? AND user_id=?`, value.mailboxID, value.userID).Scan(&mailboxOwned); err != nil {
			return err
		}
		if mailboxOwned == 0 {
			_, _ = a.db.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE id=? AND lease_token=?`, value.id, value.leaseToken)
			continue
		}
		// 外文邮件先翻成中文再发；翻不动就原样发。
		payload = a.translateTelegramPayload(ctx, payload)
		if err := a.deliverTelegramMessage(ctx, settings, payload, value.id, value.leaseToken, value.deliveredParts); err != nil {
			a.failTelegramNotification(ctx, value.id, value.userID, value.attempt, value.leaseToken, err)
			continue
		}
		now := a.now().UTC()
		res, err := a.db.ExecContext(ctx, `UPDATE telegram_notification_outbox SET last_error='',updated_at=?,delivered_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND delivered_at IS NULL AND lease_token=?`, queueTimestamp(now), queueTimestamp(now), value.id, value.leaseToken)
		if err != nil || res == nil {
			a.log.Warn("failed to mark Telegram notification delivered", "error", err, "outbox", value.id)
			continue
		}
		if changed, err := res.RowsAffected(); err == nil && changed > 0 {
			_, _ = a.db.ExecContext(ctx, `UPDATE telegram_notification_settings SET last_delivered_at=?,last_error='',updated_at=? WHERE user_id=?`, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), value.userID)
		}
	}
	return nil
}

type telegramNotificationOutboxItem struct {
	id, userID, mailboxID, messageID, payload, leaseToken string
	attempt, deliveredParts                               int
}

func (a *App) claimTelegramNotification(ctx context.Context, id string) (telegramNotificationOutboxItem, error) {
	now := a.now().UTC()
	nowText := queueTimestamp(now)
	token := newID("lease")
	res, err := a.db.ExecContext(ctx, `UPDATE telegram_notification_outbox SET attempt_count=attempt_count+1,updated_at=?,lease_owner=?,lease_token=?,lease_until=? WHERE id=? AND delivered_at IS NULL AND attempt_count<? AND julianday(next_attempt_at)<=julianday(?) AND (lease_until IS NULL OR julianday(lease_until)<=julianday(?))`, nowText, a.workerID, token, queueTimestamp(now.Add(outboxLeaseDuration)), id, telegramNotificationMaxAttempts, nowText, nowText)
	if err != nil {
		return telegramNotificationOutboxItem{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return telegramNotificationOutboxItem{}, sql.ErrNoRows
	}
	var item telegramNotificationOutboxItem
	err = a.db.QueryRowContext(ctx, `SELECT id,user_id,mailbox_id,message_id,payload_json,attempt_count,delivered_parts,lease_token FROM telegram_notification_outbox WHERE id=? AND lease_token=?`, id, token).Scan(&item.id, &item.userID, &item.mailboxID, &item.messageID, &item.payload, &item.attempt, &item.deliveredParts, &item.leaseToken)
	return item, err
}

func (a *App) failTelegramNotification(ctx context.Context, id, userID string, attempt int, leaseToken string, sendErr error) {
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
		_, _ = a.db.ExecContext(ctx, `UPDATE telegram_notification_settings SET last_error=?,updated_at=? WHERE user_id=?`, message, now.Format(time.RFC3339Nano), userID)
	}
}

func (a *App) recordTelegramSettingsError(ctx context.Context, userID string, err error) {
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, _ = a.db.ExecContext(ctx, `UPDATE telegram_notification_settings SET last_error=?,updated_at=? WHERE user_id=?`, truncateWebhookError(err.Error()), now, userID)
}

func (a *App) lookupTelegramBot(ctx context.Context, token string) (string, error) {
	response, err := a.callTelegramAPI(ctx, token, "getMe", map[string]any{})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(response.resultUsername()), nil
}

// deliverTelegramMessage 发送拆段后的推送。alreadySent 是上次尝试已经发出去的
// 段数：重试时跳过它们，否则第 2 段失败会让用户把第 1 段再收一遍。
func (a *App) deliverTelegramMessage(ctx context.Context, settings telegramSettingsRecord, payload telegramNotificationPayload, outboxID, leaseToken string, alreadySent int) error {
	token, err := a.decryptNotificationSecret(settings.BotTokenCiphertext)
	if err != nil {
		return &telegramDeliveryError{message: "failed to decrypt Telegram credentials", permanent: true}
	}
	parts := payload.Parts
	if len(parts) == 0 {
		parts = []string{payload.Text}
	}
	if alreadySent < 0 {
		alreadySent = 0
	}
	if alreadySent > len(parts) {
		alreadySent = len(parts)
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
		if telegramLooksLikeHTML(part) {
			body["parse_mode"] = "HTML"
		}
		// 按钮只挂在第一条：预览 / 摘要 / 打开邮件。
		if i == 0 {
			if markup := telegramReplyMarkup(payload, outboxID, true, a.telegramSummaryConfigured()); markup != nil {
				body["reply_markup"] = markup
			}
		}
		response, sendErr := a.callTelegramAPI(ctx, token, "sendMessage", body)
		if sendErr != nil && i == 0 && payload.Code != "" && telegramCopyButtonUnsupported(sendErr) {
			// Bot API 7.11 之前 / 某些第三方镜像不认 copy_text 按钮，
			// 退化成纯文字按钮，别让整条推送因为按钮格式被丢掉。
			if markup := telegramReplyMarkup(payload, outboxID, false, a.telegramSummaryConfigured()); markup != nil {
				body["reply_markup"] = markup
			} else {
				delete(body, "reply_markup")
			}
			response, sendErr = a.callTelegramAPI(ctx, token, "sendMessage", body)
		}
		if sendErr != nil {
			return sendErr
		}
		// 记下这条推送在 Telegram 里的 message_id，回复推送时靠它找回原邮件。
		if messageID := response.resultMessageID(); i == 0 && outboxID != "" && messageID != 0 {
			if _, err := a.db.ExecContext(ctx, `UPDATE telegram_notification_outbox SET telegram_message_id=?,chat_id=?,updated_at=? WHERE id=?`,
				messageID, settings.ChatID, queueTimestamp(a.now().UTC()), outboxID); err != nil {
				a.log.Warn("failed to persist Telegram message id", "error", err, "outbox", outboxID)
			}
		}
		// 每发完一段就落库，续租约的同时把进度记下来。
		if outboxID != "" {
			now := a.now().UTC()
			if _, err := a.db.ExecContext(ctx, `UPDATE telegram_notification_outbox SET delivered_parts=?,updated_at=?,lease_until=? WHERE id=? AND delivered_at IS NULL AND lease_token=?`,
				i+1, queueTimestamp(now), queueTimestamp(now.Add(outboxLeaseDuration)), outboxID, leaseToken); err != nil {
				a.log.Warn("failed to persist Telegram delivery progress", "error", err, "outbox", outboxID)
			}
		}
		if i < len(parts)-1 {
			select {
			case <-ctx.Done():
				return ctx.Err()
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
		row := []map[string]any{{"text": "展开", "callback_data": "p:" + outboxID}}
		if withSummary {
			row = append(row, map[string]any{"text": "摘要", "callback_data": "s:" + outboxID})
		}
		rows = append(rows, row)
	}
	if payload.URL != "" {
		rows = append(rows, []map[string]any{{"text": "打开邮件", "url": payload.URL}})
	}
	if withCopy && payload.Code != "" {
		rows = append(rows, []map[string]any{{
			"text":      "复制验证码 " + payload.Code,
			"copy_text": map[string]string{"text": payload.Code},
		}})
	}
	if len(rows) == 0 {
		return nil
	}
	return map[string]any{"inline_keyboard": rows}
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
	return &http.Client{Timeout: 10 * time.Second, Transport: transport}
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
	req.Header.Set("User-Agent", "BlueMail-Telegram/1.0")
	resp, err := telegramAPIClient.Do(req)
	if err != nil {
		return telegramAPIResponse{}, &telegramDeliveryError{message: "Telegram request failed"}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return telegramAPIResponse{}, &telegramDeliveryError{message: "failed to read Telegram response"}
	}
	var result telegramAPIResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return telegramAPIResponse{}, &telegramDeliveryError{message: fmt.Sprintf("Telegram returned HTTP %d with an invalid response", resp.StatusCode)}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && result.OK {
		return result, nil
	}
	message := "Telegram rejected the request"
	if description := strings.TrimSpace(result.Description); description != "" {
		message += ": " + truncateWebhookError(description)
	}
	deliveryErr := &telegramDeliveryError{message: message}
	if resp.StatusCode == http.StatusTooManyRequests || result.Parameters.RetryAfter > 0 {
		seconds := result.Parameters.RetryAfter
		if seconds <= 0 {
			seconds = 30
		}
		deliveryErr.retryAfter = time.Duration(seconds) * time.Second
	}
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
