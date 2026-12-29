// Telegram webhook 回调与 secret 存储。
//
// webhook_secret 列自决策2 起存 "sha256:<hex>"（无前缀为历史明文，读路径兼容并记 Warn）。
// 启动迁移 migrateTelegramWebhookSecrets 幂等地把明文改写为哈希。
//
// 回滚：哈希不可逆，旧二进制只认明文。回滚到旧版本时，用迁移前的备份
// （internal/backup 导出的整库快照，其中 telegram_notification_settings.webhook_secret
// 仍是明文）恢复该表；或让用户在旧版本里重新保存 Telegram 设置以生成并注册新 secret。
// 迁移后产生的备份只含哈希，恢复后在新版本中校验照常工作。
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
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const telegramWebhookSecretHeader = "X-Telegram-Bot-Api-Secret-Token"

// telegramWebhookSecretHashPrefix 标记 webhook_secret 列里的新格式值；无前缀即历史明文。
const telegramWebhookSecretHashPrefix = "sha256:"

func hashTelegramWebhookSecret(plain string) string {
	return telegramWebhookSecretHashPrefix + hashToken(plain)
}

func telegramWebhookSecretHashed(stored string) bool {
	return strings.HasPrefix(stored, telegramWebhookSecretHashPrefix)
}

// telegramWebhookSecretMatches 用常量时间比较校验来访明文；库里仍是明文
// （迁移前/迁移失败）时直接比明文，调用方负责记 Warn。
func telegramWebhookSecretMatches(stored, presented string) bool {
	if stored == "" || presented == "" {
		return false
	}
	want := presented
	if telegramWebhookSecretHashed(stored) {
		want = hashTelegramWebhookSecret(presented)
	}
	return subtle.ConstantTimeCompare([]byte(stored), []byte(want)) == 1
}

// migrateTelegramWebhookSecrets 把历史明文 webhook_secret 就地改写为 sha256:<hex>。
// 幂等：只处理无前缀的非空值，UPDATE 带旧值条件防并发覆盖；日志只记行数。
func (a *App) migrateTelegramWebhookSecrets(ctx context.Context) error {
	// Every webhook request resolves a setting by its stored hash (with the
	// plaintext value retained for migration compatibility). Keep this lookup
	// indexed as the number of configured Telegram accounts grows.
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_telegram_settings_webhook_secret ON telegram_notification_settings(webhook_secret)`); err != nil {
		return err
	}
	rows, err := a.db.QueryContext(ctx, `SELECT user_id,webhook_secret FROM telegram_notification_settings
		WHERE webhook_secret<>'' AND substr(webhook_secret,1,7)<>'sha256:'`)
	if err != nil {
		return err
	}
	type pending struct{ userID, plain string }
	items := []pending{}
	for rows.Next() {
		var item pending
		if err := rows.Scan(&item.userID, &item.plain); err != nil {
			_ = rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if len(items) == 0 {
		return nil
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := queueTimestamp(a.now().UTC())
	var migrated int64
	for _, item := range items {
		res, err := tx.ExecContext(ctx, `UPDATE telegram_notification_settings SET webhook_secret=?,updated_at=? WHERE user_id=? AND webhook_secret=?`,
			hashTelegramWebhookSecret(item.plain), now, item.userID, item.plain)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil {
			migrated += n
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.log.Info("telegram webhook secrets migrated to sha256", "rows", migrated)
	return nil
}

type telegramChat struct {
	ID       int64  `json:"id"`
	Type     string `json:"type"`
	Username string `json:"username"`
}

// Bot API 只允许通过 @用户名向群组或频道投递。私聊用户的同名 username
// 不能代替绑定的目标。老推送保存的是配置值，新推送保存实际的数字 ID。
func (chat telegramChat) matches(target string) bool {
	if chat.ID < 0 && chat.Username != "" && strings.HasPrefix(target, "@") {
		return strings.EqualFold(target, "@"+chat.Username)
	}
	id, err := strconv.ParseInt(target, 10, 64)
	return err == nil && id != 0 && id == chat.ID
}

type telegramReplyTo struct {
	MessageID int64 `json:"message_id"`
}

type telegramCallbackQuery struct {
	ID   string `json:"id"`
	Data string `json:"data"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message *struct {
		MessageID int64        `json:"message_id"`
		Chat      telegramChat `json:"chat"`
	} `json:"message"`
}

type telegramIncomingMessage struct {
	MessageID      int64            `json:"message_id"`
	Text           string           `json:"text"`
	Chat           telegramChat     `json:"chat"`
	ReplyToMessage *telegramReplyTo `json:"reply_to_message"`
}

// telegramUpdate 只解析我们用得到的字段：回调查询与「回复推送消息」。
type telegramUpdate struct {
	UpdateID      int64                    `json:"update_id"`
	CallbackQuery *telegramCallbackQuery   `json:"callback_query"`
	Message       *telegramIncomingMessage `json:"message"`
}

