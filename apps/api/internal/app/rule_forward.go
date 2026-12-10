package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	netmail "net/mail"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	maxRuleForwardRecipients       = 5
	maxForwardAddresses            = 10
	forwardVerificationTTL         = 10 * time.Minute
	forwardVerificationCooldown    = time.Minute
	forwardVerificationMaxAttempts = 5
	forwardAddressSettingPrefix    = "mail_forward_address:"
)

type ForwardAddress struct {
	ID         string     `json:"id"`
	Email      string     `json:"email"`
	Verified   bool       `json:"verified"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	VerifiedAt *time.Time `json:"verifiedAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
}

type forwardAddressState struct {
	ID         string `json:"id"`
	Email      string `json:"email"`
	CodeHash   string `json:"codeHash,omitempty"`
	ExpiresAt  string `json:"expiresAt,omitempty"`
	VerifiedAt string `json:"verifiedAt,omitempty"`
	LastSentAt string `json:"lastSentAt,omitempty"`
	Attempts   int    `json:"attempts,omitempty"`
	CreatedAt  string `json:"createdAt"`
	UpdatedAt  string `json:"updatedAt"`
}

type forwardAddressRecord struct {
	State forwardAddressState
	Raw   string
}

var errForwardAddressLimit = errors.New("forward address limit reached")

func normalizeRuleForwardAddress(value string) string {
	address, err := netmail.ParseAddress(strings.TrimSpace(value))
	if err != nil {
		return ""
	}
	// 转发目标同样是外域收件人：只归一化域，保留 local part（o'brien@…）。
	email := normalizeRecipientAddress(address.Address)
	if !validRecipientAddress(email) {
		return ""
	}
	return email
}

func ruleForwardRecipients(actions []MailRuleAction) []string {
	recipients := make([]string, 0, len(actions))
	for _, action := range actions {
		if action.Type == "forward" {
			recipients = append(recipients, normalizeRuleForwardAddress(action.Value))
		}
	}
	return dedupeEmails(recipients)
}

func ruleForwardSource(ruleID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(ruleID)))
	return fmt.Sprintf("%s:%x", sendSourceRuleForward, sum[:8])
}

func forwardAddressID(email string) string {
	sum := sha256.Sum256([]byte(normalizeRuleForwardAddress(email)))
	return hex.EncodeToString(sum[:16])
}

func forwardAddressSettingKey(userID, id string) string {
	return forwardAddressSettingPrefix + strings.TrimSpace(userID) + ":" + strings.TrimSpace(id)
}

