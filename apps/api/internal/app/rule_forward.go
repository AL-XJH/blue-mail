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
	"html"
	"io"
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
	ID                    string `json:"id"`
	Email                 string `json:"email"`
	VerificationMessageID string `json:"verificationMessageId,omitempty"`
	CodeHash              string `json:"codeHash,omitempty"`
	ExpiresAt             string `json:"expiresAt,omitempty"`
	VerifiedAt            string `json:"verifiedAt,omitempty"`
	LastSentAt            string `json:"lastSentAt,omitempty"`
	Attempts              int    `json:"attempts,omitempty"`
	CreatedAt             string `json:"createdAt"`
	UpdatedAt             string `json:"updatedAt"`
}

type forwardAddressRecord struct {
	State forwardAddressState
	Raw   string
}

var errForwardAddressLimit = errors.New("forward address limit reached")
var errRuleForwardAlreadyQueued = errors.New("rule forward already queued")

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

func isRuleForwardSource(source string) bool {
	return source == sendSourceRuleForward || strings.HasPrefix(source, sendSourceRuleForward+":")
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
	// 免验证码只适用于同一地址。登录查找使用的 normalizeEmail 会删除
	// 合法外域地址中的撇号等字符，不能用它证明目标地址属于当前用户。
	var owned bool
	if err := a.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM mailboxes m
 JOIN domains d ON d.id=m.domain_id WHERE m.address=? AND m.user_id=?
 AND m.status='active' AND d.status='active')`, strings.ToLower(email), user.ID).Scan(&owned); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to check mailbox ownership")
		return
	}
	if owned {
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
	domain := strings.TrimSpace(a.config().PublicHostname)
	if parts := strings.SplitN(mb.Address, "@", 2); len(parts) == 2 && parts[1] != "" {
		domain = parts[1]
	}
	messageID := fmt.Sprintf("<%s@%s>", newID("forward-verify"), domain)
	state := forwardAddressState{
		ID: id, Email: email, VerificationMessageID: messageID, CodeHash: string(codeHash), ExpiresAt: now.Add(forwardVerificationTTL).Format(time.RFC3339Nano),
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
	if err := a.enqueueForwardVerification(r.Context(), user, mb, state, code); err != nil {
		// 回滚到请求前的状态：冷却期（LastSentAt）和验证码必须一起退回去，
		// 否则用户手上没有可用验证码却要等整段冷却。用值做 CAS，避免把
		// 并发请求刚写进去的新状态覆盖成旧快照。
		// 发信入队前客户端可能已经断开，回滚仍需独立的有限时间。
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		current := jsonEncode(state)
		if previous != nil {
			ok, casErr := a.compareAndSwapForwardAddressState(cleanup, user.ID, current, *previous)
			if casErr != nil {
				a.log.Error("failed to roll back forward address state", "forwardAddress", id, "error", casErr)
			} else if !ok {
				a.log.Warn("forward address state changed concurrently, rollback skipped", "forwardAddress", id)
			}
		} else if delErr := a.deleteForwardAddressStateIfValue(cleanup, user.ID, id, current); delErr != nil {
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
			state.VerificationMessageID = ""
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

// 临时拒收的任务可能晚于下一次申请才恢复。只中继仍有效的那封验证邮件，
// 不需要解析 MIME 或在队列里另存验证码。
func (a *App) forwardVerificationActive(ctx context.Context, item sendQueueItem) (bool, error) {
	if len(item.Recipients) != 1 {
		return false, nil
	}
	email := item.Recipients[0]
	state, err := a.forwardAddressStateByID(ctx, item.UserID, forwardAddressID(email))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if state.Email != email || state.VerifiedAt != "" || state.CodeHash == "" || state.Attempts >= forwardVerificationMaxAttempts || !parseTime(state.ExpiresAt).After(a.now()) {
		return false, nil
	}
	if state.VerificationMessageID != "" {
		return state.VerificationMessageID == item.MessageID, nil
	}
	// 旧版未保存 Message-ID，排队时间不得早于最近一次申请。
	var created string
	if err := a.db.QueryRowContext(ctx, "SELECT created_at FROM send_queue WHERE id=?", item.ID).Scan(&created); err != nil {
		return false, err
	}
	requested := parseTime(state.LastSentAt)
	return !requested.IsZero() && !parseTime(created).Before(requested), nil
}

// 内联样式供移除样式表的邮件客户端使用。验证码保持单个文本节点，
// 只用字间距分隔数字，复制时不带空格，也不会丢失前导零。
// 收件端会整段移除含 @ 的样式表，单独保留自适应配色和窄屏排版。
func forwardVerificationHTML(code string) string {
	return `<!doctype html>