// setTelegramWebhook 把回调地址注册到 Bot API。secret 同时写进 URL 与
// secret_token 头，Telegram 每次回调都会带回来，用来确认请求确实来自它。
func (a *App) setTelegramWebhook(ctx context.Context, token, secret string) error {
	base := strings.TrimRight(strings.TrimSpace(a.config().PublicBaseURL), "/")
	if base == "" {
		return errors.New("public base URL is not configured")
	}
	_, err := a.callTelegramAPI(ctx, token, "setWebhook", map[string]any{
		"url":                  base + "/api/telegram/webhook/" + secret,
		"secret_token":         secret,
		"allowed_updates":      []string{"message", "callback_query"},
		"drop_pending_updates": false,
		"max_connections":      20,
	})
	return err
}

// setTelegramMenuButton 把 Mini App 挂到机器人私聊的菜单按钮上。
// 失败不致命：用户仍可从推送按钮进入，这里只记日志。
func (a *App) setTelegramMenuButton(ctx context.Context, token string) error {
	base := strings.TrimRight(strings.TrimSpace(a.config().PublicBaseURL), "/")
	// 关闭 Mini App 时把菜单按钮退回默认，否则用户仍会看到一个打不开的入口。
	if !a.config().TelegramMiniAppEnabled {
		_, err := a.callTelegramAPI(ctx, token, "setChatMenuButton", map[string]any{
			"menu_button": map[string]any{"type": "default"},
		})
		return err
	}
	if base == "" {
		return errors.New("public base URL is not configured")
	}
	_, err := a.callTelegramAPI(ctx, token, "setChatMenuButton", map[string]any{
		"menu_button": map[string]any{
			"type":    "web_app",
			"text":    "邮箱",
			"web_app": map[string]any{"url": base + "/tg"},
		},
	})
	return err
}

// syncTelegramMenuButtons 在 Mini App 全局开关变化后，把所有已启用机器人的
// 菜单按钮同步到当前状态。失败只记日志，不阻塞设置保存。
func (a *App) syncTelegramMenuButtons(ctx context.Context) {
	rows, err := a.db.QueryContext(ctx, `SELECT bot_token_ciphertext FROM telegram_notification_settings WHERE enabled=1 AND bot_token_ciphertext<>''`)
	if err != nil {
		a.log.Warn("failed to list Telegram menu buttons", "error", err)
		return
	}
	tokens := []string{}
	for rows.Next() {
		var ciphertext string
		if err := rows.Scan(&ciphertext); err != nil {
			continue
		}
		tokens = append(tokens, ciphertext)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		a.log.Warn("failed to list Telegram menu buttons", "error", err)
		return
	}
	_ = rows.Close()
	for _, ciphertext := range tokens {
		token, err := a.decryptNotificationSecret(ciphertext)
		if err != nil {
			continue
		}
		if err := a.setTelegramMenuButton(ctx, token); err != nil {
			a.log.Warn("failed to sync Telegram menu button", "error", err)
		}
	}
}

// ensureTelegramWebhooks 在启动时给所有已启用的机器人补登回调地址。
// 老版本的设置没有 webhook_secret，这里生成并落库，避免用户必须重新保存一次。
func (a *App) ensureTelegramWebhooks(ctx context.Context) {
	type target struct {
		userID     string
		ciphertext string
		secret     string
	}
	rows, err := a.db.QueryContext(ctx, `SELECT user_id,bot_token_ciphertext,webhook_secret
		FROM telegram_notification_settings WHERE enabled=1 AND bot_token_ciphertext<>''`)
	if err != nil {
		a.log.Warn("failed to list Telegram webhooks", "error", err)
		return
	}
	targets := []target{}
	for rows.Next() {
		var item target
		if err := rows.Scan(&item.userID, &item.ciphertext, &item.secret); err != nil {
			continue
		}
		targets = append(targets, item)
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("Telegram webhook list read incompletely", "error", err)
	}
	_ = rows.Close()
	for _, item := range targets {
		token, err := a.decryptNotificationSecret(item.ciphertext)
		if err != nil {
			continue
		}
		stored := strings.TrimSpace(item.secret)
		switch {
		case stored == "":
			// 先注册再落库：落库失败时下次启动仍是空值，会重新生成并注册（自愈）。
			plain := randomToken()
			if err := a.setTelegramWebhook(ctx, token, plain); err != nil {
				a.log.Warn("failed to register Telegram webhook", "error", err)
				continue
			}
			if _, err := a.db.ExecContext(ctx, `UPDATE telegram_notification_settings SET webhook_secret=?,updated_at=? WHERE user_id=? AND webhook_secret=''`,
				hashTelegramWebhookSecret(plain), queueTimestamp(a.now().UTC()), item.userID); err != nil {
				a.log.Warn("failed to persist Telegram webhook secret", "error", err)
			}
		case !telegramWebhookSecretHashed(stored):
			// 迁移失败遗留的明文：仍可用它补登。
			if err := a.setTelegramWebhook(ctx, token, stored); err != nil {
				a.log.Warn("failed to register Telegram webhook", "error", err)
			}
		default:
			// 已哈希：Telegram 侧早已登记，明文不可回读，不重复 setWebhook。
		}
		if err := a.setTelegramMenuButton(ctx, token); err != nil {
			a.log.Warn("failed to set Telegram menu button", "error", err)
		}
	}
}