func (a *App) handleListForwardAddresses(w http.ResponseWriter, r *http.Request) {
	items, err := a.forwardAddressesForUser(r.Context(), currentUser(r).ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load forward addresses")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleRequestForwardAddressVerification(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		Email string `json:"email"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	email := normalizeRuleForwardAddress(req.Email)
	if email == "" {
		badRequest(w, errors.New("invalid forward address"))
		return
	}
	records, err := a.forwardAddressRecordsForUser(r.Context(), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load forward addresses")
		return
	}
	id := forwardAddressID(email)
	var previous *forwardAddressState
	var previousRaw string
	for index := range records {
		if records[index].State.ID == id {
			copy := records[index].State
			previous = &copy
			previousRaw = records[index].Raw
			break
		}
	}
	if previous == nil && len(records) >= maxForwardAddresses {
		badRequest(w, fmt.Errorf("at most %d forward addresses are allowed", maxForwardAddresses))
		return
	}
	if previous != nil && previous.VerifiedAt != "" {
		respondJSON(w, http.StatusOK, forwardAddressFromState(*previous))
		return
	}

	now := a.now().UTC()
	if previous != nil && previous.LastSentAt != "" && parseTime(previous.LastSentAt).After(now.Add(-forwardVerificationCooldown)) {
		respondError(w, http.StatusTooManyRequests, "verification code was sent recently")
		return
	}
	owned, err := a.mailboxByAddress(r.Context(), email)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusInternalServerError, "failed to check mailbox ownership")
		return
	}
	if owned != nil && owned.UserID == user.ID {
		state := forwardAddressState{ID: id, Email: email, VerifiedAt: now.Format(time.RFC3339Nano), CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano)}
		if previous != nil {
			state.CreatedAt = previous.CreatedAt
		}
		saved, err := a.saveForwardAddressState(r.Context(), user.ID, previousRaw, state)
		if errors.Is(err, errForwardAddressLimit) {
			badRequest(w, fmt.Errorf("at most %d forward addresses are allowed", maxForwardAddresses))
			return
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to save forward address")
			return
		}
		if !saved {
			respondError(w, http.StatusConflict, "forward address changed concurrently; retry")
			return
		}
		respondJSON(w, http.StatusOK, forwardAddressFromState(state))
		return
	}
	if strings.TrimSpace(a.config().SMTPHost) == "" {
		badRequest(w, errors.New("SMTP host is not configured"))
		return
	}
	mb, err := a.mailboxForUser(r.Context(), user.ID)
	if err != nil {
		badRequest(w, errors.New("an active mailbox is required"))
		return
	}
	code, err := randomForwardVerificationCode()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to generate verification code")
		return
	}
	codeHash, err := bcrypt.GenerateFromPassword([]byte(code), bcrypt.DefaultCost)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to secure verification code")
		return
	}
	createdAt := now.Format(time.RFC3339Nano)
	if previous != nil && previous.CreatedAt != "" {
		createdAt = previous.CreatedAt
	}
	state := forwardAddressState{
		ID: id, Email: email, CodeHash: string(codeHash), ExpiresAt: now.Add(forwardVerificationTTL).Format(time.RFC3339Nano),
		LastSentAt: now.Format(time.RFC3339Nano), CreatedAt: createdAt, UpdatedAt: now.Format(time.RFC3339Nano),
	}
	// #31：重发不能重置已用尝试次数，否则每分钟重发一次即可无限猜码。
	if previous != nil {
		state.Attempts = previous.Attempts
	}
	saved, err := a.saveForwardAddressState(r.Context(), user.ID, previousRaw, state)
	if errors.Is(err, errForwardAddressLimit) {
		badRequest(w, fmt.Errorf("at most %d forward addresses are allowed", maxForwardAddresses))
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save forward address")
		return
	}
	if !saved {
		respondError(w, http.StatusConflict, "forward address changed concurrently; retry")
		return
	}
	if err := a.enqueueForwardVerification(r.Context(), user, mb, email, code); err != nil {
		// 回滚到请求前的状态：冷却期（LastSentAt）和验证码必须一起退回去，
		// 否则用户手上没有可用验证码却要等整段冷却。用值做 CAS，避免把
		// 并发请求刚写进去的新状态覆盖成旧快照。
		current := jsonEncode(state)
		if previous != nil {
			ok, casErr := a.compareAndSwapForwardAddressState(r.Context(), user.ID, current, *previous)
			if casErr != nil {
				a.log.Error("failed to roll back forward address state", "forwardAddress", id, "error", casErr)
			} else if !ok {
				a.log.Warn("forward address state changed concurrently, rollback skipped", "forwardAddress", id)
			}
		} else if delErr := a.deleteForwardAddressStateIfValue(r.Context(), user.ID, id, current); delErr != nil {
			a.log.Error("failed to delete forward address state after queue failure", "forwardAddress", id, "error", delErr)
		}
		respondError(w, http.StatusBadGateway, "failed to queue verification email")
		return
	}
	respondJSON(w, http.StatusAccepted, forwardAddressFromState(state))
}

func (a *App) handleVerifyForwardAddress(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	var req struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	code := strings.TrimSpace(req.Code)
	for attempt := 0; attempt < 8; attempt++ {
		state, raw, err := a.forwardAddressStateByIDWithRaw(r.Context(), user.ID, id)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				respondError(w, http.StatusNotFound, "forward address not found")
			} else {
				respondError(w, http.StatusInternalServerError, "failed to load forward address")
			}
			return
		}
		if state.VerifiedAt != "" {
			respondJSON(w, http.StatusOK, forwardAddressFromState(state))
			return
		}
		now := a.now().UTC()
		if state.ExpiresAt == "" || !parseTime(state.ExpiresAt).After(now) {
			badRequest(w, errors.New("verification code expired"))
			return
		}
		if state.Attempts >= forwardVerificationMaxAttempts {
			respondError(w, http.StatusTooManyRequests, "too many verification attempts")
			return
		}
		valid := bcrypt.CompareHashAndPassword([]byte(state.CodeHash), []byte(code)) == nil
		if valid {
			state.CodeHash = ""
			state.ExpiresAt = ""
			state.LastSentAt = ""
			state.Attempts = 0
			state.VerifiedAt = now.Format(time.RFC3339Nano)
		} else {
			state.Attempts++
		}
		state.UpdatedAt = now.Format(time.RFC3339Nano)
		updated, err := a.compareAndSwapForwardAddressState(r.Context(), user.ID, raw, state)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to verify forward address")
			return
		}
		if !updated {
			continue
		}
		if !valid {
			respondError(w, http.StatusUnauthorized, "invalid verification code")
			return
		}
		respondJSON(w, http.StatusOK, forwardAddressFromState(state))
		return
	}
	respondError(w, http.StatusConflict, "verification state changed; retry")
}