<html lang="zh-CN" dir="ltr"><head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light dark">
<style>
.bm-verify { color-scheme:light dark; font-size:1rem !important; padding:clamp(12px,5vw,24px) 10px !important; background-color:light-dark(#f4f7fb,#101827) !important; color:light-dark(#172b47,#f1f5f9) !important; }
.bm-verify-card { background-color:light-dark(#ffffff,#192538) !important; border-color:light-dark(#dce5f0,#465976) !important; border-top-color:light-dark(#3469c5,#85b4ff) !important; padding:clamp(12px,5vw,24px) !important; }
.bm-verify-card h1 { font-size:1.375rem !important; }
.bm-verify-card h1, .bm-verify-intro, .bm-verify-note, .bm-verify-safety { text-wrap:balance; }
.bm-verify-code { container-type:inline-size; background-color:light-dark(#eaf2ff,#203b62) !important; color:light-dark(#154da1,#dbeafe) !important; border-color:light-dark(#bfdbfe,#5475a6) !important; }
.bm-verify-code strong { font-size:clamp(20px,11vw,2.25rem) !important; font-size:clamp(18px,21cqi,2.25rem) !important; font-variant-numeric:tabular-nums; }
.bm-verify-code span, .bm-verify-note, .bm-verify-safety { font-size:0.875rem !important; }
.bm-verify-note b { background-color:light-dark(#eaf2ff,#203b62) !important; color:light-dark(#154da1,#dbeafe) !important; }
.bm-verify-note, .bm-verify-safety { color:light-dark(#485e79,#c5d1e1) !important; border-color:light-dark(#dce5f0,#465976) !important; }
</style>
<style>
@media (prefers-color-scheme:dark) {
  .bm-verify { background-color:#101827 !important; color:#f1f5f9 !important; }
  .bm-verify-card { background-color:#192538 !important; border-color:#465976 !important; border-top-color:#85b4ff !important; }
  .bm-verify-code, .bm-verify-note b { background-color:#203b62 !important; color:#dbeafe !important; border-color:#5475a6 !important; }
  .bm-verify-note, .bm-verify-safety { color:#c5d1e1 !important; border-color:#465976 !important; }
}
</style></head>
<body style="margin:0">
<div class="bm-verify" style="background-color:#f4f7fb;color:#172b47;padding:16px 10px;font-family:system-ui,Segoe UI,Arial,sans-serif;font-size:16px;line-height:1.6">
<div class="bm-verify-card" lang="zh-CN" dir="ltr" style="max-width:24rem;margin:0 auto;padding:16px 12px;text-align:center;background-color:#ffffff;border:1px solid #dce5f0;border-width:3px 1px 1px;border-color:#3469c5 #dce5f0 #dce5f0;border-radius:16px;box-shadow:0 4px 16px rgba(23,43,71,0.08)">
<h1 style="margin:0 0 8px;font-size:22px;line-height:1.35;font-weight:700"><span style="display:inline-block">自动转发</span><span style="display:inline-block">验证</span></h1>
<p class="bm-verify-intro" style="margin:0">你正在验证<span style="display:inline-block">此邮箱</span><span style="display:inline-block">作为</span><span style="display:inline-block">自动转发</span>目标。</p>
<p class="bm-verify-code" style="margin:16px 0;padding:12px 4px;text-align:center;background-color:#eaf2ff;color:#154da1;border:1px solid #bfdbfe;border-radius:10px">
<span style="display:block;font-size:14px;font-weight:600">验证码</span>
<strong dir="ltr" style="display:block;margin-top:4px;padding-left:0.1em;font-family:Consolas,Menlo,monospace;font-size:26px;letter-spacing:0.1em;line-height:1.25">` + html.EscapeString(code) + `</strong></p>
<p class="bm-verify-note" style="margin:0;padding-top:12px;border:1px solid #dce5f0;border-width:1px 0 0;color:#485e79;font-size:14px;line-height:1.65"><span style="display:inline-block">验证码</span> <b style="display:inline-block;white-space:nowrap;padding:1px 8px;border-radius:6px;background-color:#eaf2ff;color:#154da1">10 分钟</b><span style="display:inline-block;margin-left:0.32em">内有效。</span></p>
<p class="bm-verify-safety" style="margin:6px 0 0;color:#485e79;font-size:14px;line-height:1.65"><span style="display:inline-block">若非本人操作，</span><span style="display:inline-block">请忽略此邮件。</span></p>
</div></div></body></html>`
}

func (a *App) enqueueForwardVerification(ctx context.Context, user *User, mb *Mailbox, state forwardAddressState, code string) error {
	chargeID, err := a.recordSMTPRate(ctx, user, mb, 1)
	if err != nil {
		return err
	}
	refund := func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		a.releaseSMTPRateCharge(cleanup, chargeID)
	}
	now := a.now().UTC()
	email, messageID := state.Email, state.VerificationMessageID
	mimeBytes, err := BuildMIME(MIMEMessage{
		From: mb.Address, FromName: "BlueMail Email", To: []string{email}, Subject: "BlueMail Email 自动转发验证",
		Text:      "你正在验证此邮箱作为自动转发目标。\n\n验证码：" + code + "\n\n验证码 10 分钟内有效。若非本人操作，请忽略此邮件。",
		HTML:      forwardVerificationHTML(code),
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

// 前缀以冒号结尾，使用下一个 ASCII 字符作为上界。避免 LIKE 把下划线
// 当通配符或忽略用户 ID 的大小写，列表和限额使用相同的主键范围。
func forwardAddressKeyRange(userID string) (string, string) {
	base := forwardAddressSettingPrefix + strings.TrimSpace(userID)
	return base + ":", base + ";"
}

func (a *App) forwardAddressRecordsForUser(ctx context.Context, userID string) ([]forwardAddressRecord, error) {
	keyColumn := keyColumnSQL(databaseDriverSQLite)
	lo, hi := forwardAddressKeyRange(userID)
	rows, err := a.db.QueryContext(ctx, `SELECT value FROM system_settings WHERE `+keyColumn+`>=? AND `+keyColumn+`<?`, lo, hi)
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
	state, err := decodeForwardAddressState(id, raw)
	return state, raw, err
}

func decodeForwardAddressState(id, raw string) (forwardAddressState, error) {
	var state forwardAddressState
	if err := json.Unmarshal([]byte(raw), &state); err != nil || state.ID != id {
		return forwardAddressState{}, errors.New("invalid forward address state")
	}
	return state, nil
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
	lo, hi := forwardAddressKeyRange(userID)
	result, err := a.db.ExecContext(ctx, `INSERT INTO system_settings(`+keyColumn+`,value,updated_at)
		SELECT ?,?,? WHERE NOT EXISTS (SELECT 1 FROM system_settings WHERE `+keyColumn+`=?)
		AND (SELECT COUNT(1) FROM system_settings WHERE `+keyColumn+`>=? AND `+keyColumn+`<?) < ?`,
		key, jsonEncode(state), now, key, lo, hi, maxForwardAddresses)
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
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM system_settings WHERE `+keyColumn+`>=? AND `+keyColumn+`<?`, lo, hi).Scan(&total); err != nil {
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
	targets := dedupeEmails(recipients)
	if len(targets) == 0 {
		return true, nil
	}
	if len(targets) == 1 {
		state, err := a.forwardAddressStateByID(ctx, userID, forwardAddressID(targets[0]))
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return state.VerifiedAt != "" && strings.EqualFold(state.Email, targets[0]), err
	}
	// 每个用户最多保存十个地址。按完整设置键一次读取，保留地址、ID 和验证状态的逐项复核。
	if len(targets) > maxForwardAddresses {
		return false, nil
	}
	type targetKey struct{ id, key string }
	expected := make([]targetKey, len(targets))
	args := make([]any, len(targets))
	for i, email := range targets {
		id := forwardAddressID(email)
		expected[i] = targetKey{id, forwardAddressSettingKey(userID, id)}
		args[i] = expected[i].key
	}
	key := keyColumnSQL(a.config().DBDriver)
	marks := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
	rows, err := a.db.QueryContext(ctx, "SELECT "+key+",value FROM system_settings WHERE "+key+" IN ("+marks+")", args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	values := make(map[string]string, len(args))
	for rows.Next() {
		var k, raw string
		if err := rows.Scan(&k, &raw); err != nil {
			return false, err
		}
		values[k] = raw
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for i, recipient := range targets {
		raw, ok := values[expected[i].key]
		if !ok {
			return false, nil
		}
		state, err := decodeForwardAddressState(expected[i].id, raw)
		if err != nil {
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
	// 补同步和重复命中时只查邮箱及投递元数据，避免为跳过的邮件加载正文和收件人。
	// 用本地 ID 区分复用同一 RFC Message-ID 的邮件。并发入队仍由唯一键兜底。
	queueMessageID := "local:" + messageID
	source := ruleForwardSource(ruleID)
	var mb Mailbox
	var received string
	var queued bool
	err := a.db.QueryRowContext(ctx, `SELECT mb.id,mb.user_id,mb.address,mb.status,m.received_at,
        EXISTS (SELECT 1 FROM send_queue q WHERE q.mailbox_id=mb.id AND q.source=? AND q.message_id=? AND q.message_id<>'')
        FROM mailboxes mb JOIN messages m ON m.mailbox_id=mb.id WHERE mb.id=? AND m.id=?`,
		source, queueMessageID, mailboxID, messageID).Scan(&mb.ID, &mb.UserID, &mb.Address, &mb.Status, &received, &queued)
	if err != nil || mb.Status != "active" || queued || a.ruleDeliveryTooOld(parseTime(received)) {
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
	// 授权检查期间邮件可能发生变化，转发前复核正文对应的邮箱及收件时间。
	if stored.MailboxID != mb.ID || a.ruleDeliveryTooOld(stored.ReceivedAt) {
		return nil
	}
	mimeBytes, suppressed, err := a.ruleForwardMIME(ctx, messageID, stored, mb.Address)
	if err != nil || suppressed {
		return err
	}
	chargeID, err := a.recordSMTPRate(ctx, user, &mb, len(targets))
	if err != nil {
		return err
	}
	now := a.now().UTC()
	queueID, err := a.enqueueSend(ctx, sendQueueInput{
		UserID: user.ID, MailboxID: mb.ID, MessageID: queueMessageID, Source: source,
		MailFrom: mb.Address, HeaderFrom: stored.From, Recipients: targets, MIMEBytes: mimeBytes, Now: now,
	})
	if err != nil {
		// 并发转发只由成功插入的一方计费和记录审计。取消请求也要退还未入队的额度。
		a.releaseSMTPRateCharge(context.WithoutCancel(ctx), chargeID)
		if errors.Is(err, errRuleForwardAlreadyQueued) {
			return nil
		}
		return err
	}
	a.recordSendAudit(ctx, sendAuditAccepted, sendQueueStatusQueued, sendAuditInput{
		QueueID: queueID, UserID: user.ID, MailboxID: mb.ID, Source: source, MailFrom: mb.Address,
		HeaderFrom: stored.From, Recipients: targets,
	})
	return nil
}

func (a *App) ruleForwardMIME(ctx context.Context, messageID string, msg storedMessage, forwardedBy string) ([]byte, bool, error) {
	cfg := *a.config()
	var raw []byte
	if strings.TrimSpace(msg.RawPath) != "" {
		if safe, err := a.pathIsUnderMaildirRoot(msg.RawPath); err != nil {
			return nil, false, err
		} else if safe {
			// Maildir 可包含超过出站限制的原件。多读一字节判定超限，不能转发截断内容。
			file, err := os.Open(msg.RawPath)
			if err == nil {
				raw, err = io.ReadAll(io.LimitReader(file, outboundMessageSizeLimit(cfg)+1))
				_ = file.Close()
				if err != nil {
					return nil, false, err
				}
				if err := validateOutboundMessageSize(cfg, int64(len(raw))); err != nil {
					return nil, false, err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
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
	// 重建 MIME 和添加转发头都可能使报文超限。扣额度前检查最终字节数。
	wire, suppressed, err := prepareRuleForwardMIME(raw, forwardedBy)
	if err != nil || suppressed {
		return nil, suppressed, err
	}
	if err := validateOutboundMessageSize(cfg, int64(len(wire))); err != nil {
		return nil, false, err
	}
	return wire, false, nil
}

func prepareRuleForwardMIME(raw []byte, forwardedBy string) ([]byte, bool, error) {
	message, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, false, err
	}
	for key, values := range message.Header {
		name := strings.TrimSpace(key)
		for _, value := range values {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			if strings.EqualFold(name, "X-BlueMail-Auto-Forwarded") ||
				(strings.EqualFold(name, "Auto-Submitted") && !strings.EqualFold(value, "no")) {
				return nil, true, nil
			}
		}
	}
	prefix := fmt.Sprintf("Auto-Submitted: auto-generated\r\nX-BlueMail-Auto-Forwarded: %s\r\nX-Auto-Response-Suppress: All\r\n", normalizeEmail(forwardedBy))
	forwarded := make([]byte, 0, len(prefix)+len(raw))
	forwarded = append(forwarded, prefix...)
	// 只删除顶层密送头和它的续行，保留其余字段的顺序、折行及正文原始字节。
	drop := false
	for len(raw) > 0 {
		end := bytes.IndexByte(raw, '\n') + 1
		if end == 0 {
			end = len(raw)
		}
		line := raw[:end]
		if bytes.Equal(line, []byte("\r\n")) || bytes.Equal(line, []byte("\n")) {
			forwarded = append(forwarded, raw...)
			break
		}
		if line[0] != ' ' && line[0] != '\t' {
			key, _, _ := bytes.Cut(line, []byte(":"))
			key = bytes.TrimSpace(key)
			drop = bytes.EqualFold(key, []byte("Bcc")) || bytes.EqualFold(key, []byte("Resent-Bcc"))
		}
		if !drop {
			forwarded = append(forwarded, line...)
		}
		raw = raw[end:]
	}
	return forwarded, false, nil
}