// handleTelegramWebhook 是 Bot API 的回调入口。公开路由，鉴权只靠 URL 里的随机串
// 与 secret_token 头；找不到匹配的已启用设置一律 404。
func (a *App) handleTelegramWebhook(w http.ResponseWriter, r *http.Request) {
	secret := strings.TrimSpace(chi.URLParam(r, "secret"))
	// 常量时间比较，避免按时间差逐字节猜 secret（BUG-037）。
	if secret == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get(telegramWebhookSecretHeader)), []byte(secret)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var settings telegramSettingsRecord
	var enabled int
	// 按哈希值查新行，按明文查迁移前遗留行；查到后再常量时间复核一次。
	err := a.db.QueryRowContext(r.Context(), `SELECT user_id,bot_token_ciphertext,bot_username,chat_id,enabled,last_error,webhook_secret
		FROM telegram_notification_settings WHERE webhook_secret IN (?,?) LIMIT 1`, hashTelegramWebhookSecret(secret), secret).
		Scan(&settings.UserID, &settings.BotTokenCiphertext, &settings.BotUsername, &settings.ChatID, &enabled, &settings.LastError, &settings.WebhookSecret)
	if err != nil || !telegramWebhookSecretMatches(settings.WebhookSecret, secret) || !intBool(enabled) || settings.BotTokenCiphertext == "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if !telegramWebhookSecretHashed(settings.WebhookSecret) {
		a.log.Warn("Telegram webhook secret is still stored in plaintext; migration pending", "user_id", settings.UserID)
	}
	settings.Enabled = true
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var update telegramUpdate
	if err := json.Unmarshal(raw, &update); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// 先回 200：Telegram 对非 2xx 会重投同一条更新，编辑消息这类操作不是幂等的。
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	// 已经回过 200 了。Telegram 收到响应后会尽快断开，r.Context() 随之取消；
	// 后面的查库、发信和回执都是副作用，不能挂在请求上下文上，否则会被
	// 静默掐断（之前「回复推送没反应」就是这条路径）。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancel()
	if update.CallbackQuery != nil {
		a.handleTelegramCallback(ctx, settings, update.CallbackQuery)
		return
	}
	if update.Message != nil && update.Message.ReplyToMessage != nil {
		a.handleTelegramReply(ctx, settings, update.Message)
	}
}