func (a *App) handleDeleteForwardAddress(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	state, err := a.forwardAddressStateByID(r.Context(), user.ID, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "forward address not found")
		} else {
			respondError(w, http.StatusInternalServerError, "failed to load forward address")
		}
		return
	}
	// 删掉仍被规则引用的转发地址，等于让那些规则悄悄失效：enqueueRuleForward
	// 找不到验证记录就 return nil，邮件照收，转发永远不发，而且没有任何提示。
	rules, err := a.forwardAddressReferencedRules(r.Context(), user.ID, state.Email)
	if err != nil {
		// 查不到规则就不能断言「没人用」：放行删除会把引用它的规则变哑巴。
		respondError(w, http.StatusInternalServerError, "failed to check forward address references")
		return
	}
	if len(rules) > 0 {
		respondError(w, http.StatusConflict, "该转发地址仍被收件规则使用："+strings.Join(rules, "、")+"。请先修改或删除这些规则。")
		return
	}
	if err := a.deleteForwardAddressState(r.Context(), user.ID, id); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete forward address")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// forwardAddressReferencedRules 返回 actions 中包含该转发地址的规则名。
// 查询失败必须返回错误：调用方拿它当「能不能删」的依据，把错误当成
// 「没有规则引用」会让删除放行、引用它的规则静默失效。
func (a *App) forwardAddressReferencedRules(ctx context.Context, userID, email string) ([]string, error) {
	target := normalizeRuleForwardAddress(email)
	if target == "" {
		return nil, nil
	}
	rows, err := a.db.QueryContext(ctx, `SELECT name,actions_json,action FROM mail_rules WHERE user_id=? ORDER BY created_at,id`, userID)
	if err != nil {
		a.log.Warn("failed to load rules for forward address", "user", userID, "error", err)
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name, actionsJSON, legacyAction string
		if err := rows.Scan(&name, &actionsJSON, &legacyAction); err != nil {
			return nil, err
		}
		for _, recipient := range ruleForwardRecipients(decodeRuleActions(actionsJSON, legacyAction)) {
			if strings.EqualFold(recipient, target) {
				names = append(names, name)
				break
			}
		}
	}
	return names, rows.Err()
}

func (a *App) enqueueForwardVerification(ctx context.Context, user *User, mb *Mailbox, email, code string) error {
	chargeID, err := a.recordSMTPRate(ctx, user, mb, 1)
	if err != nil {
		return err
	}
	refund := func() { a.releaseSMTPRateCharge(ctx, chargeID) }
	now := a.now().UTC()
	domain := strings.TrimSpace(a.config().PublicHostname)
	if parts := strings.SplitN(mb.Address, "@", 2); len(parts) == 2 && parts[1] != "" {
		domain = parts[1]
	}
	messageID := fmt.Sprintf("<%s@%s>", newID("forward-verify"), domain)
	mimeBytes, err := BuildMIME(MIMEMessage{
		From: mb.Address, FromName: "BlueMail Email", To: []string{email}, Subject: "BlueMail Email 自动转发验证",
		Text:      "你正在验证此邮箱作为自动转发目标。\n\n验证码：" + code + "\n\n验证码 10 分钟内有效。若非本人操作，请忽略此邮件。",
		HTML:      "<p>你正在验证此邮箱作为自动转发目标。</p><p>验证码：<strong>" + code + "</strong></p><p>验证码 10 分钟内有效。若非本人操作，请忽略此邮件。</p>",
		MessageID: messageID, Date: now,
	})
	if err != nil {
		refund()
		return err
	}
	mimeBytes = append([]byte("Auto-Submitted: auto-generated\r\n"), mimeBytes...)
	queueID, err := a.enqueueSend(ctx, sendQueueInput{
		UserID: user.ID, MailboxID: mb.ID, MessageID: messageID, Source: sendSourceForwardVerification,
		MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{email}, MIMEBytes: mimeBytes, Now: now,
	})
	if err != nil {
		refund()
		return err
	}
	if queueID == "" {
		// SMTP 未配置时 enqueueSend 直接返回空 ID、什么都没入队：不能留下
		// accepted/queued 的假审计，已扣额度也要退回让调用方回滚状态。
		refund()
		return errors.New("failed to queue verification email")
	}
	a.recordSendAudit(ctx, sendAuditAccepted, sendQueueStatusQueued, sendAuditInput{
		QueueID: queueID, UserID: user.ID, MailboxID: mb.ID, Source: sendSourceForwardVerification, MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{email},
	})
	return nil
}

func randomForwardVerificationCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func (a *App) forwardAddressRecordsForUser(ctx context.Context, userID string) ([]forwardAddressRecord, error) {
	keyColumn := keyColumnSQL(databaseDriverSQLite)
	rows, err := a.db.QueryContext(ctx, `SELECT value FROM system_settings WHERE `+keyColumn+` LIKE ?`, forwardAddressSettingPrefix+strings.TrimSpace(userID)+":%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []forwardAddressRecord{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var item forwardAddressState
		if json.Unmarshal([]byte(raw), &item) == nil && item.ID != "" && item.Email != "" {
			items = append(items, forwardAddressRecord{State: item, Raw: raw})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].State.CreatedAt < items[j].State.CreatedAt })
	return items, rows.Err()
}

func (a *App) forwardAddressStatesForUser(ctx context.Context, userID string) ([]forwardAddressState, error) {
	records, err := a.forwardAddressRecordsForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	items := make([]forwardAddressState, 0, len(records))
	for _, record := range records {
		items = append(items, record.State)
	}
	return items, nil
}

func (a *App) forwardAddressesForUser(ctx context.Context, userID string) ([]ForwardAddress, error) {
	states, err := a.forwardAddressStatesForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	items := make([]ForwardAddress, 0, len(states))
	for _, state := range states {
		items = append(items, forwardAddressFromState(state))
	}
	return items, nil
}

func (a *App) forwardAddressStateByID(ctx context.Context, userID, id string) (forwardAddressState, error) {
	state, _, err := a.forwardAddressStateByIDWithRaw(ctx, userID, id)
	return state, err
}

func (a *App) forwardAddressStateByIDWithRaw(ctx context.Context, userID, id string) (forwardAddressState, string, error) {
	keyColumn := keyColumnSQL(databaseDriverSQLite)
	var raw string
	if err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE `+keyColumn+`=?`, forwardAddressSettingKey(userID, id)).Scan(&raw); err != nil {
		return forwardAddressState{}, "", err
	}
	var state forwardAddressState
	if err := json.Unmarshal([]byte(raw), &state); err != nil || state.ID != id {
		return forwardAddressState{}, "", errors.New("invalid forward address state")
	}
	return state, raw, nil
}

// saveForwardAddressState 在 previous 非空时按旧值做 CAS，空值时条件插入：
// 插入与地址数量上限在同一个 SQLite 语句里完成，避免并发请求越过上限或覆盖
// 并发写入的验证状态。返回 false 表示本次未写入：并发改动（err 为 nil）或
// 已达上限（errForwardAddressLimit）。
func (a *App) saveForwardAddressState(ctx context.Context, userID, previous string, state forwardAddressState) (bool, error) {
	keyColumn := keyColumnSQL(databaseDriverSQLite)
	now := a.now().UTC().Format(time.RFC3339Nano)
	key := forwardAddressSettingKey(userID, state.ID)
	if previous != "" {
		return a.compareAndSwapForwardAddressState(ctx, userID, previous, state)
	}
	prefix := forwardAddressSettingPrefix + strings.TrimSpace(userID) + ":"
	result, err := a.db.ExecContext(ctx, `INSERT INTO system_settings(`+keyColumn+`,value,updated_at)
		SELECT ?,?,? WHERE NOT EXISTS (SELECT 1 FROM system_settings WHERE `+keyColumn+`=?)
		AND (SELECT COUNT(1) FROM system_settings WHERE `+keyColumn+` LIKE ?) < ?`,
		key, jsonEncode(state), now, key, prefix, maxForwardAddresses)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if count == 1 {
		return true, nil
	}
	var exists int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM system_settings WHERE `+keyColumn+`=?`, key).Scan(&exists); err != nil {
		return false, err
	}
	if exists > 0 {
		// 同一地址已被并发请求写入：不覆盖它，交给调用方重试读取最新状态。
		return false, nil
	}
	var total int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM system_settings WHERE `+keyColumn+` LIKE ?`, prefix).Scan(&total); err != nil {
		return false, err
	}
	if total >= maxForwardAddresses {
		return false, errForwardAddressLimit
	}
	return false, nil
}

func (a *App) compareAndSwapForwardAddressState(ctx context.Context, userID, previous string, state forwardAddressState) (bool, error) {
	keyColumn := keyColumnSQL(databaseDriverSQLite)
	result, err := a.db.ExecContext(ctx, `UPDATE system_settings SET value=?,updated_at=? WHERE `+keyColumn+`=? AND value=?`,
		jsonEncode(state), a.now().UTC().Format(time.RFC3339Nano), forwardAddressSettingKey(userID, state.ID), previous)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (a *App) deleteForwardAddressState(ctx context.Context, userID, id string) error {
	keyColumn := keyColumnSQL(databaseDriverSQLite)
	_, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE `+keyColumn+`=?`, forwardAddressSettingKey(userID, id))
	return err
}