// handleTelegramCallback 处理展开、翻页、摘要和返回。
func (a *App) handleTelegramCallback(ctx context.Context, settings telegramSettingsRecord, cb *telegramCallbackQuery) {
	token, err := a.decryptNotificationSecret(settings.BotTokenCiphertext)
	if err != nil || cb.Message == nil {
		return
	}
	chatID := strconv.FormatInt(cb.Message.Chat.ID, 10)
	action, outboxID, ok := strings.Cut(strings.TrimSpace(cb.Data), ":")
	page := 1
	// 整理按钮携带目标状态和当前页，重复回调不反转标记。
	flag := ""
	switch action {
	case "read", "unread", "star", "unstar":
		var rawPage string
		rawPage, outboxID, ok = strings.Cut(outboxID, ":")
		n, err := strconv.ParseUint(rawPage, 10, 31)
		if err != nil || n == 0 || !cb.privateOwner(settings) {
			a.answerTelegramCallback(ctx, token, cb.ID, "")
			return
		}
		flag, action, page = action, "p", int(n)
	}
	pageSummary := strings.HasPrefix(action, "s") && action != "s"
	if pageSummary || (strings.HasPrefix(action, "p") && action != "p") {
		n, err := strconv.ParseUint(action[1:], 10, 31)
		if err != nil || n == 0 || (!pageSummary && n < 2) {
			a.answerTelegramCallback(ctx, token, cb.ID, "")
			return
		}
		action, page = action[:1], int(n)
	}
	if !ok || outboxID == "" || len(cb.Data) > 64 || (action != "p" && action != "l" && action != "s") {
		a.answerTelegramCallback(ctx, token, cb.ID, "")
		return
	}
	// 先 ack 再查库：Telegram 的按钮转圈要等 answerCallbackQuery，查库和编辑
	// 必须发生在转圈消失之后，否则一次出网抖动就卡到 10s。
	a.answerTelegramCallback(ctx, token, cb.ID, "")
	if !cb.Message.Chat.matches(settings.ChatID) || cb.Message.MessageID <= 0 {
		return
	}
	card, payload, err := a.telegramOutboxContent(ctx, settings, outboxID, cb.Message.Chat, cb.Message.MessageID)
	if err != nil {
		a.sendTelegramPlain(ctx, token, chatID, "这条推送已经找不到了")
		return
	}
	var text string
	var markup map[string]any
	asHTML := false
	switch action {
	case "p":
		var pages int
		text, pages = telegramPreviewPage(payload, page)
		asHTML = payload.hasTelegramCardHeader()
		if page > pages {
			return
		}
		markup = telegramExpandedMarkup(payload.URL, outboxID, page, pages)
		if a.telegramSummaryConfigured() && payload.hasTelegramCardHeader() && strings.TrimSpace(payload.Body) != "" {
			addTelegramPreviewAction(markup, "本页摘要", "s"+strconv.Itoa(page)+":"+outboxID)
		}
		if cb.privateOwner(settings) {
			target, err := a.telegramPreviewFlags(ctx, settings, cb, outboxID, flag)
			if err == nil {
				target.addButtons(markup, outboxID, page)
				if flag != "" && target.accountID != "" {
					// 先刷新按钮，远端 STORE 不阻塞预览。
					defer target.syncRemote(ctx, a, flag)
				}
			} else if flag != "" {
				a.sendTelegramPlain(ctx, token, chatID, "无法更新邮件标记，请在网页端确认邮件和权限。")
				return
			}
		}
		markup = telegramExpandedMarkup(payload.URL, outboxID, page, pages)
	case "l":
		asHTML = telegramLooksLikeHTML(card)
		text, markup = card, telegramReplyMarkup(payload, outboxID, false, a.telegramSummaryConfigured())
	case "s":
		if !a.telegramSummaryConfigured() {
			a.sendTelegramPlain(ctx, token, chatID, "没有配置 AI 摘要")
			return
		}
		body, title := payload.Body, "AI 摘要"
		if pageSummary {
			// 旧卡片的预览混入了通知元数据，摘要服务只应接收邮件正文。
			if !payload.hasTelegramCardHeader() || strings.TrimSpace(payload.Body) == "" {
				return
			}
			var pages int
			body, pages = telegramPreviewChunk(payload, page)
			if page > pages {
				return
			}
			title = fmt.Sprintf("AI 摘要 · 第 %d 页，共 %d 页", page, pages)
		}
		summary, err := a.telegramSummarize(ctx, body)
		if err != nil {
			// 回调已经 ack，不能再 answer 第二次（Telegram 会拒绝过期查询），
			// 单独发一条提示，原卡片保持不动。
			a.sendTelegramPlain(ctx, token, chatID, "摘要失败，请稍后再试。")
			return
		}
		// 沿用原来 4000 字减去标题和分隔行的正文额度。先截取纯文本，
		// 再转义模型输出，避免摘要中的标签影响卡片或截断 HTML 实体。
		const summaryLimit = 3985
		text = "<b>" + title + "</b>\n\n<blockquote>" + telegramEscapeText(telegramTruncateRunes(summary, summaryLimit)) + "</blockquote>"
		asHTML = true
		markup = telegramExpandedMarkup(payload.URL, outboxID, 1, 1)
		if pageSummary {
			addTelegramPreviewAction(markup, fmt.Sprintf("返回第 %d 页", page), telegramPreviewCallback(outboxID, page))
		}
	}
	// 展开、翻页、摘要和返回都保留验证码。旧 Bot API 拒绝复制按钮时，
	// 只移除该行重试一次，不重复执行标记、翻译或摘要。
	edit := func(keyboard map[string]any) error {
		return a.editTelegramMessage(ctx, token, chatID, cb.Message.MessageID, text, asHTML, keyboard)
	}
	if payload.Code != "" {
		rows := markup["inline_keyboard"].([][]map[string]any)
		err = edit(map[string]any{"inline_keyboard": append(rows, telegramCopyCodeRow(payload.Code))})
		if err != nil && telegramCopyButtonUnsupported(err) {
			err = edit(markup)
		}
	} else {
		err = edit(markup)
	}
	if err != nil {
		a.log.Warn("Telegram callback edit failed", "action", action, "outbox", outboxID, "error", err)
	}
	if err := a.editTelegramMessage(ctx, token, chatID, cb.Message.MessageID, text, asHTML, markup); err != nil {
		a.log.Warn("Telegram callback edit failed", "action", action, "outbox", outboxID, "error", err)
	}
}

func telegramExpandedMarkup(url, outboxID string, page, pages int) map[string]any {
	button := func(label string, target int) map[string]any {
		action := "p" // 兼容已经发出的「展开」按钮。
		if target > 1 {
			action += strconv.Itoa(target)
		}
		return map[string]any{"text": label, "callback_data": action + ":" + outboxID}
	}
	row := []map[string]any{}
	if page > 1 {
		row = append(row, button("上一页", page-1))
	}
	row = append(row, map[string]any{"text": "返回", "callback_data": "l:" + outboxID})
	if page < pages {
		row = append(row, button("下一页", page+1))
	}
	rows := [][]map[string]any{row}
	if url != "" {
		rows = append(rows, []map[string]any{{"text": "打开邮件", "url": url}})
	}
	return map[string]any{"inline_keyboard": rows}
}

func (cb *telegramCallbackQuery) privateOwner(settings telegramSettingsRecord) bool {
	chat := cb.Message.Chat
	return chat.Type == "private" && chat.ID > 0 && chat.ID == cb.From.ID && chat.matches(settings.ChatID)
}

type telegramFlagTarget struct {
	id, accountID string
	read, starred bool
}

// 旧推送允许预览，但修改邮件要求精确匹配已投递的私聊消息。锁内和最终
// UPDATE 再检查绑定、邮箱归属及回执，避免设置变更后旧按钮仍能写入。
func (a *App) telegramPreviewFlags(ctx context.Context, settings telegramSettingsRecord, cb *telegramCallbackQuery, outboxID, flag string) (telegramFlagTarget, error) {
	var target telegramFlagTarget
	chatID := strconv.FormatInt(cb.Message.Chat.ID, 10)
	if err := a.db.QueryRowContext(ctx, `SELECT message_id FROM telegram_notification_outbox
		WHERE id=? AND user_id=? AND chat_id=? AND telegram_message_id=? AND delivered_at IS NOT NULL`,
		outboxID, settings.UserID, chatID, cb.Message.MessageID).Scan(&target.id); err != nil {
		return target, err
	}
	if flag != "" {
		defer a.lockMaildirMessage(target.id)()
	}
	user, err := a.userByID(ctx, settings.UserID)
	if err != nil || !canReceiveTelegramMail(user) || !userHasPermission(user, PermissionMailOrganize) {
		return target, sql.ErrNoRows
	}
	scope := flagWriteScope{
		where: activeFlagOwner + ` AND EXISTS (SELECT 1 FROM telegram_notification_outbox o
		 JOIN telegram_notification_settings s ON s.user_id=o.user_id
		 WHERE o.id=? AND o.user_id=? AND o.chat_id=? AND o.telegram_message_id=? AND o.delivered_at IS NOT NULL
		 AND o.message_id=m.id AND o.mailbox_id=m.mailbox_id AND s.enabled=1
		 AND s.webhook_secret=? AND s.chat_id=? AND s.bot_token_ciphertext=?)`,
		args: []any{user.ID, outboxID, user.ID, chatID, cb.Message.MessageID, settings.WebhookSecret, settings.ChatID, settings.BotTokenCiphertext},
	}
	query, args := scope.guard("SELECT "+maildirStateColumns+","+flagAccountSQL+" FROM messages m WHERE m.id=?", []any{target.id})
	var account sql.NullString
	state, err := scanMaildirState(a.db.QueryRowContext(ctx, query, args...), &account)
	if err != nil || !account.Valid {
		return target, sql.ErrNoRows
	}
	target.accountID, target.read, target.starred = account.String, state.IsRead, state.IsStarred
	switch flag {
	case "read", "unread":
		target.read = flag == "read"
	case "star", "unstar":
		target.starred = flag == "star"
	default:
		return target, nil
	}
	scope.where += " AND " + flagAccountSQL + "=?"
	scope.args = append(scope.args, target.accountID)
	return target, a.persistScopedFlagsLocked(ctx, target.id, state, target.read, target.starred, &scope)
}

func (target telegramFlagTarget) syncRemote(ctx context.Context, a *App, flag string) {
	switch flag {
	case "read", "unread":
		a.externalIMAPSyncReadForAccount(ctx, []string{target.id}, target.read, target.accountID)
	case "star", "unstar":
		a.externalIMAPSyncStarForAccount(ctx, []string{target.id}, target.starred, target.accountID)
	}
}

func (target telegramFlagTarget) addButtons(markup map[string]any, outboxID string, page int) {
	suffix := ":" + strconv.Itoa(page) + ":" + outboxID
	if len("unread"+suffix) > 64 {
		return
	}
	button := func(label, action string) map[string]any {
		return map[string]any{"text": label, "callback_data": action + suffix}
	}
	read, star := button("标为已读", "read"), button("添加星标", "star")
	if target.read {
		read = button("标为未读", "unread")
	}
	if target.starred {
		star = button("取消星标", "unstar")
	}
	rows := markup["inline_keyboard"].([][]map[string]any)
	markup["inline_keyboard"] = append([][]map[string]any{{read, star}}, rows...)
}

func addTelegramPreviewAction(markup map[string]any, label, data string) {
	if len(data) > 64 {
		return
	}
	rows := markup["inline_keyboard"].([][]map[string]any)
	markup["inline_keyboard"] = append([][]map[string]any{{{"text": label, "callback_data": data}}}, rows...)
}

func telegramPreviewCallback(outboxID string, page int) string {
	action := "p" // 兼容已经发出的「展开」按钮。
	if page > 1 {
		action += strconv.Itoa(page)
	}
	return action + ":" + outboxID
}

func telegramExpandedMarkup(url, outboxID string, page, pages int) map[string]any {
	button := func(label string, target int) map[string]any {
		return map[string]any{"text": label, "callback_data": telegramPreviewCallback(outboxID, target)}
	}
	// 翻页独占一行，让窄屏上的每个按钮至少占半行。返回和打开邮件
	// 始终在底行，翻到首页或末页时不随翻页按钮移动。
	var navigation []map[string]any
	if page > 1 {
		navigation = append(navigation, button("← 上一页", page-1))
	}
	if page < pages {
		navigation = append(navigation, button("下一页 →", page+1))
	}
	var rows [][]map[string]any
	if len(navigation) > 0 {
		rows = append(rows, navigation)
	}
	actions := []map[string]any{{"text": "返回通知", "callback_data": "l:" + outboxID}}
	if url != "" {
		actions = append(actions, map[string]any{"text": "打开邮件", "url": url})
	}
	return map[string]any{"inline_keyboard": append(rows, actions)}
}