// deleteForwardAddressStateIfValue 只在当前值仍是调用方写入的那份时才删：
// 回滚不能把并发请求新写的状态删掉。
func (a *App) deleteForwardAddressStateIfValue(ctx context.Context, userID, id, value string) error {
	keyColumn := keyColumnSQL(databaseDriverSQLite)
	_, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE `+keyColumn+`=? AND value=?`, forwardAddressSettingKey(userID, id), value)
	return err
}

func forwardAddressFromState(state forwardAddressState) ForwardAddress {
	item := ForwardAddress{ID: state.ID, Email: state.Email, Verified: state.VerifiedAt != "", CreatedAt: parseTime(state.CreatedAt)}
	if state.ExpiresAt != "" {
		expires := parseTime(state.ExpiresAt)
		item.ExpiresAt = &expires
	}
	if state.VerifiedAt != "" {
		verified := parseTime(state.VerifiedAt)
		item.VerifiedAt = &verified
	}
	return item
}

func (a *App) ruleForwardAddressesVerified(ctx context.Context, userID string, recipients []string) (bool, error) {
	for _, recipient := range dedupeEmails(recipients) {
		state, err := a.forwardAddressStateByID(ctx, userID, forwardAddressID(recipient))
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return false, err
		}
		if state.VerifiedAt == "" || !strings.EqualFold(state.Email, recipient) {
			return false, nil
		}
	}
	return true, nil
}

// ruleDeliveryTooOld 判断这封信是否「补同步进来的旧邮件」。阈值与 Telegram
// 推送共用 BLUE_MAIL_TELEGRAM_NOTIFY_MAX_AGE_MINUTES（0 = 不限制）；时间解析不出来
// 时按新邮件处理，宁可多发一封也不吞掉。
func (a *App) ruleDeliveryTooOld(receivedAt time.Time) bool {
	maxAge := a.config().TelegramNotifyMaxAgeMinutes
	if maxAge <= 0 || receivedAt.IsZero() {
		return false
	}
	return a.now().Sub(receivedAt) > time.Duration(maxAge)*time.Minute
}

func (a *App) enqueueRuleForward(ctx context.Context, mailboxID, messageID, ruleID string, recipients []string) error {
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil || mb.Status != "active" {
		return err
	}
	user, err := a.userByID(ctx, mb.UserID)
	if err != nil {
		return err
	}
	if user.Disabled || !userHasPermission(user, PermissionMailRules) {
		return nil
	}
	// 转发等于用这个邮箱再发一封出去：没有发信权限 / 邮箱访问权限时不做，
	// 否则「只有规则权限」的账号就能把收到的信全部转发出去。
	if !userHasPermission(user, PermissionMailSend) || !userHasPermission(user, PermissionMailAccess) || !userHasPermission(user, PermissionMailRead) {
		return nil
	}
	if verified, err := a.ruleForwardAddressesVerified(ctx, user.ID, recipients); err != nil || !verified {
		return err
	}

	targets := make([]string, 0, len(recipients))
	for _, recipient := range dedupeEmails(recipients) {
		if !strings.EqualFold(recipient, mb.Address) {
			targets = append(targets, recipient)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	if len(targets) > maxRuleForwardRecipients {
		return fmt.Errorf("too many forward recipients: max %d", maxRuleForwardRecipients)
	}

	stored, err := a.storedMessageByID(ctx, messageID)
	if err != nil {
		return err
	}
	// 转发与 Telegram 推送同口径：只转发「新到的信」。外部 IMAP 首同步 /
	// Maildir 补扫会把几周前的旧邮件整批导进来，转发规则一开就会把这些历史信
	// 全部发到外部地址（推送侧早有年龄门，转发以前没有）。
	if a.ruleDeliveryTooOld(stored.ReceivedAt) {
		return nil
	}
	// 去重键必须用本地 message id：两封不同邮件复用同一个 RFC Message-ID 时，
	// 用 header 里的 ID 会让第二封的转发直接被判成重复而丢掉。
	queueMessageID := "local:" + messageID
	source := ruleForwardSource(ruleID)
	var existing int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM send_queue WHERE mailbox_id=? AND source=? AND message_id=?`, mailboxID, source, queueMessageID).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return nil
	}

	mimeBytes, suppressed, err := a.ruleForwardMIME(ctx, messageID, stored, mb.Address)
	if err != nil || suppressed {
		return err
	}
	chargeID, err := a.recordSMTPRate(ctx, user, mb, len(targets))
	if err != nil {
		return err
	}
	now := a.now().UTC()
	queueID, err := a.enqueueSend(ctx, sendQueueInput{
		UserID: user.ID, MailboxID: mb.ID, MessageID: queueMessageID, Source: source,
		MailFrom: mb.Address, HeaderFrom: stored.From, Recipients: targets, MIMEBytes: mimeBytes, Now: now,
	})
	if err != nil {
		a.releaseSMTPRateCharge(ctx, chargeID)
		return err
	}
	if queueID == "" {
		// SMTP 未配置时 enqueueSend 直接返回空 ID、什么都没入队：审计不能再
		// 记一条 accepted/queued（以前先记后入队，失败与未配置都留下假审计），
		// 已经扣掉的额度也要退回去。
		a.releaseSMTPRateCharge(ctx, chargeID)
		return nil
	}
	a.recordSendAudit(ctx, sendAuditAccepted, sendQueueStatusQueued, sendAuditInput{
		QueueID: queueID, UserID: user.ID, MailboxID: mb.ID, Source: source, MailFrom: mb.Address,
		HeaderFrom: stored.From, Recipients: targets,
	})
	return nil
}