const telegramReplyExactSQL = `SELECT mailbox_id,message_id FROM telegram_notification_outbox
		WHERE user_id=? AND chat_id=? AND telegram_message_id=? ORDER BY created_at DESC LIMIT 1`
const telegramReplyLegacySQL = `SELECT mailbox_id,message_id FROM telegram_notification_outbox
		WHERE user_id=? AND chat_id=? AND delivered_at IS NOT NULL AND created_at>=? AND telegram_message_id=0
		ORDER BY COALESCE(delivered_at,created_at) DESC LIMIT 1`

// telegramReplyOutboxTarget 用用户回复的那条推送找回原邮件。先按 Telegram
// message_id 精确匹配；旧版本的推送没有回写 message_id（列为 0），此时退回
// 到该聊天最近 7 天内最后一条已投递的旧推送。两条都查不到才报错。
func (a *App) telegramReplyOutboxTarget(ctx context.Context, userID, chatID string, replyMessageID int64) (string, string, error) {
	var mailboxID, messageID string
	err := a.db.QueryRowContext(ctx, telegramReplyExactSQL,
		userID, chatID, replyMessageID).Scan(&mailboxID, &messageID)
	if err == nil {
		return mailboxID, messageID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	cutoff := queueTimestamp(a.now().UTC().Add(-7 * 24 * time.Hour))
	err = a.db.QueryRowContext(ctx, telegramReplyLegacySQL,
		userID, chatID, cutoff).Scan(&mailboxID, &messageID)
	if err != nil {
		return "", "", err
	}
	return mailboxID, messageID, nil
}

// RFC 5322 §3.6.4：回信的直接父级是被回复的邮件。原信无 References
// 且仅有一个 In-Reply-To 时，才用它补齐祖先。
func telegramReplyHeaders(originalID, parent, references string) (string, string) {
	id := formatMessageIDHeader(originalID)
	refs := normalizeReferencesHeader(references)
	if refs == "" {
		if parents := messageIDList(parent); len(parents) == 1 {
			refs = formatMessageIDHeader(parents[0])
		}
	}
	return id, normalizeReferencesHeader(refs + " " + id)
}

// 同一条 Telegram 回复只允许一个实例发信。用稳定的机器人编号和聊天内
// 消息号区分用户主动发出的同文回复，令牌重置不影响去重。只存摘要和时间。
func (a *App) claimTelegramReply(ctx context.Context, settings telegramSettingsRecord, token string, msg *telegramIncomingMessage) (bool, error) {
	botID, _, _ := strings.Cut(token, ":")
	key := hashToken(fmt.Sprintf("%s:%s:%d:%d", settings.UserID, botID, msg.Chat.ID, msg.MessageID))
	now := a.now().UTC()
	// 在写入时再次核对绑定，避免处理旧回调期间用户停用或切换机器人。
	res, err := a.db.ExecContext(ctx, `INSERT INTO telegram_reply_claims(reply_hash,created_at)
		SELECT ?,? FROM telegram_notification_settings
		WHERE user_id=? AND enabled=1 AND webhook_secret=? AND chat_id=? AND bot_token_ciphertext=?
		ON CONFLICT(reply_hash) DO NOTHING`, key, queueTimestamp(now), settings.UserID,
		settings.WebhookSecret, settings.ChatID, settings.BotTokenCiphertext)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	// 和通知保留期一致，随新回复回收，不增加空闲轮询。
	if _, err := a.db.ExecContext(ctx, "DELETE FROM telegram_reply_claims WHERE created_at<?", queueTimestamp(now.Add(-30*24*time.Hour))); err != nil {
		a.log.Warn("Telegram reply cleanup failed", "error", err)
	}
	return true, nil
}

// handleTelegramReply 把「回复推送消息」变成回信：用 outbox 里记下的
// chat_id + telegram_message_id 找回原邮件，走与网页端相同的发信路径。
func (a *App) handleTelegramReply(ctx context.Context, settings telegramSettingsRecord, msg *telegramIncomingMessage) {
	text := strings.TrimSpace(msg.Text)
	if text == "" || msg.MessageID <= 0 || msg.ReplyToMessage == nil || msg.ReplyToMessage.MessageID <= 0 || !msg.Chat.matches(settings.ChatID) {
		return
	}
	token, err := a.decryptNotificationSecret(settings.BotTokenCiphertext)
	if err != nil {
		return
	}
	chatID := strconv.FormatInt(msg.Chat.ID, 10)
	receipt := func(text string) { a.sendTelegramPlainReply(ctx, token, chatID, text, msg.MessageID) }
	mailboxID, messageID, err := a.telegramReplyOutboxTarget(ctx, settings.UserID, chatID, msg.ReplyToMessage.MessageID)
	if err != nil {
		a.log.Warn("Telegram reply target not found", "error", err, "chat_id", chatID, "reply_message_id", msg.ReplyToMessage.MessageID)
		receipt("没找到这条推送对应的邮件，请直接回复最新一条推送。")
		return
	}
	user, err := a.userByID(ctx, settings.UserID)
	if err != nil || !canReceiveTelegramMail(user) || !userHasPermission(user, PermissionMailSend) {
		receipt("当前账号没有发信权限，无法回复。")
		return
	}
	mailbox, err := a.mailboxForUserByID(ctx, user.ID, mailboxID)
	if err != nil {
		receipt("原邮箱已不存在，无法回复。")
		return
	}
	// 地址与会话头必须来自推送所属邮箱里的同一封原信。
	var fromAddr, replyTo, subject, originalID, parent, references string
	if err := a.db.QueryRowContext(ctx, `SELECT from_addr,COALESCE(reply_to,''),subject,message_id,
		COALESCE(in_reply_to,''),COALESCE(msg_references,'') FROM messages WHERE id=? AND mailbox_id=?`,
		messageID, mailbox.ID).Scan(&fromAddr, &replyTo, &subject, &originalID, &parent, &references); err != nil {
		receipt("原邮件已不存在，无法回复。")
		return
	}
	if strings.TrimSpace(replyTo) != "" {
		fromAddr = replyTo
	}
	// 单人回复不能猜测列表中的收件人，也不能在 Reply-To 损坏时改投 From。
	address, err := mail.ParseAddress(strings.TrimSpace(fromAddr))
	if err != nil || strings.ContainsAny(fromAddr, "\r\n") {
		receipt("无法确定唯一的回复地址，请在网页端核对收件人。")
		return
	}
	recipient := normalizeRecipientAddress(address.Address)
	inReplyTo, references := telegramReplyHeaders(originalID, parent, references)
	replySubject := strings.TrimSpace(subject)
	if !strings.HasPrefix(strings.ToLower(replySubject), "re:") {
		replySubject = "Re: " + replySubject
	}
	claimed, err := a.claimTelegramReply(ctx, settings, token, msg)
	if err != nil {
		a.log.Warn("Telegram reply claim failed", "error", err)
		receipt("无法确认回信状态，请先在已发送中核对。")
		return
	}
	if !claimed {
		return
	}
	_, err = a.sendMailWithSource(ctx, user, mailbox, mailComposeInput{
		MailboxID:  mailbox.ID,
		From:       mailbox.Address,
		To:         []string{recipient},
		Subject:    replySubject,
		Text:       text,
		InReplyTo:  inReplyTo,
		References: references,
	}, sendSourceWebmail)
	if err != nil {
		a.log.Warn("Telegram reply failed", "error", err)
		receipt(telegramReplyFailure(err))
		return
	}
	receipt("已提交回复给 " + recipient + "，可在「已发送」中查看。")
}

// 发送错误可能包含收件人列表、内部路径或数据库信息，聊天里只显示操作建议。
func telegramReplyFailure(err error) string {
	switch {
	case errors.Is(err, errSMTPRateLimited):
		return "发送次数已达上限，请稍后重新回复。"
	case errors.Is(err, errMailboxQuotaExceeded):
		return "邮箱空间不足，请清理邮箱后重新回复。"
	case errors.Is(err, errMessageTooLarge):
		return "回信超过发送大小上限，请缩短正文后重新回复。"
	case errors.Is(err, errInvalidRecipient), errors.Is(err, errNoRecipients):
		return "无法投递到回复地址，请在网页端核对收件人和邮箱配置。"
	case errors.Is(err, errSenderNotAuthorized):
		return "当前发件地址未获授权，请在网页端核对发件身份。"
	default:
		return "未能确认回信是否提交，请先在「已发送」中核对，避免重复发送。"
	}
}

// telegramOutboxContent 取推送卡片、完整正文与 payload，供预览/返回复用。
func (a *App) telegramOutboxContent(ctx context.Context, settings telegramSettingsRecord, outboxID string, chat telegramChat, messageID int64) (string, telegramNotificationPayload, error) {
	var raw, target string
	// 在按钮应答之后复核设置、邮箱归属及投递回执。旧版没有回执时仍校验当前聊天。
	err := a.db.QueryRowContext(ctx, `SELECT o.payload_json,o.chat_id FROM telegram_notification_outbox o
		JOIN telegram_notification_settings s ON s.user_id=o.user_id
		JOIN mailboxes mb ON mb.id=o.mailbox_id AND mb.user_id=o.user_id
		JOIN domains d ON d.id=mb.domain_id
		WHERE o.id=? AND o.user_id=? AND (o.telegram_message_id=0 OR o.telegram_message_id=?)
		AND s.enabled=1 AND s.webhook_secret=? AND s.chat_id=? AND s.bot_token_ciphertext=?
		AND mb.status='active' AND d.status='active'`,
		outboxID, settings.UserID, messageID, settings.WebhookSecret, settings.ChatID, settings.BotTokenCiphertext).Scan(&raw, &target)
	if err != nil {
		return "", telegramNotificationPayload{}, err
	}
	if target != "" && !chat.matches(target) {
		return "", telegramNotificationPayload{}, sql.ErrNoRows
	}
	user, err := a.userByID(ctx, settings.UserID)
	if err != nil || !canReceiveTelegramMail(user) {
		return "", telegramNotificationPayload{}, sql.ErrNoRows
	}
	var payload telegramNotificationPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return "", payload, err
	}
	if payload.TranslatedCard != "" {
		return payload.TranslatedCard, payload, nil
	}
	card := payload.Text
	if len(payload.Parts) > 0 {
		card = payload.Parts[0]
	}
	if strings.TrimSpace(card) == "" {
		card = telegramCardText(payload.Subject, payload.From, payload.FromAddress, payload.Mailbox, payload.SentAt)
	}
	return card, payload, nil
}

func (a *App) telegramSummaryConfigured() bool {
	cfg := a.config()
	return cfg.TelegramSummaryEnabled && strings.TrimSpace(cfg.SummaryAIKey) != "" && strings.TrimSpace(cfg.SummaryAIModel) != ""
}

func (a *App) telegramSummarize(ctx context.Context, body string) (string, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return "", errors.New("empty body")
	}
	cfg := a.config()
	if !cfg.TelegramSummaryEnabled {
		return "", errors.New("summary disabled")
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.SummaryAIBaseURL), "/")
	if endpoint == "" {
		endpoint = translateAIDefaultBaseURL
	}
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	requestBody, err := json.Marshal(translateAIChatRequest{
		Model:       cfg.SummaryAIModel,
		Temperature: 0.2,
		Messages: []translateAIMessage{
			{Role: "system", Content: "你是邮件摘要助手。用中文给出 2-4 行要点，只讲这封邮件要做什么、有什么时间点或金额，不复述原文，不用 Markdown 标记。"},
			{Role: "user", Content: telegramTruncateRunes(body, 6000)},
		},
		Thinking: translateAIThinkingPayload(cfg.SummaryAIThinking),
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(requestBody)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.SummaryAIKey))
	resp, err := translateAIHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, translateAIMaxResponseBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("summary http %d", resp.StatusCode)
	}
	var parsed translateAIChatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", errors.New("summary response is invalid")
	}
	out := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if out == "" {
		return "", errors.New("summary is empty")
	}
	return out, nil
}