func (a *App) ruleForwardMIME(ctx context.Context, messageID string, msg storedMessage, forwardedBy string) ([]byte, bool, error) {
	var raw []byte
	if strings.TrimSpace(msg.RawPath) != "" {
		if safe, err := a.pathIsUnderMaildirRoot(msg.RawPath); err != nil {
			return nil, false, err
		} else if safe {
			raw, err = os.ReadFile(msg.RawPath)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, false, err
			}
		}
	}
	if len(raw) == 0 {
		attachments, err := a.attachmentInputsForMessage(ctx, messageID)
		if err != nil {
			return nil, false, err
		}
		raw, err = BuildMIME(MIMEMessage{
			From: msg.From, FromName: msg.FromName, To: msg.To, CC: msg.CC, BCC: msg.BCC,
			Subject: msg.Subject, Text: msg.BodyText, HTML: msg.BodyHTML, MessageID: msg.MessageID,
			Date: messageDate(msg), Attachments: attachments,
		})
		if err != nil {
			return nil, false, err
		}
	}
	return prepareRuleForwardMIME(raw, forwardedBy)
}

func prepareRuleForwardMIME(raw []byte, forwardedBy string) ([]byte, bool, error) {
	message, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, false, err
	}
	if value := strings.ToLower(strings.TrimSpace(message.Header.Get("Auto-Submitted"))); value != "" && value != "no" {
		return nil, true, nil
	}
	if strings.TrimSpace(message.Header.Get("X-BlueMail-Auto-Forwarded")) != "" {
		return nil, true, nil
	}
	prefix := fmt.Sprintf("Auto-Submitted: auto-generated\r\nX-BlueMail-Auto-Forwarded: %s\r\nX-Auto-Response-Suppress: All\r\n", normalizeEmail(forwardedBy))
	forwarded := make([]byte, 0, len(prefix)+len(raw))
	forwarded = append(forwarded, prefix...)
	forwarded = append(forwarded, raw...)
	return forwarded, false, nil
}