func (payload telegramNotificationPayload) hasTelegramCardHeader() bool {
	return strings.TrimSpace(payload.Subject) != "" || strings.TrimSpace(payload.From) != ""
}

// 分页摘要和预览共用同一段未转义的正文，避免把相邻页面或 HTML 标签发给摘要服务。
func telegramPreviewChunk(payload telegramNotificationPayload, page int) (string, int) {
	body := normalizePlainBody(payload.Body)
	if !payload.hasTelegramCardHeader() {
		body = strings.TrimSpace(strings.TrimSpace(payload.Text) + "\n\n" + body)
	}
	var text string
	pages := 0
	for {
		chunk, rest := takeTelegramChunk(body)
		pages++
		if pages == page {
			text = chunk
		}
		if rest == "" {
			break
		}
		body = rest
	}
	return text, pages
}

func telegramPreviewPage(payload telegramNotificationPayload, page int) (string, int) {
	text, pages := telegramPreviewChunk(payload, page)
	if page < 1 || page > pages {
		return "", pages
	}
	if !payload.hasTelegramCardHeader() {
		if pages > 1 {
			text += fmt.Sprintf("\n%d / %d", page, pages)
		}
		return text, pages
	}
	content := telegramMessageContent{
		From: payload.From, FromAddress: payload.FromAddress, Subject: payload.Subject,
		Body: text, Mailbox: payload.Mailbox, ReceivedAt: payload.SentAt,
	}
	if pages > 1 {
		content.PageLabel = fmt.Sprintf("第 %d 页，共 %d 页", page, pages)
	}
	return telegramCardHTML(content, true), pages
}

func (a *App) editTelegramMessage(ctx context.Context, token, chatID string, messageID int64, text string, asHTML bool, markup map[string]any) error {
	body := map[string]any{
		"chat_id":                  chatID,
		"message_id":               messageID,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	if asHTML {
		// Telegram 按解析实体后的字符数限长。卡片已在转义前限长，
		// 再截 HTML 会破坏标签或截断 &amp; 等实体。
		body["parse_mode"] = "HTML"
	} else {
		body["text"] = telegramTruncateRunes(text, 4000)
	}
	if markup != nil {
		body["reply_markup"] = markup
	}
	_, err := a.callTelegramAPI(ctx, token, "editMessageText", body)
	return err
}

func (a *App) answerTelegramCallback(ctx context.Context, token, callbackID, alert string) {
	if callbackID == "" {
		return
	}
	body := map[string]any{"callback_query_id": callbackID}
	if alert != "" {
		body["text"] = alert
		body["show_alert"] = true
	}
	if _, err := a.callTelegramAPI(ctx, token, "answerCallbackQuery", body); err != nil &&
		!strings.Contains(err.Error(), "query is too old") {
		a.log.Warn("Telegram callback answer failed", "error", err)
	}
}

func (a *App) sendTelegramPlain(ctx context.Context, token, chatID, text string) {
	a.sendTelegramPlainReply(ctx, token, chatID, text, 0)
}

func (a *App) sendTelegramPlainReply(ctx context.Context, token, chatID, text string, replyTo int64) {
	if strings.TrimSpace(text) == "" {
		return
	}
	body := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	if replyTo > 0 {
		body["reply_parameters"] = map[string]any{"message_id": replyTo, "allow_sending_without_reply": true}
	}
	_, _ = a.callTelegramAPI(ctx, token, "sendMessage", body)
}
