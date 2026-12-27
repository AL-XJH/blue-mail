package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
)

type MailboxApplyOptions struct {
	Enabled          bool     `json:"enabled"`
	Domains          []Domain `json:"domains"`
	ReservedPrefixes []string `json:"reservedPrefixes,omitempty"`
}

func (a *App) handleMailboxApplyOptions(w http.ResponseWriter, r *http.Request) {
	domains, err := a.mailboxApplyDomains(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load domains")
		return
	}
	respondJSON(w, http.StatusOK, MailboxApplyOptions{
		Enabled:          a.config().UserMailboxApplyEnabled,
		Domains:          domains,
		ReservedPrefixes: parseReservedPrefixes(a.config().ReservedMailboxPrefixes),
	})
}

func (a *App) handleApplyMailbox(w http.ResponseWriter, r *http.Request) {
	if !a.config().UserMailboxApplyEnabled {
		respondError(w, http.StatusForbidden, "当前未开放邮箱申请")
		return
	}
	user := currentUser(r)
	var req struct {
		DomainID    string `json:"domainId"`
		LocalPart   string `json:"localPart"`
		DisplayName string `json:"displayName"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	domainID := strings.TrimSpace(req.DomainID)
	if domainID == "" {
		badRequest(w, errors.New("请选择域名"))
		return
	}
	localPart, err := requireCleanLocalPart(req.LocalPart)
	if err != nil {
		badRequest(w, err)
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if err := validateDisplayText(displayName, 0, false); err != nil {
		badRequest(w, errors.New("displayName contains disallowed characters"))
		return
	}
	if len([]rune(displayName)) > 80 {
		badRequest(w, errors.New("displayName must be at most 80 characters"))
		return
	}
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	cfg := a.config()
	if !cfg.UserMailboxApplyEnabled || !slices.Contains(cleanIDList(strings.Split(cfg.UserMailboxDomainIDs, ",")), domainID) {
		respondError(w, http.StatusForbidden, "该域名不可用")
		return
	}
	if slices.Contains(parseReservedPrefixes(cfg.ReservedMailboxPrefixes), localPart) {
		respondError(w, http.StatusForbidden, "localPart is reserved")
		return
	}
	// Take the same user lock as password changes before reading grants or
	// counting mailboxes. A reset must include this mailbox or precede it.
	query := "SELECT password_hash,role,mailbox_quota_bonus FROM users WHERE id=? AND disabled=0"
	switch cfg.DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	fresh := &User{ID: user.ID}
	var passwordHash string
	err = tx.QueryRowContext(ctx, query, user.ID).Scan(&passwordHash, &fresh.Role, &fresh.MailboxQuotaBonus)
	if errors.Is(err, sql.ErrNoRows) {
		w.Header().Set("X-BlueMail-Session", "expired")
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	if _, ok := a.requireSessionTx(w, r, tx, user.ID); !ok {
		return
	}
	if err := a.attachUserGrants(ctx, tx, fresh); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load permissions")
		return
	}
	if !userHasPermission(fresh, PermissionMailboxApply) {
		respondError(w, http.StatusForbidden, "permission required")
		return
	}
	// Preserve the duplicate-address response even when today's quota is full.
	var existing int
	err = tx.QueryRowContext(ctx, "SELECT 1 FROM mailboxes WHERE domain_id=? AND local_part=?", domainID, localPart).Scan(&existing)
	if err == nil {
		respondError(w, http.StatusConflict, "该邮箱地址已被占用")
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusInternalServerError, "failed to check mailbox")
		return
	}
	mailboxID, err := a.createMailboxWithPasswordHashTx(ctx, tx, user.ID, domainID, localPart, displayName, passwordHash, 1024, "active", fresh)
	if err != nil {
		if errors.Is(err, errInactiveDomain) {
			respondError(w, http.StatusForbidden, "该域名不可用")
			return
		}
		if errors.Is(err, errInvalidMailboxLocalPart) || errors.Is(err, errReservedMailboxLocalPart) {
			badRequest(w, err)
			return
		}
		if errors.Is(err, errMailboxAddressIsLogin) || errors.Is(err, errMailboxAddressIsAlias) {
			respondError(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, errMailboxCountLimitReached) {
			respondError(w, http.StatusConflict, mailboxCountLimitMessage())
			return
		}
		if errors.Is(err, errMailboxDailyLimitReached) {
			respondError(w, http.StatusTooManyRequests, mailboxDailyLimitMessage(fresh))
			return
		}
		if isUniqueViolation(err) {
			respondError(w, http.StatusConflict, "该邮箱地址已被占用")
			return
		}
		a.log.Error("failed to create applied mailbox", "user", user.ID, "domain", domainID, "local_part", localPart, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create mailbox")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create mailbox")
		return
	}
	mailbox, err := a.mailboxByID(r.Context(), mailboxID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox")
		return
	}
	respondJSON(w, http.StatusCreated, mailbox)
}

func (a *App) mailboxApplyDomains(ctx context.Context) ([]Domain, error) {
	if !a.config().UserMailboxApplyEnabled {
		return []Domain{}, nil
	}
	ids := cleanIDList(strings.Split(a.config().UserMailboxDomainIDs, ","))
	if len(ids) == 0 {
		return []Domain{}, nil
	}
	items := make([]Domain, 0, len(ids))
	for _, id := range ids {
		domain, err := a.domainByID(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if domain.Status == "active" {
			items = append(items, *domain)
		}
	}
	return items, nil
}

func (a *App) handleListContacts(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) > 200 {
		badRequest(w, errors.New("search query is too long"))
		return
	}
	query := `SELECT id,user_id,name,email,note,created_at FROM contacts WHERE user_id=?`
	args := []any{user.ID}
	if q != "" {
		like := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(q) + "%"
		query += ` AND (LOWER(name) LIKE LOWER(?) ESCAPE '!' OR LOWER(email) LIKE LOWER(?) ESCAPE '!' OR LOWER(note) LIKE LOWER(?) ESCAPE '!')`
		args = append(args, like, like, like)
	}
	query += ` ORDER BY LOWER(name),LOWER(email),id`
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load contacts")
		return
	}
	defer rows.Close()
	items := []Contact{}
	for rows.Next() {
		item, err := scanContact(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan contacts")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleCreateContact(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		Name  string `json:"name"`
		Email string `json:"email"`
		Note  string `json:"note"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	email, emailErr := normalizeEmailStrict(req.Email)
	if emailErr != nil || email == "" || !validRecipientAddress(email) {
		badRequest(w, errors.New("invalid email"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = email
	}
	if err := validateDisplayText(name, 120, false); err != nil {
		badRequest(w, errors.New("name contains disallowed characters or is too long"))
		return
	}
	note := strings.TrimSpace(req.Note)
	if err := validateDisplayText(note, 2000, true); err != nil {
		badRequest(w, errors.New("note contains disallowed characters or is too long"))
		return
	}
	id := newID("ctc")
	now := a.now().UTC().Format(time.RFC3339Nano)
	query := upsertSQL(a.config().DBDriver, `INSERT INTO contacts(id,user_id,name,email,note,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, `(user_id,email)`,
		`name=excluded.name,note=excluded.note,updated_at=excluded.updated_at`,
		`name=VALUES(name),note=VALUES(note),updated_at=VALUES(updated_at)`)
	_, err := a.db.ExecContext(r.Context(), query,
		id, user.ID, name, email, note, now, now)
	if err != nil {
		// 库写入失败是服务端问题，不能当 400 回显原始驱动错误。
		a.log.Error("failed to create contact", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create contact")
		return
	}
	row := a.db.QueryRowContext(r.Context(), `SELECT id,user_id,name,email,note,created_at FROM contacts WHERE user_id=? AND email=?`, user.ID, email)
	item, err := scanContact(row)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load contact")
		return
	}
	respondJSON(w, http.StatusCreated, item)
}

func (a *App) handleDeleteContact(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	res, err := a.db.ExecContext(r.Context(), `DELETE FROM contacts WHERE id=? AND user_id=?`, chi.URLParam(r, "id"), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete contact")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		respondError(w, http.StatusNotFound, "contact not found")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleListSignatures(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,user_id,mailbox_id,name,content,is_default,created_at,updated_at FROM mail_signatures WHERE user_id=? ORDER BY is_default DESC, updated_at DESC, created_at DESC`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load signatures")
		return
	}
	defer rows.Close()
	items := []MailSignature{}
	for rows.Next() {
		item, err := scanSignature(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan signatures")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// Serialize default selection per user, including the first default in an
// empty scope. Read the target in this transaction before clearing any peers.
func (a *App) beginSignatureWrite(w http.ResponseWriter, r *http.Request) *sql.Tx {
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err == nil && a.permissionGroupWriteLock() != "" {
		var found int
		err = tx.QueryRowContext(ctx, "SELECT 1 FROM users WHERE id=? FOR UPDATE", currentUser(r).ID).Scan(&found)
	}
	if err != nil {
		if tx != nil {
			tx.Rollback()
		}
		respondError(w, http.StatusInternalServerError, "failed to start signature update")
		return nil
	}
	return tx
}

const signatureSelect = "SELECT id,user_id,mailbox_id,name,content,is_default,created_at,updated_at FROM mail_signatures WHERE id=? AND user_id=?"

func (a *App) lockSignature(w http.ResponseWriter, r *http.Request, tx *sql.Tx, id string) (MailSignature, bool) {
	item, err := scanSignature(tx.QueryRowContext(r.Context(), signatureSelect+a.permissionGroupWriteLock(), id, currentUser(r).ID))
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "signature not found")
		return item, false
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load signature")
		return item, false
	}
	return item, true
}

func commitSignature(w http.ResponseWriter, r *http.Request, tx *sql.Tx, id string, status int) {
	item, err := scanSignature(tx.QueryRowContext(r.Context(), signatureSelect, id, currentUser(r).ID))
	if err != nil || tx.Commit() != nil {
		respondError(w, http.StatusInternalServerError, "failed to save signature")
		return
	}
	respondJSON(w, status, item)
}

func (a *App) handleCreateSignature(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		MailboxID string `json:"mailboxId"`
		Name      string `json:"name"`
		Content   string `json:"content"`
		IsDefault bool   `json:"isDefault"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	tx := a.beginSignatureWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	mailboxID, name, content, ok := a.normalizeSignatureInput(w, r, tx, req.MailboxID, req.Name, req.Content)
	if !ok {
		return
	}
	id := newID("sig")
	now := a.now().UTC().Format(time.RFC3339Nano)
	if req.IsDefault {
		if _, err := tx.ExecContext(r.Context(), `UPDATE mail_signatures SET is_default=0, updated_at=? WHERE user_id=? AND mailbox_id=? AND is_default=1`, now, user.ID, mailboxID); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update default signature")
			return
		}
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO mail_signatures(id,user_id,mailbox_id,name,content,is_default,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, user.ID, mailboxID, name, content, boolInt(req.IsDefault), now, now); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save signature")
		return
	}
	commitSignature(w, r, tx, id, http.StatusCreated)
}

func (a *App) handleUpdateSignature(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := chi.URLParam(r, "id")
	// 部分更新：省略的字段保持原值。以前用非指针字段，API/脚本只改名字时
	// isDefault 会被当成 false 写回（默认签名被静默清掉），省略 mailboxId
	// 则把邮箱签名变成全局签名。
	var req struct {
		MailboxID *string `json:"mailboxId"`
		Name      *string `json:"name"`
		Content   *string `json:"content"`
		IsDefault *bool   `json:"isDefault"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	tx := a.beginSignatureWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	existing, ok := a.lockSignature(w, r, tx, id)
	if !ok {
		return
	}
	rawMailboxID, rawName, rawContent := existing.MailboxID, existing.Name, existing.Content
	if req.MailboxID != nil {
		rawMailboxID = *req.MailboxID
	}
	if req.Name != nil {
		rawName = *req.Name
	}
	if req.Content != nil {
		rawContent = *req.Content
	}
	mailboxID, name, content, ok := a.normalizeSignatureInput(w, r, tx, rawMailboxID, rawName, rawContent)
	if !ok {
		return
	}
	isDefault := existing.IsDefault
	if req.IsDefault != nil {
		isDefault = *req.IsDefault
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	if isDefault {
		if _, err := tx.ExecContext(r.Context(), `UPDATE mail_signatures SET is_default=0, updated_at=? WHERE user_id=? AND mailbox_id=? AND is_default=1`, now, user.ID, mailboxID); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update default signature")
			return
		}
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE mail_signatures SET mailbox_id=?, name=?, content=?, is_default=?, updated_at=? WHERE id=? AND user_id=?`,
		mailboxID, name, content, boolInt(isDefault), now, id, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update signature")
		return
	}
	commitSignature(w, r, tx, id, http.StatusOK)
}

func (a *App) handleDeleteSignature(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	res, err := a.db.ExecContext(r.Context(), `DELETE FROM mail_signatures WHERE id=? AND user_id=?`, chi.URLParam(r, "id"), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete signature")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		respondError(w, http.StatusNotFound, "signature not found")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleSetDefaultSignature(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := chi.URLParam(r, "id")
	tx := a.beginSignatureWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	item, ok := a.lockSignature(w, r, tx, id)
	if !ok || item.MailboxID != "" && !a.lockShareMailboxTx(w, r, tx, item.MailboxID) {
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(r.Context(), `UPDATE mail_signatures SET is_default=0, updated_at=? WHERE user_id=? AND mailbox_id=? AND is_default=1`, now, user.ID, item.MailboxID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update signature")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE mail_signatures SET is_default=1, updated_at=? WHERE id=? AND user_id=?`, now, id, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update signature")
		return
	}
	commitSignature(w, r, tx, id, http.StatusOK)
}

func (a *App) handleDefaultSignature(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mailboxID := strings.TrimSpace(r.URL.Query().Get("mailboxId"))
	if mailboxID != "" {
		if _, err := a.mailboxForUserByID(r.Context(), user.ID, mailboxID); err != nil {
			respondError(w, http.StatusNotFound, "mailbox not found")
			return
		}
	}
	item, err := a.defaultSignatureForMailbox(r.Context(), user.ID, mailboxID)
	if errors.Is(err, sql.ErrNoRows) {
		respondJSON(w, http.StatusOK, map[string]any{"signature": nil})
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load signature")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"signature": item})
}

func (a *App) handleListRules(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	// 按执行顺序返回：入站引擎用 created_at ASC（见 applyInboundControls），
	// 列表以前是 DESC，界面顶部的规则最后才执行，带「停止处理」的规则
	// 看起来优先，实际永远轮不到它去拦截下面的规则。
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,user_id,mailbox_id,name,match_mode,conditions_json,actions_json,from_contains,subject_contains,action,apply_to_existing,stop_processing,enabled,created_at FROM mail_rules WHERE user_id=? ORDER BY created_at, id`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load rules")
		return
	}
	defer rows.Close()
	items := []MailRule{}
	for rows.Next() {
		item, err := scanRule(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan rules")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleCreateRule(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		MailboxID       string              `json:"mailboxId"`
		Name            string              `json:"name"`
		MatchMode       string              `json:"matchMode"`
		Conditions      []MailRuleCondition `json:"conditions"`
		Actions         []MailRuleAction    `json:"actions"`
		FromContains    string              `json:"fromContains"`
		SubjectContains string              `json:"subjectContains"`
		Action          string              `json:"action"`
		ApplyToExisting bool                `json:"applyToExisting"`
		StopProcessing  bool                `json:"stopProcessing"`
		Enabled         *bool               `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	mailboxID, ok := a.optionalMailboxIDForUser(r, req.MailboxID)
	if !ok {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	rawMatchMode := strings.ToLower(strings.TrimSpace(req.MatchMode))
	if rawMatchMode != "" && rawMatchMode != "all" && rawMatchMode != "and" && rawMatchMode != "any" && rawMatchMode != "or" {
		badRequest(w, errors.New("invalid match mode"))
		return
	}
	matchMode := normalizeRuleMatchMode(rawMatchMode)
	conditions, droppedConditions := normalizeRuleConditionsCount(req.Conditions, req.FromContains, req.SubjectContains)
	if droppedConditions > 0 {
		badRequest(w, errors.New("rule condition contains an unsupported field, operator, or empty value"))
		return
	}
	if len(conditions) == 0 {
		badRequest(w, errors.New("rule condition is required"))
		return
	}
	actions, droppedActions := normalizeRuleActionsCount(req.Actions, req.Action)
	if droppedActions > 0 {
		badRequest(w, errors.New("rule action is invalid"))
		return
	}
	if len(actions) == 0 {
		badRequest(w, errors.New("rule action is required"))
		return
	}
	if err := validateRuleMoveTargets(actions); err != nil {
		badRequest(w, err)
		return
	}
	resolved, err := a.resolveRuleLabelTargets(r.Context(), user.ID, mailboxID, actions)
	if err != nil {
		if errors.Is(err, errRuleLabelNotFound) {
			badRequest(w, err)
			return
		}
		a.log.Error("failed to validate rule label target", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to validate rule label")
		return
	}
	actions = resolved
	if ruleHasAction(actions, "telegram") {
		if !userHasPermission(user, PermissionMailAccess) || !userHasPermission(user, PermissionMailRead) {
			respondError(w, http.StatusForbidden, "Telegram 通知规则需要邮箱访问和读取邮件权限")
			return
		}
		configured, err := a.telegramConfiguredForUser(r.Context(), user.ID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to check Telegram settings")
			return
		}
		if !configured {
			badRequest(w, errors.New("Telegram notifications must be configured and enabled first"))
			return
		}
	}
	if len(ruleForwardRecipients(actions)) > 0 {
		user := currentUser(r)
		if !userHasPermission(user, PermissionMailSend) || !userHasPermission(user, PermissionMailAccess) || !userHasPermission(user, PermissionMailRead) {
			respondError(w, http.StatusForbidden, "转发规则需要同时拥有发信、邮箱访问和读取邮件权限")
			return
		}
	}
	if len(ruleForwardRecipients(actions)) > maxRuleForwardRecipients {
		badRequest(w, fmt.Errorf("at most %d forward recipients are allowed", maxRuleForwardRecipients))
		return
	}
	if verified, err := a.ruleForwardAddressesVerified(r.Context(), user.ID, ruleForwardRecipients(actions)); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to check forward address verification")
		return
	} else if !verified {
		badRequest(w, errors.New("forward address must be verified first"))
		return
	}
	conditionsJSON, err := json.Marshal(conditions)
	if err != nil {
		badRequest(w, err)
		return
	}
	actionsJSON, err := json.Marshal(actions)
	if err != nil {
		badRequest(w, err)
		return
	}
	fromContains := legacyConditionValue(conditions, "from")
	subjectContains := legacyConditionValue(conditions, "subject")
	action := actions[0].Type
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "收件规则"
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	id := newID("rule")
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err = a.db.ExecContext(r.Context(), `INSERT INTO mail_rules(id,user_id,mailbox_id,name,match_mode,conditions_json,actions_json,from_contains,subject_contains,action,apply_to_existing,stop_processing,enabled,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, user.ID, mailboxID, name, matchMode, string(conditionsJSON), string(actionsJSON), fromContains, subjectContains, action, boolInt(req.ApplyToExisting), boolInt(req.StopProcessing), boolInt(enabled), now, now)
	if err != nil {
		a.log.Error("failed to create mail rule", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create rule")
		return
	}
	appliedCount := int64(0)
	failedCount := int64(0)
	if req.ApplyToExisting && enabled {
		var applyErr error
		appliedCount, failedCount, applyErr = a.applyRuleToExistingMessages(r.Context(), user.ID, mailboxID, MailRule{
			ID: id, UserID: user.ID, MailboxID: mailboxID, Name: name, MatchMode: matchMode,
			Conditions: conditions, Actions: actions, ApplyToExisting: req.ApplyToExisting, StopProcessing: req.StopProcessing,
			FromContains: fromContains, SubjectContains: subjectContains, Action: action, Enabled: enabled,
		})
		if applyErr != nil {
			a.log.Warn("failed to apply rule to existing messages", "rule", id, "applied", appliedCount, "failed", failedCount, "error", applyErr)
		}
	}
	row := a.db.QueryRowContext(r.Context(), `SELECT id,user_id,mailbox_id,name,match_mode,conditions_json,actions_json,from_contains,subject_contains,action,apply_to_existing,stop_processing,enabled,created_at FROM mail_rules WHERE id=?`, id)
	item, err := scanRule(row)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load rule")
		return
	}
	item.AppliedExistingCount = appliedCount
	item.AppliedExistingFailed = failedCount
	respondJSON(w, http.StatusCreated, item)
}

func (a *App) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	ruleID := chi.URLParam(r, "id")
	ctx := r.Context()
	// 删规则必须连带撤掉它已经排下的副作用：信件到达时规则会先插一条
	// Telegram 推送和一条转发，用户删掉规则后这些队列项仍然会照发，
	// 而且界面上再也没有任何入口能取消它们。
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete rule")
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM mail_rules WHERE id=? AND user_id=?`, ruleID, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete rule")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		respondError(w, http.StatusNotFound, "rule not found")
		return
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE rule_id=? AND delivered_at IS NULL`, ruleID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to cancel queued notifications")
		return
	}
	now := queueTimestamp(a.now().UTC())
	// sending 的条目可能有 SMTP 会话正在跑，交给它自己跑完；只撤还没开始的。
	if _, err := tx.ExecContext(ctx, `UPDATE send_queue SET status=?,updated_at=?,last_error=? WHERE source=? AND status IN (?,?)`,
		sendQueueStatusCanceled, now, "rule deleted", ruleForwardSource(ruleID), sendQueueStatusQueued, sendQueueStatusFailed); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to cancel queued forwards")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete rule")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleListBlockedSenders(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,user_id,mailbox_id,email,reason,created_at FROM blocked_senders WHERE user_id=? ORDER BY created_at DESC`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load blocked senders")
		return
	}
	defer rows.Close()
	items := []BlockedSender{}
	for rows.Next() {
		item, err := scanBlockedSender(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan blocked senders")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleCreateBlockedSender(w http.ResponseWriter, r *http.Request) {
	a.saveSenderRule(w, r, false)
}

func (a *App) saveSenderRule(w http.ResponseWriter, r *http.Request, allow bool) {
	user := currentUser(r)
	var req struct {
		MailboxID string `json:"mailboxId"`
		Email     string `json:"email"`
		Reason    string `json:"reason"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	mailboxID := strings.TrimSpace(req.MailboxID)
	if mailboxID == "all" {
		mailboxID = ""
	}
	email, emailErr := normalizeEmailStrict(req.Email)
	// 以前只查「含 @」，`a@b@c`、`x@` 这类能存进名单；匹配用的是
	// normalizeEmail(from) 精确比较，这种条目永远命中不了。
	if emailErr != nil || !validRecipientAddress(email) {
		badRequest(w, errors.New("invalid email"))
		return
	}
	// Serialize opposite writes for the same account, including account-wide
	// rules that overlap a mailbox-specific rule. Only publish after commit.
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	if a.config().DBDriver == databaseDriverMySQL || a.config().DBDriver == databaseDriverPostgres {
		var found int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM users WHERE id=? FOR UPDATE", user.ID).Scan(&found); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to lock sender rules")
			return
		}
	}
	if mailboxID != "" && !a.lockShareMailboxTx(w, r, tx, mailboxID) {
		return
	}
	table, opposite, prefix := "blocked_senders", "allowed_senders", "blk"
	if allow {
		table, opposite, prefix = opposite, table, "alw"
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	query := upsertSQL(a.config().DBDriver, "INSERT INTO "+table+"(id,user_id,mailbox_id,email,reason,created_at,updated_at) VALUES(?,?,?,?,?,?,?)", "(user_id,mailbox_id,email)", "reason=excluded.reason,updated_at=excluded.updated_at", "reason=VALUES(reason),updated_at=VALUES(updated_at)")
	fail := func(err error) {
		a.log.Error("failed to save sender rule", "user", user.ID, "table", table, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to save sender rule")
	}
	if _, err = tx.ExecContext(ctx, query, newID(prefix), user.ID, mailboxID, email, strings.TrimSpace(req.Reason), now, now); err != nil {
		fail(err)
		return
	}
	removed, err := dropOppositeSenderRuleWith(ctx, tx, opposite, user.ID, mailboxID, email)
	if err != nil {
		fail(err)
		return
	}
	row := tx.QueryRowContext(ctx, "SELECT id,user_id,mailbox_id,email,reason,created_at FROM "+table+" WHERE user_id=? AND mailbox_id=? AND email=?", user.ID, mailboxID, email)
	item, err := scanBlockedSender(row)
	if err != nil {
		fail(err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(err)
		return
	}
	item.RemovedOpposite = removed
	if allow {
		respondJSON(w, http.StatusCreated, AllowedSender(item))
		return
	}
	respondJSON(w, http.StatusCreated, item)
}

func (a *App) handleDeleteBlockedSender(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	res, err := a.db.ExecContext(r.Context(), `DELETE FROM blocked_senders WHERE id=? AND user_id=?`, chi.URLParam(r, "id"), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete blocked sender")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		respondError(w, http.StatusNotFound, "blocked sender not found")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleListAllowedSenders(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,user_id,mailbox_id,email,reason,created_at FROM allowed_senders WHERE user_id=? ORDER BY created_at DESC`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load allowed senders")
		return
	}
	defer rows.Close()
	items := []AllowedSender{}
	for rows.Next() {
		item, err := scanAllowedSender(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan allowed senders")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleCreateAllowedSender(w http.ResponseWriter, r *http.Request) {
	a.saveSenderRule(w, r, true)
}

func (a *App) handleDeleteAllowedSender(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	res, err := a.db.ExecContext(r.Context(), `DELETE FROM allowed_senders WHERE id=? AND user_id=?`, chi.URLParam(r, "id"), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete allowed sender")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		respondError(w, http.StatusNotFound, "allowed sender not found")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// MailStatsSummary 是列表页用的轻量统计：邮件页只需要星标数等几个计数，
// 却不必为此拉整个「按文件夹」聚合（5000 封时那部分占 /me/stats 一半时间）。
type MailStatsSummary struct {
	TotalMessages   int64   `json:"totalMessages"`
	UnreadMessages  int64   `json:"unreadMessages"`
	StarredMessages int64   `json:"starredMessages"`
	StorageBytes    int64   `json:"storageBytes"`
	QuotaBytes      int64   `json:"quotaBytes"`
	QuotaUsedPct    float64 `json:"quotaUsedPct"`
}

// 多邮箱统计的四项指标均只计本地邮件。先按归属和外部映射过滤，
// 避免在每个 SUM 中重复探测同一映射，也不会把空邮箱计为一封邮件。
func (a *App) loadUserMailTotals(ctx context.Context, userID string) (mailboxTotals, error) {
	var totals mailboxTotals
	err := a.db.QueryRowContext(ctx, `SELECT COUNT(m.id),
 COALESCE(SUM(CASE WHEN m.is_read=0 THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN m.is_starred=1 THEN 1 ELSE 0 END),0),
 COALESCE(SUM(m.size_bytes),0)
 FROM mailboxes mb JOIN messages m ON m.mailbox_id=mb.id
 WHERE mb.user_id=? AND NOT EXISTS (SELECT 1 FROM external_imap_messages em
 WHERE em.local_message_id=m.id AND em.local_message_id<>'')`, userID).
		Scan(&totals.TotalMessages, &totals.UnreadMessages, &totals.StarredMessages, &totals.StorageBytes)
	return totals, err
}

func (a *App) handleMailStatsSummary(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mailboxID := strings.TrimSpace(r.URL.Query().Get("mailboxId"))
	var out MailStatsSummary
	if mailboxID != "" {
		if _, err := a.mailboxForCurrentUserWithID(r, mailboxID); err != nil {
			respondError(w, http.StatusNotFound, "mailbox not found")
			return
		}
		totals, err := a.loadMailboxTotals(r.Context(), mailboxID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load stats")
			return
		}
		out.TotalMessages, out.UnreadMessages = totals.TotalMessages, totals.UnreadMessages
		out.StarredMessages, out.StorageBytes = totals.StarredMessages, totals.StorageBytes
		var quotaMB int64
		if err := a.db.QueryRowContext(r.Context(), `SELECT quota_mb FROM mailboxes WHERE id=? AND user_id=?`, mailboxID, user.ID).Scan(&quotaMB); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load quota")
			return
		}
		out.QuotaBytes = quotaMB * 1024 * 1024
		if out.QuotaBytes > 0 {
			out.QuotaUsedPct = float64(out.StorageBytes) / float64(out.QuotaBytes) * 100
		}
	} else {
		totals, err := a.loadUserMailTotals(r.Context(), user.ID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load stats")
			return
		}
		out.TotalMessages, out.UnreadMessages = totals.TotalMessages, totals.UnreadMessages
		out.StarredMessages, out.StorageBytes = totals.StarredMessages, totals.StorageBytes
	}
	respondJSON(w, http.StatusOK, out)
}

func (a *App) handleMailStats(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mailboxID := strings.TrimSpace(r.URL.Query().Get("mailboxId"))
	args := []any{user.ID}
	where := `mb.user_id=?`
	if mailboxID != "" {
		if _, err := a.mailboxForCurrentUserWithID(r, mailboxID); err != nil {
			respondError(w, http.StatusNotFound, "mailbox not found")
			return
		}
		where += ` AND mb.id=?`
		args = append(args, mailboxID)
	}
	stats := MailStats{ByFolder: []MailStatsFolderCount{}}
	// 单邮箱视图是 UI 的常态路径：用一次分组聚合拿到总数/未读/星标/占用，
	// 不再对每封邮件跑三次相关子查询。
	if mailboxID != "" {
		totals, err := a.loadMailboxTotals(r.Context(), mailboxID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load stats")
			return
		}
		stats.TotalMessages, stats.UnreadMessages = totals.TotalMessages, totals.UnreadMessages
		stats.StarredMessages, stats.StorageBytes = totals.StarredMessages, totals.StorageBytes
		attCount, attBytes, err := a.loadMailboxAttachmentTotals(r.Context(), mailboxID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load attachment stats")
			return
		}
		stats.AttachmentCount, stats.AttachmentBytes = attCount, attBytes
	} else {
		totals, err := a.loadUserMailTotals(r.Context(), user.ID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load stats")
			return
		}
		stats.TotalMessages, stats.UnreadMessages = totals.TotalMessages, totals.UnreadMessages
		stats.StarredMessages, stats.StorageBytes = totals.StarredMessages, totals.StorageBytes
		if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(a.id),COALESCE(SUM(a.size_bytes),0) FROM attachments a JOIN messages m ON m.id=a.message_id JOIN mailboxes mb ON mb.id=m.mailbox_id WHERE `+where+` AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id AND em.local_message_id<>'')`, args...).Scan(&stats.AttachmentCount, &stats.AttachmentBytes); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load attachment stats")
			return
		}
	}
	if mailboxID != "" {
		var quotaMB int64
		if err := a.db.QueryRowContext(r.Context(), `SELECT quota_mb FROM mailboxes WHERE id=? AND user_id=?`, mailboxID, user.ID).Scan(&quotaMB); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load quota")
			return
		}
		stats.QuotaBytes = quotaMB * 1024 * 1024
		if stats.QuotaBytes > 0 {
			stats.QuotaUsedPct = float64(stats.StorageBytes) / float64(stats.QuotaBytes) * 100
		}
	}
	// 「垃圾判定」次数：按 spam_interceptions 明细算（Rspamd 判定 + 本站黑名单），邮件后来被清空/
	// 删除也不减。多邮箱视图按 user 汇总。
	spamQuery := `SELECT COUNT(1) FROM spam_interceptions WHERE user_id=?`
	spamArgs := []any{user.ID}
	if mailboxID != "" {
		spamQuery += ` AND mailbox_id=?`
		spamArgs = append(spamArgs, mailboxID)
	}
	if err := a.db.QueryRowContext(r.Context(), spamQuery, spamArgs...).Scan(&stats.AutoSpamCount); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load spam stats")
		return
	}
	if mailboxID != "" {
		byFolder, err := a.loadFolderBreakdown(r.Context(), mailboxID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load folder stats")
			return
		}
		stats.ByFolder = byFolder
	} else {
		rows, err := a.db.QueryContext(r.Context(), `SELECT f.name,f.role,COUNT(m.id),COALESCE(SUM(CASE WHEN m.is_read=0 THEN 1 ELSE 0 END),0),COALESCE(SUM(m.size_bytes),0)
			FROM mailboxes mb JOIN folders f ON f.mailbox_id=mb.id LEFT JOIN messages m ON m.folder_id=f.id AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id AND em.local_message_id<>'')
			WHERE `+where+` AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states efs WHERE efs.local_folder_id=f.id) GROUP BY f.id,f.name,f.role ORDER BY CASE f.role WHEN 'inbox' THEN 1 WHEN 'sent' THEN 2 WHEN 'drafts' THEN 3 WHEN 'archive' THEN 4 WHEN 'spam' THEN 5 WHEN 'trash' THEN 6 ELSE 99 END`, args...)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load folder stats")
			return
		}
		defer rows.Close()
		for rows.Next() {
			var item MailStatsFolderCount
			if err := rows.Scan(&item.Folder, &item.Role, &item.Count, &item.Unread, &item.Bytes); err != nil {
				respondError(w, http.StatusInternalServerError, "failed to scan folder stats")
				return
			}
			stats.ByFolder = append(stats.ByFolder, item)
		}
		if err := rows.Err(); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load folder stats")
			return
		}
	}
	respondJSON(w, http.StatusOK, stats)
}

func (a *App) handleMailCleanup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MailboxID string `json:"mailboxId"`
		Target    string `json:"target"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, req.MailboxID)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	target := strings.TrimSpace(req.Target)
	affected := int64(0)
	switch target {
	case "empty-trash":
		affected, err = a.deleteMessagesInFolder(r.Context(), mb.ID, "Trash")
	case "empty-spam":
		affected, err = a.deleteMessagesInFolder(r.Context(), mb.ID, "Spam")
	case "archive-read-inbox":
		affected, err = a.archiveReadInbox(r.Context(), mb.ID)
	default:
		badRequest(w, errors.New("invalid cleanup target"))
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to cleanup messages")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "affected": affected})
}

func (a *App) optionalMailboxIDForUser(r *http.Request, mailboxID string) (string, bool) {
	mailboxID = strings.TrimSpace(mailboxID)
	if mailboxID == "" || mailboxID == "all" {
		return "", true
	}
	_, err := a.mailboxForCurrentUserWithID(r, mailboxID)
	return mailboxID, err == nil
}

func (a *App) deleteMessagesInFolder(ctx context.Context, mailboxID, folder string) (int64, error) {
	folderID, err := a.ensureFolder(ctx, mailboxID, folder)
	if err != nil {
		return 0, err
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM messages WHERE mailbox_id=? AND folder_id=?`, mailboxID, folderID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	deleted := int64(0)
	for _, id := range ids {
		if err := a.deleteMessage(ctx, id); err != nil {
			a.log.Warn("failed to delete message while emptying folder", "message", id, "error", err)
			continue
		}
		deleted++
	}
	return deleted, nil
}

func (a *App) archiveReadInbox(ctx context.Context, mailboxID string) (int64, error) {
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		return 0, err
	}
	archiveID, err := a.ensureFolder(ctx, mailboxID, "Archive")
	if err != nil {
		return 0, err
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM messages WHERE mailbox_id=? AND folder_id=? AND is_read=1`, mailboxID, inboxID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	var moved int64
	var firstErr error
	for _, id := range ids {
		if err := a.moveMessageMaildir(ctx, id, archiveID); err != nil {
			// 前几封已经挪走了，整批返回 0 会让界面说「归档 0 封」而实际动了 N 封。
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		moved++
	}
	if moved == 0 && firstErr != nil {
		return 0, firstErr
	}
	if firstErr != nil && a.log != nil {
		a.log.Warn("archive read inbox partially failed", "moved", moved, "total", len(ids), "error", firstErr)
	}
	return moved, nil
}

func scanContact(row messageSummaryScanner) (Contact, error) {
	var item Contact
	var created string
	err := row.Scan(&item.ID, &item.UserID, &item.Name, &item.Email, &item.Note, &created)
	item.CreatedAt = parseTime(created)
	return item, err
}

func scanSignature(row messageSummaryScanner) (MailSignature, error) {
	var item MailSignature
	var isDefault int
	var created, updated string
	err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.Name, &item.Content, &isDefault, &created, &updated)
	item.IsDefault = intBool(isDefault)
	item.CreatedAt = parseTime(created)
	item.UpdatedAt = parseTime(updated)
	return item, err
}

func (a *App) normalizeSignatureInput(w http.ResponseWriter, r *http.Request, tx *sql.Tx, rawMailboxID, rawName, rawContent string) (string, string, string, bool) {
	mailboxID := strings.TrimSpace(rawMailboxID)
	if mailboxID != "" && !a.lockShareMailboxTx(w, r, tx, mailboxID) {
		return "", "", "", false
	}
	name := strings.TrimSpace(rawName)
	if name == "" {
		badRequest(w, errors.New("signature name is required"))
		return "", "", "", false
	}
	if err := validateDisplayText(name, 0, false); err != nil {
		badRequest(w, errors.New("signature name contains disallowed characters"))
		return "", "", "", false
	}
	if len([]rune(name)) > 80 {
		badRequest(w, errors.New("signature name is too long"))
		return "", "", "", false
	}
	content := strings.TrimSpace(rawContent)
	if content == "" {
		badRequest(w, errors.New("signature content is required"))
		return "", "", "", false
	}
	if err := validateDisplayText(content, 0, true); err != nil {
		badRequest(w, errors.New("signature content contains disallowed characters"))
		return "", "", "", false
	}
	if len([]rune(content)) > 5000 {
		badRequest(w, errors.New("signature content is too long"))
		return "", "", "", false
	}
	return mailboxID, name, content, true
}

func (a *App) mailboxForUserByID(ctx context.Context, userID, mailboxID string) (*Mailbox, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,domain_id,local_part,address,display_name,quota_mb,status,created_at FROM mailboxes WHERE id=? AND user_id=? AND status='active'`, mailboxID, userID)
	var m Mailbox
	var created string
	if err := row.Scan(&m.ID, &m.UserID, &m.DomainID, &m.LocalPart, &m.Address, &m.DisplayName, &m.QuotaMB, &m.Status, &created); err != nil {
		return nil, err
	}
	m.CreatedAt = parseTime(created)
	return &m, nil
}

func (a *App) defaultSignatureForMailbox(ctx context.Context, userID, mailboxID string) (MailSignature, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,mailbox_id,name,content,is_default,created_at,updated_at
		FROM mail_signatures
		WHERE user_id=? AND is_default=1 AND (mailbox_id=? OR mailbox_id='')
		ORDER BY CASE WHEN mailbox_id=? THEN 0 ELSE 1 END, updated_at DESC
		LIMIT 1`, userID, mailboxID, mailboxID)
	return scanSignature(row)
}

func scanRule(row messageSummaryScanner) (MailRule, error) {
	var item MailRule
	var enabled, applyToExisting, stopProcessing int
	var created string
	var conditionsJSON, actionsJSON string
	err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.Name, &item.MatchMode, &conditionsJSON, &actionsJSON, &item.FromContains, &item.SubjectContains, &item.Action, &applyToExisting, &stopProcessing, &enabled, &created)
	if err == nil {
		item.Conditions = decodeRuleConditions(conditionsJSON, item.FromContains, item.SubjectContains)
		item.Actions = decodeRuleActions(actionsJSON, item.Action)
		item.MatchMode = normalizeRuleMatchMode(item.MatchMode)
	}
	item.ApplyToExisting = intBool(applyToExisting)
	item.StopProcessing = intBool(stopProcessing)
	item.Enabled = intBool(enabled)
	item.CreatedAt = parseTime(created)
	return item, err
}

func scanBlockedSender(row messageSummaryScanner) (BlockedSender, error) {
	var item BlockedSender
	var created string
	err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.Email, &item.Reason, &created)
	item.CreatedAt = parseTime(created)
	return item, err
}

func scanAllowedSender(row messageSummaryScanner) (AllowedSender, error) {
	var item AllowedSender
	var created string
	err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.Email, &item.Reason, &created)
	item.CreatedAt = parseTime(created)
	return item, err
}

// dropOppositeSenderRule 删掉同一作用域里与刚写入条目冲突的白/黑名单。
// 表名只接受内部常量，不会拼用户输入。
func (a *App) dropOppositeSenderRule(ctx context.Context, table, userID, mailboxID, email string) (bool, error) {
	return dropOppositeSenderRuleWith(ctx, a.db, table, userID, mailboxID, email)
}

func dropOppositeSenderRuleWith(ctx context.Context, db sqlExecer, table, userID, mailboxID, email string) (bool, error) {
	if table != "blocked_senders" && table != "allowed_senders" {
		return false, errors.New("invalid sender rule table")
	}
	// 读取侧的匹配范围是「账号级（mailbox_id=''）或本邮箱」，删除必须同范围：
	// 只删本邮箱那条，会把同地址的账号级相反条目留下继续生效。
	res, err := db.ExecContext(ctx, `DELETE FROM `+table+` WHERE user_id=? AND (mailbox_id='' OR mailbox_id=?) AND email=?`, userID, mailboxID, email)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// messageAuthAllFailed 判断这封信的 SPF/DKIM/DMARC 是否「已检测且全不通过」。
// 白名单是按发件人地址放行的，攻击者只要伪造 From 就能借名单直投收件箱；
// 所以命中白名单时仍要求至少有一项认证检查过且没有一项 pass。
// 三项都是 unknown/none（本地没做认证）时返回 false，保持旧行为。
func (a *App) messageAuthAllFailed(ctx context.Context, messageID string) bool {
	var spf, dkim, dmarc string
	if err := a.db.QueryRowContext(ctx, `SELECT LOWER(COALESCE(auth_spf,'')),LOWER(COALESCE(auth_dkim,'')),LOWER(COALESCE(auth_dmarc,'')) FROM messages WHERE id=?`, messageID).Scan(&spf, &dkim, &dmarc); err != nil {
		// 读不到认证结果时不能给白名单开绿灯：白名单只是「允许绕过黑名单」，
		// 不是「允许伪造 From」。数据库错误按「无法证明认证通过」处理。
		a.log.Warn("failed to read message auth results for allowlist check", "message", messageID, "error", err)
		return true
	}
	failed := 0
	for _, value := range []string{spf, dkim, dmarc} {
		switch value {
		case "":
		case "unknown", "none":
		case "pass":
			return false
		default:
			failed++
		}
	}
	return failed > 0
}

// Read the owner and both sender lists in one snapshot. If one list is
// unavailable, still honor the other using the individual lookup paths.
func (a *App) inboundSenderPolicy(ctx context.Context, mailboxID, from string) (userID string, allowed, blocked bool) {
	if email := normalizeEmail(from); email != "" {
		err := a.db.QueryRowContext(ctx, `SELECT m.user_id,
			EXISTS(SELECT 1 FROM allowed_senders s WHERE s.user_id=m.user_id AND s.mailbox_id IN ('',m.id) AND s.email=?),
			EXISTS(SELECT 1 FROM blocked_senders s WHERE s.user_id=m.user_id AND s.mailbox_id IN ('',m.id) AND s.email=?)
			FROM mailboxes m WHERE m.id=?`, email, email, mailboxID).Scan(&userID, &allowed, &blocked)
		if err == nil {
			return userID, allowed, blocked
		}
		if errors.Is(err, sql.ErrNoRows) || ctx.Err() != nil {
			return "", false, false
		}
		a.log.Warn("failed to load combined sender policy", "mailbox", mailboxID, "error", err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		return "", false, false
	}
	return userID, a.senderAllowed(ctx, userID, mailboxID, from), a.senderBlocked(ctx, userID, mailboxID, from)
}

func (a *App) applyInboundControls(ctx context.Context, messageID, mailboxID, from, subject string) {
	userID, allowed, blocked := a.inboundSenderPolicy(ctx, mailboxID, from)
	if userID == "" {
		return
	}
	if allowed && a.messageAuthAllFailed(ctx, messageID) {
		// 地址在白名单但 SPF/DKIM/DMARC 全不通过：典型的伪造 From，
		// 不能因为名单里有这个名字就直投收件箱。
		a.log.Warn("allowlisted sender failed all authentication checks", "mailbox", mailboxID, "from", from, "message", messageID)
		allowed = false
	}
	if allowed {
		// 白名单发件人：不论反垃圾判成什么，都拉回收件箱。
		a.moveAllowedMessageToInbox(ctx, messageID, mailboxID)
	} else if blocked {
		a.moveBlockedMessageToSpam(ctx, messageID, mailboxID)
		return
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id,user_id,mailbox_id,name,match_mode,conditions_json,actions_json,from_contains,subject_contains,action,apply_to_existing,stop_processing,enabled,created_at FROM mail_rules WHERE user_id=? AND (mailbox_id='' OR mailbox_id=?) AND enabled=1 ORDER BY created_at, id`, userID, mailboxID)
	if err != nil {
		a.log.Warn("failed to load inbound mail rules", "mailbox", mailboxID, "error", err)
		return
	}
	rules := []MailRule{}
	loadFailed := false
	for rows.Next() {
		rule, err := scanRule(rows)
		if err == nil {
			rules = append(rules, rule)
		} else {
			a.log.Warn("failed to scan inbound mail rule", "mailbox", mailboxID, "error", err)
			loadFailed = true
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("failed to iterate inbound mail rules", "mailbox", mailboxID, "error", err)
		loadFailed = true
	}
	rows.Close()
	if loadFailed || len(rules) == 0 {
		return
	}
	msg, ok := a.ruleMessageByID(ctx, messageID)
	if !ok {
		// 读不到完整邮件（含附件列表）时不评估规则：临时构造的对象缺
		// FromAddress/ToAddrs，精确运算符会误判，not-equals 反而恒真。
		a.log.Warn("skipping inbound rule evaluation: message not available", "message", messageID)
		return
	}
	for _, rule := range rules {
		if !ruleMatches(rule, msg) {
			continue
		}
		if err := a.applyRuleActions(ctx, mailboxID, messageID, rule.ID, rule.Actions, true); err != nil {
			a.log.Warn("failed to apply inbound mail rule", "rule", rule.ID, "message", messageID, "error", err)
		}
		if rule.StopProcessing {
			break
		}
	}
}

func (a *App) senderBlocked(ctx context.Context, userID, mailboxID, from string) bool {
	from = normalizeEmail(from)
	if from == "" {
		return false
	}
	var blocked int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM blocked_senders WHERE user_id=? AND (mailbox_id='' OR mailbox_id=?) AND email=?`, userID, mailboxID, from).Scan(&blocked); err != nil {
		// 查询失败时按「没拉黑」处理（否则数据库抖动会把正常邮件全搬进垃圾箱），
		// 但必须留下日志：静默失败等于黑名单凭空失效。
		a.log.Warn("failed to check blocked senders", "mailbox", mailboxID, "error", err)
		return false
	}
	return blocked > 0
}

func (a *App) senderAllowed(ctx context.Context, userID, mailboxID, from string) bool {
	from = normalizeEmail(from)
	if from == "" {
		return false
	}
	var allowed int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM allowed_senders WHERE user_id=? AND (mailbox_id='' OR mailbox_id=?) AND email=?`, userID, mailboxID, from).Scan(&allowed); err != nil {
		a.log.Warn("failed to check allowed senders", "mailbox", mailboxID, "error", err)
		return false
	}
	return allowed > 0
}

// 白名单/黑名单在入站时也会搬邮件。外部导入件必须落到该账号的镜像收件箱/垃圾邮件，
// 否则搬进普通 Inbox/Spam 后外部视图就看不到这封信了。
func (a *App) moveAllowedMessageToInbox(ctx context.Context, messageID, mailboxID string) {
	target, ok := a.externalIMAPMoveTargetForMessage(ctx, mailboxID, messageID, "Inbox")
	if !ok {
		return
	}
	inboxID, err := a.ensureFolder(ctx, mailboxID, target)
	if err != nil {
		if a.log != nil {
			a.log.Warn("failed to ensure inbox folder for allowlisted message", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return
	}
	if err := a.moveMessageMaildir(ctx, messageID, inboxID); err != nil && a.log != nil {
		a.log.Warn("failed to move allowlisted message to inbox", "message", messageID, "mailbox", mailboxID, "error", err)
	}
}

func (a *App) moveBlockedMessageToSpam(ctx context.Context, messageID, mailboxID string) {
	target, ok := a.externalIMAPMoveTargetForMessage(ctx, mailboxID, messageID, "Spam")
	if !ok {
		// 外部账号的远端没有 Spam/Junk 角色（自建 IMAP、部分企业邮）：只能
		// 本地标记。界面按这条日志给提示，不能静默当作已经拦下。
		if a.log != nil {
			a.log.Warn("external account has no spam folder; blocked message only marked locally",
				"message", messageID, "mailbox", mailboxID)
		}
		return
	}
	spamID, err := a.ensureFolder(ctx, mailboxID, target)
	if err != nil {
		if a.log != nil {
			a.log.Warn("failed to ensure spam folder for blocked message", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return
	}
	if err := a.moveMessageMaildir(ctx, messageID, spamID); err != nil {
		if a.log != nil {
			a.log.Warn("failed to move blocked message to spam", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return
	}
	a.recordSpamInterception(ctx, messageID, mailboxID, spamReasonBlockedSender)
}

// spamReasonBlockedSender 黑名单发件人（个人设置 → 黑名单）命中。
const spamReasonBlockedSender = "blocked_sender"

// spamReasonRspamd 收信时垃圾过滤器（Rspamd）判定并投进 Spam 文件夹。
const spamReasonRspamd = "rspamd"

// recordSpamInterception 记一次「被自动收入垃圾邮件」，供数据统计页计数。
// 用明细表而不是计数器：邮件后来被清空/删除，次数仍然留得住，也方便按原因拆开。
// 只在邮件真的被搬进垃圾邮件之后调用——没有垃圾文件夹的账号不算拦下。
func (a *App) recordSpamInterception(ctx context.Context, messageID, mailboxID, reason string) error {
	var userID, fromAddr string
	err := a.db.QueryRowContext(ctx, `SELECT mb.user_id, COALESCE(m.from_addr,'') FROM mailboxes mb LEFT JOIN messages m ON m.id=? WHERE mb.id=?`, messageID, mailboxID).Scan(&userID, &fromAddr)
	if err != nil {
		if a.log != nil {
			a.log.Warn("failed to record spam interception", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return err
	}
	// 同一封邮件的同一原因只记一次：重启回填、重复扫描都会再走到这里。
	// 由 (message_id, reason) 唯一索引兜底，避免先查后插的并发重复计数。
	query := insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO spam_interceptions(id,user_id,mailbox_id,message_id,from_addr,reason,created_at) VALUES(?,?,?,?,?,?,?)`, `(message_id,reason)`)
	if _, err := a.db.ExecContext(ctx, query,
		newID("spam"), userID, mailboxID, messageID, fromAddr, reason, a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		if a.log != nil {
			a.log.Warn("failed to record spam interception", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return err
	}
	return nil
}

type ruleMessage struct {
	ID              string
	MailboxID       string
	FolderName      string
	From            string
	FromAddress     string
	FromName        string
	To              string
	ToAddrs         []string
	CC              string
	CCAddrs         []string
	Subject         string
	Snippet         string
	BodyText        string
	AttachmentNames string
	// AttachmentValues 是逐个附件（文件名、MIME）候选。精确运算符必须按单个
	// 值比较：拼成「invoice.pdf application/pdf」后 equals 永远不命中，
	// not-equals 对带该附件的邮件也返回 true。
	AttachmentValues []string
	SizeBytes        int64
	ReceivedAt       time.Time
}

func (a *App) ruleMessageByID(ctx context.Context, messageID string) (ruleMessage, bool) {
	var msg ruleMessage
	var fromAddr, fromName, toAddrs, ccAddrs, receivedAt string
	// 不要用 `from_addr || ' ' || from_name` 拼：Postgres/SQLite 里是拼接，
	// MySQL 默认把 `||` 当逻辑或，结果恒为 "0"/"1"，所有按发件人匹配的
	// 收信规则在 MySQL 部署上会全部失效。拆两列、在 Go 里拼。
	err := a.db.QueryRowContext(ctx, `SELECT id,COALESCE(mailbox_id,''),COALESCE(from_addr,''),COALESCE(from_name,''),to_addrs,cc_addrs,subject,snippet,body_text,size_bytes,received_at FROM messages WHERE id=?`, messageID).
		Scan(&msg.ID, &msg.MailboxID, &fromAddr, &fromName, &toAddrs, &ccAddrs, &msg.Subject, &msg.Snippet, &msg.BodyText, &msg.SizeBytes, &receivedAt)
	if err != nil {
		return ruleMessage{}, false
	}
	msg = ruleMessageWithAddressFields(msg, fromAddr, fromName, toAddrs, ccAddrs)
	msg.ReceivedAt = parseTime(receivedAt)
	attachmentValues, err := a.ruleAttachmentValues(ctx, messageID)
	if err != nil {
		// 附件读不出来就别评估这条规则：空附件列表会让 not-equals 恒真。
		a.log.Warn("failed to load attachment values for rule evaluation", "message", messageID, "error", err)
		return ruleMessage{}, false
	}
	msg.AttachmentValues = attachmentValues
	msg.AttachmentNames = strings.Join(msg.AttachmentValues, " ")
	return msg, true
}

// ruleMessageWithAddressFields 统一填精确运算符要用的地址字段。
//
// 「应用到已有邮件」的批量查询曾经只把 from_addr 拼进 From 字符串，
// FromAddress/FromName/ToAddrs/CCAddrs 全是零值。精确运算符在批量路径上
// 于是把空候选当成「没有匹配」：from equals 永远 0 命中，而 from not-equals
// 对每一封都返回 true——一条「发件人不等于 X → 移入回收站」的规则勾上
// 「应用于现有邮件」会把整个邮箱搬进回收站。两个读路径必须共用本函数。
func ruleMessageWithAddressFields(msg ruleMessage, fromAddr, fromName, toAddrs, ccAddrs string) ruleMessage {
	msg.FromAddress = strings.TrimSpace(fromAddr)
	msg.FromName = strings.TrimSpace(fromName)
	msg.From = strings.TrimSpace(msg.FromAddress + " " + msg.FromName)
	msg.ToAddrs = ruleAddressList(toAddrs)
	msg.To = ruleAddressText(toAddrs)
	msg.CCAddrs = ruleAddressList(ccAddrs)
	msg.CC = ruleAddressText(ccAddrs)
	return msg
}

// ruleAddressList keeps the individual recipients for exact operators. The
// joined form is only safe for "contains": "equals <a@b>" against
// "a@b c@d" never matches, and "not-equals" matches every message.
func ruleAddressList(raw string) []string {
	var items []string
	if strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &items) == nil {
		out := make([]string, 0, len(items)*2)
		for _, item := range items {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			out = append(out, item)
			if address := strings.TrimSpace(recipientAddress(item)); address != "" && address != item {
				out = append(out, address)
			}
		}
		return out
	}
	if raw = strings.TrimSpace(raw); raw != "" {
		return []string{raw}
	}
	return nil
}

func ruleAddressText(raw string) string {
	var items []string
	if strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &items) == nil {
		return strings.Join(items, " ")
	}
	return raw
}

// 查询失败必须返回错误：调用方把空切片当成「这封邮件没有附件」，
// 而 attachment not-equals 在空候选上对每一封都成立——一条
// 「附件名不等于 X → 移入回收站」的规则会把整个邮箱搬空。
func (a *App) ruleAttachmentValues(ctx context.Context, messageID string) ([]string, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT filename,content_type FROM attachments WHERE message_id=? ORDER BY filename`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []string{}
	for rows.Next() {
		var filename, contentType string
		if err := rows.Scan(&filename, &contentType); err != nil {
			return nil, err
		}
		if filename != "" {
			values = append(values, filename)
		}
		if contentType != "" {
			values = append(values, contentType)
		}
	}
	return values, rows.Err()
}

func normalizeRuleConditions(items []MailRuleCondition, legacyFrom, legacySubject string) []MailRuleCondition {
	conditions, _ := normalizeRuleConditionsCount(items, legacyFrom, legacySubject)
	return conditions
}

func normalizeRuleConditionsCount(items []MailRuleCondition, legacyFrom, legacySubject string) ([]MailRuleCondition, int) {
	if len(items) == 0 {
		if strings.TrimSpace(legacyFrom) != "" {
			items = append(items, MailRuleCondition{Field: "from", Operator: "contains", Value: legacyFrom})
		}
		if strings.TrimSpace(legacySubject) != "" {
			items = append(items, MailRuleCondition{Field: "subject", Operator: "contains", Value: legacySubject})
		}
	}
	out := []MailRuleCondition{}
	dropped := 0
	for _, item := range items {
		normalized, ok, childDropped := normalizeRuleConditionCount(item)
		dropped += childDropped
		if ok {
			out = append(out, normalized)
		} else {
			dropped++
		}
	}
	return out, dropped
}

func normalizeRuleConditionCount(item MailRuleCondition) (MailRuleCondition, bool, int) {
	matchMode := normalizeRuleMatchMode(item.MatchMode)
	if len(item.Conditions) > 0 {
		children, dropped := normalizeRuleConditionsCount(item.Conditions, "", "")
		if len(children) == 0 {
			return MailRuleCondition{}, false, dropped
		}
		return MailRuleCondition{MatchMode: matchMode, Conditions: children}, true, dropped
	}
	field := strings.ToLower(strings.TrimSpace(item.Field))
	operator := strings.ToLower(strings.TrimSpace(item.Operator))
	value := strings.TrimSpace(item.Value)
	if field == "all" {
		return MailRuleCondition{Field: "all", Operator: "equals", Value: "true"}, true, 0
	}
	if value == "" {
		return MailRuleCondition{}, false, 0
	}
	switch field {
	case "from", "to", "cc", "subject", "body", "attachment", "size", "date":
	default:
		return MailRuleCondition{}, false, 0
	}
	if operator == "" {
		operator = "contains"
	}
	switch operator {
	case "contains", "not-contains", "equals", "not-equals", "starts-with", "ends-with":
	case "gt", "gte", "lt", "lte", "before", "after", "on":
	default:
		return MailRuleCondition{}, false, 0
	}
	return MailRuleCondition{Field: field, Operator: operator, Value: value}, true, 0
}

func normalizeRuleMatchMode(matchMode string) string {
	switch strings.ToLower(strings.TrimSpace(matchMode)) {
	case "any", "or":
		return "any"
	case "all", "and":
		return "all"
	default:
		return "all"
	}
}

func normalizeRuleActions(items []MailRuleAction, legacyAction string) []MailRuleAction {
	actions, _ := normalizeRuleActionsCount(items, legacyAction)
	return actions
}

func normalizeRuleActionsCount(items []MailRuleAction, legacyAction string) ([]MailRuleAction, int) {
	if len(items) == 0 && strings.TrimSpace(legacyAction) != "" {
		items = append(items, MailRuleAction{Type: strings.TrimSpace(legacyAction)})
	}
	out := []MailRuleAction{}
	dropped := 0
	for _, item := range items {
		typ := strings.TrimSpace(item.Type)
		value := strings.TrimSpace(item.Value)
		labelID := strings.TrimSpace(item.LabelID)
		if typ != "archive" && typ != "trash" && typ != "star" && typ != "mark-read" && typ != "label" && typ != "move" && typ != "forward" && typ != "telegram" {
			dropped++
			continue
		}
		if typ == "label" && value == "" && labelID == "" {
			dropped++
			continue
		}
		if typ == "move" && value == "" {
			dropped++
			continue
		}
		if typ == "forward" {
			value = normalizeRuleForwardAddress(value)
			if value == "" {
				dropped++
				continue
			}
		}
		out = append(out, MailRuleAction{Type: typ, Value: value, LabelID: labelID})
	}
	return out, dropped
}

func ruleHasAction(actions []MailRuleAction, actionType string) bool {
	for _, action := range actions {
		if action.Type == actionType {
			return true
		}
	}
	return false
}

// validateRuleMoveTargets 拒绝 ruleTargetFolder 会静默改写的目标。
//
// ruleTargetFolder 对非法自定义名、Sent/Drafts 这类不能作为规则目标的系统
// 文件夹一律回退成 Archive：用户填「2026/账单」或选「已发送」，规则摘要显示
// 的是他填的名字，实际邮件全进 Archive，接口还返回 201。这里在建规则时先挡。
func validateRuleMoveTargets(actions []MailRuleAction) error {
	for _, action := range actions {
		if action.Type != "move" {
			continue
		}
		value := strings.TrimSpace(action.Value)
		switch strings.ToLower(value) {
		case "inbox", "archive", "spam", "trash":
			continue
		}
		name, err := normalizeFolderNameForUser(value)
		if err != nil {
			return fmt.Errorf("rule move target %q is not a usable folder name", value)
		}
		if isSystemFolderName(name) {
			return fmt.Errorf("rule cannot move messages to the system folder %q", name)
		}
	}
	return nil
}

func legacyConditionValue(items []MailRuleCondition, field string) string {
	for _, item := range items {
		if item.Field == field && item.Operator == "contains" {
			return item.Value
		}
	}
	return ""
}

func decodeRuleConditions(raw, legacyFrom, legacySubject string) []MailRuleCondition {
	var items []MailRuleCondition
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &items)
	}
	return normalizeRuleConditions(items, legacyFrom, legacySubject)
}

func decodeRuleActions(raw, legacyAction string) []MailRuleAction {
	var items []MailRuleAction
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &items)
	}
	return normalizeRuleActions(items, legacyAction)
}

func ruleMatches(rule MailRule, msg ruleMessage) bool {
	conditions := rule.Conditions
	if len(conditions) == 0 {
		conditions = normalizeRuleConditions(nil, rule.FromContains, rule.SubjectContains)
	}
	if len(conditions) == 0 {
		return false
	}
	matchMode := normalizeRuleMatchMode(rule.MatchMode)
	return ruleConditionsMatch(conditions, matchMode, msg)
}

func ruleConditionsMatch(conditions []MailRuleCondition, matchMode string, msg ruleMessage) bool {
	matched := 0
	for _, condition := range conditions {
		if ruleConditionMatches(condition, msg) {
			matched++
			if matchMode == "any" {
				return true
			}
		} else if matchMode == "all" {
			return false
		}
	}
	return matched == len(conditions)
}

func ruleConditionMatches(condition MailRuleCondition, msg ruleMessage) bool {
	if len(condition.Conditions) > 0 {
		return ruleConditionsMatch(condition.Conditions, normalizeRuleMatchMode(condition.MatchMode), msg)
	}
	var source string
	field := strings.ToLower(strings.TrimSpace(condition.Field))
	if operator, exact := ruleExactTextOperator(condition.Operator); exact {
		switch field {
		case "from":
			// 只比较地址，不比较显示名：显示名是发件人可任意伪造的文本，
			// From: "boss@example.com" <attacker@evil.test> 会命中
			// 「发件人 equals boss@example.com / ends-with @example.com」，
			// 反过来「不等于」规则对这类伪造信又会漏掉。UI 字段名也是「发件人地址」。
			return ruleAddressMatches([]string{msg.FromAddress}, operator, condition.Value)
		case "to":
			return ruleAddressMatches(msg.ToAddrs, operator, condition.Value)
		case "cc":
			return ruleAddressMatches(msg.CCAddrs, operator, condition.Value)
		case "attachment":
			// 附件名/MIME 也要逐个比较。拼串后 "equals invoice.pdf" 永远不命中，
			// "not-equals invoice.pdf" 对带该附件的邮件也为真；配 move Trash +
			// 应用到现有邮件会把整个邮箱搬进回收站。
			return ruleAddressMatches(msg.AttachmentValues, operator, condition.Value)
		}
	}
	switch field {
	case "all":
		return true
	case "from":
		source = msg.From
	case "to":
		source = msg.To
	case "cc":
		source = msg.CC
	case "subject":
		source = msg.Subject
	case "body":
		source = msg.BodyText
		if source == "" {
			source = msg.Snippet
		}
	case "attachment":
		source = msg.AttachmentNames
	case "size":
		return ruleNumericConditionMatches(condition, msg.SizeBytes)
	case "date":
		return ruleDateConditionMatches(condition, msg.ReceivedAt)
	default:
		return false
	}
	source = strings.ToLower(source)
	value := strings.ToLower(condition.Value)
	switch strings.ToLower(strings.TrimSpace(condition.Operator)) {
	case "contains":
		return strings.Contains(source, value)
	case "not-contains":
		return !strings.Contains(source, value)
	case "equals":
		return source == value
	case "not-equals":
		return source != value
	case "starts-with":
		return strings.HasPrefix(source, value)
	case "ends-with":
		return strings.HasSuffix(source, value)
	default:
		return strings.Contains(source, value)
	}
}

// ruleExactTextOperator reports the operators that must look at one address at a
// time. "from equals <addr>" used to compare against "<addr> <display name>",
// so it never matched a normal sender; worse, "from not-equals <addr>" matched
// every message with a display name and could trash an entire inbox.
func ruleExactTextOperator(operator string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(operator)) {
	case "equals", "not-equals", "starts-with", "ends-with":
		return strings.ToLower(strings.TrimSpace(operator)), true
	}
	return "", false
}

func ruleAddressMatches(candidates []string, operator, value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	matched := false
	for _, candidate := range candidates {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if candidate == "" {
			continue
		}
		var hit bool
		switch operator {
		case "equals", "not-equals":
			hit = candidate == value
		case "starts-with":
			hit = strings.HasPrefix(candidate, value)
		case "ends-with":
			hit = strings.HasSuffix(candidate, value)
		}
		if hit {
			matched = true
			break
		}
	}
	if operator == "not-equals" {
		return !matched
	}
	return matched
}

func ruleNumericConditionMatches(condition MailRuleCondition, source int64) bool {
	value, ok := parseRuleSizeValue(condition.Value)
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(condition.Operator)) {
	case "gt":
		return source > value
	case "gte":
		return source >= value
	case "lt":
		return source < value
	case "lte":
		return source <= value
	case "equals":
		return source == value
	case "not-equals":
		return source != value
	default:
		return false
	}
}

func parseRuleSizeValue(raw string) (int64, bool) {
	value := strings.ToLower(strings.TrimSpace(raw))
	multiplier := int64(1)
	for _, suffix := range []struct {
		text       string
		multiplier int64
	}{
		{"kb", 1024},
		{"k", 1024},
		{"mb", 1024 * 1024},
		{"m", 1024 * 1024},
		{"gb", 1024 * 1024 * 1024},
		{"g", 1024 * 1024 * 1024},
		{"b", 1},
	} {
		if strings.HasSuffix(value, suffix.text) {
			multiplier = suffix.multiplier
			value = strings.TrimSpace(strings.TrimSuffix(value, suffix.text))
			break
		}
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	// 溢出会让 size 条件静默定成败（回绕成负数 → gt 恒不命中 / lt 恒命中），
	// 直接判为非法值，由规则编辑器回校验错误。
	if multiplier > 0 && n > math.MaxInt64/multiplier {
		return 0, false
	}
	return n * multiplier, true
}

// ruleDateZone 是规则「日期」条件的解释时区，由 BLUE_MAIL_RULE_TIMEZONE 配置；
// 未配置时跟随进程时区。容器默认 TZ=UTC，用 UTC 解释日历日会把 CST 凌晨
// 00:00–08:00 的信算到前一天，"on 2026-12-02" 这类规则整天错位。
var ruleDateZone atomic.Pointer[time.Location]

func ruleDateLocation() *time.Location {
	if zone := ruleDateZone.Load(); zone != nil {
		return zone
	}
	return time.Local
}

func ruleDateConditionMatches(condition MailRuleCondition, source time.Time) bool {
	if source.IsZero() {
		return false
	}
	target, ok := parseRuleDateValue(condition.Value)
	if !ok {
		return false
	}
	source = source.In(ruleDateLocation())
	switch strings.ToLower(strings.TrimSpace(condition.Operator)) {
	case "before", "lt":
		return source.Before(target)
	case "after", "gt":
		return source.After(target)
	case "on", "equals":
		y1, m1, d1 := source.Date()
		y2, m2, d2 := target.Date()
		return y1 == y2 && m1 == m2 && d1 == d2
	case "not-equals":
		y1, m1, d1 := source.Date()
		y2, m2, d2 := target.Date()
		return y1 != y2 || m1 != m2 || d1 != d2
	default:
		return false
	}
}

func parseRuleDateValue(raw string) (time.Time, bool) {
	value := strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, value); err == nil {
			return t.In(ruleDateLocation()), true
		}
	}
	// 只有日期没有时间时按规则时区的日历日解释；以前 Parse 成 UTC 零点，
	// Asia/Shanghai 的 00:00–08:00 邮件会被算到前一天。
	if t, err := time.ParseInLocation("2006-01-02", value, ruleDateLocation()); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// applyRuleFolderMove 按规则把邮件挪到目标文件夹。外部导入件只允许留在该账号的
// 镜像文件夹：规则以前直接建普通 Archive/自定义文件夹并搬过去，邮件随即从外部
// 视图消失（列表按 folder_id 过滤），映射还在、同步也不会重导。不允许时保留原位。
func (a *App) applyRuleFolderMove(ctx context.Context, mailboxID, messageID, desired string) error {
	target, ok := a.externalIMAPMoveTargetForMessage(ctx, mailboxID, messageID, desired)
	if !ok {
		return nil
	}
	folderID, err := a.ensureFolder(ctx, mailboxID, target)
	if err != nil {
		return err
	}
	return a.moveMessageMaildir(ctx, messageID, folderID)
}

func (a *App) applyRuleActions(ctx context.Context, mailboxID, messageID, ruleID string, actions []MailRuleAction, allowExternalDelivery bool) error {
	// 动作之间互不依赖：之前第一个动作失败就 return，后面的 star/label/forward
	// 全部跳过，用户只看到规则「保存成功」。现在逐个执行、收集错误。
	var actionErrs []error
	for _, action := range normalizeRuleActions(actions, "") {
		if err := a.applyRuleAction(ctx, mailboxID, messageID, ruleID, action, allowExternalDelivery); err != nil {
			actionErrs = append(actionErrs, fmt.Errorf("%s: %w", action.Type, err))
		}
	}
	if allowExternalDelivery {
		if recipients := ruleForwardRecipients(normalizeRuleActions(actions, "")); len(recipients) > 0 {
			if err := a.enqueueRuleForward(ctx, mailboxID, messageID, ruleID, recipients); err != nil {
				actionErrs = append(actionErrs, fmt.Errorf("forward: %w", err))
			}
		}
	}
	return errors.Join(actionErrs...)
}

func (a *App) applyRuleAction(ctx context.Context, mailboxID, messageID, ruleID string, action MailRuleAction, allowExternalDelivery bool) error {
	now := a.now().UTC().Format(time.RFC3339Nano)
	switch action.Type {
	case "archive":
		return a.applyRuleFolderMove(ctx, mailboxID, messageID, "Archive")
	case "trash":
		return a.applyRuleFolderMove(ctx, mailboxID, messageID, "Trash")
	case "move":
		return a.applyRuleFolderMove(ctx, mailboxID, messageID, ruleTargetFolder(action.Value))
	case "star":
		starred := true
		if err := a.updateMessageMaildirFlags(ctx, messageID, nil, &starred); err != nil {
			return err
		}
		modSeq, err := a.updateMessageModSeq(ctx, messageID, "")
		if err != nil {
			return err
		}
		_, err = a.db.ExecContext(ctx, `UPDATE messages SET is_starred=1, imap_modseq=CASE WHEN ? > 0 THEN ? ELSE imap_modseq END, updated_at=? WHERE id=?`, modSeq, modSeq, now, messageID)
		return err
	case "mark-read":
		read := true
		if err := a.updateMessageMaildirFlags(ctx, messageID, &read, nil); err != nil {
			return err
		}
		modSeq, err := a.updateMessageModSeq(ctx, messageID, "")
		if err != nil {
			return err
		}
		_, err = a.db.ExecContext(ctx, `UPDATE messages SET is_read=1, imap_modseq=CASE WHEN ? > 0 THEN ? ELSE imap_modseq END, updated_at=? WHERE id=?`, modSeq, modSeq, now, messageID)
		return err
	case "label":
		return a.applyRuleLabel(ctx, mailboxID, messageID, action)
	case "telegram":
		if !allowExternalDelivery {
			return nil
		}
		var userID string
		if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
			return err
		}
		_, err := a.enqueueTelegramNotification(ctx, userID, mailboxID, messageID, ruleID, false)
		return err
	default:
		return nil
	}
}

func (a *App) applyRuleLabel(ctx context.Context, mailboxID, messageID string, action MailRuleAction) error {
	// 外部邮箱导入件在本地标签视图里看不见（列表、线程、标签接口都排除它们），
	// 给它打标签只会留下「外部视图行上有色点、点标签 0 封」的幽灵关联，
	// 并让侧栏标签计数对不上。手工标签接口已经有同一道门，规则路径漏了。
	if external, err := a.messageIsExternalImport(ctx, messageID); err != nil {
		return err
	} else if external {
		return nil
	}
	var label MailLabel
	if action.LabelID != "" {
		var count int
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM mail_labels WHERE id=? AND mailbox_id=?`, action.LabelID, mailboxID).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			// 规则引用的标签已被删除（或不属于这个邮箱）：什么都不做。
			// 以前这里会按 action.Value 的名字 ensureLabel，等于规则在下一封
			// 命中的邮件上把用户刚删掉的标签重新建出来。
			a.log.Warn("rule label does not belong to message mailbox; skipping", "message", messageID, "mailbox", mailboxID, "label", action.LabelID)
			return nil
		}
		label.ID = action.LabelID
	}
	if label.ID == "" {
		name := strings.TrimSpace(action.Value)
		if name == "" {
			name = "规则标签"
		}
		var err error
		label, err = a.ensureLabel(ctx, mailboxID, name, "")
		if err != nil {
			return err
		}
	}
	query := insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,?)`, `(message_id,label_id)`)
	_, err := a.db.ExecContext(ctx, query, messageID, label.ID, a.now().UTC().Format(time.RFC3339Nano))
	return err
}

// resolveRuleLabelTargets 在建规则时校验 label 动作指向的标签真实存在于
// 操作者名下。以前任意 labelId（打错、别的邮箱的、已删的）都能写进规则，
// 执行时才静默退化成「按名字建标签」，用户看到的是「规则建好了但标签不对」。
//
// 账号级规则的 label 动作只保留名称：labelId 绑定在某个邮箱上，存下来后
// 在其它邮箱里永远查不到，规则会 201 保存却一封都不打标签。按名称匹配
// 才能让规则在每个命中的邮箱里落到各自的同名标签上。
func (a *App) resolveRuleLabelTargets(ctx context.Context, userID, mailboxID string, actions []MailRuleAction) ([]MailRuleAction, error) {
	for i := range actions {
		action := &actions[i]
		if action.Type != "label" || action.LabelID == "" {
			continue
		}
		query := `SELECT l.name FROM mail_labels l JOIN mailboxes mb ON mb.id=l.mailbox_id WHERE l.id=? AND mb.user_id=?`
		args := []any{action.LabelID, userID}
		if mailboxID != "" {
			query += ` AND l.mailbox_id=?`
			args = append(args, mailboxID)
		}
		var name string
		if err := a.db.QueryRowContext(ctx, query, args...).Scan(&name); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("%w: label %q does not belong to this mailbox", errRuleLabelNotFound, action.LabelID)
			}
			return nil, err
		}
		if mailboxID == "" {
			name = strings.TrimSpace(name)
			if name == "" {
				return nil, fmt.Errorf("%w: label %q has no name", errRuleLabelNotFound, action.LabelID)
			}
			action.Value = name
			action.LabelID = ""
		}
	}
	return actions, nil
}

var errRuleLabelNotFound = errors.New("rule label not found")

func ruleTargetFolder(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "inbox":
		return "Inbox"
	case "archive":
		return "Archive"
	case "spam":
		return "Spam"
	case "trash":
		return "Trash"
	default:
		// 规则支持「移动到自定义文件夹」；以前这里一律返回 Archive，
		// 用户选 Receipts 结果信被塞进 Archive，还报告应用成功。
		name := strings.TrimSpace(value)
		if name != "" {
			if normalized, err := normalizeFolderNameForUser(name); err == nil && !isSystemFolderName(normalized) {
				return normalized
			}
		}
		return "Archive"
	}
}

func (a *App) applyRuleToExistingMessages(ctx context.Context, userID, mailboxID string, rule MailRule) (int64, int64, error) {
	// 对外投递类动作（转发、Telegram 推送）不参与「应用到已有邮件」：UI 的
	// 说明就是「不执行自动转发或 Telegram 通知」。之前只过滤了 forward，
	// telegram-only 规则会报告「已应用 N 封」而实际什么都没做。
	existingActions := make([]MailRuleAction, 0, len(rule.Actions))
	for _, action := range normalizeRuleActions(rule.Actions, "") {
		if action.Type != "forward" && action.Type != "telegram" {
			existingActions = append(existingActions, action)
		}
	}
	if len(existingActions) == 0 {
		return 0, 0, nil
	}
	args := []any{userID}
	where := `mb.user_id=?`
	if mailboxID != "" {
		where += ` AND m.mailbox_id=?`
		args = append(args, mailboxID)
	}
	rows, err := a.db.QueryContext(ctx, `SELECT m.id FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id WHERE `+where, args...)
	if err != nil {
		return 0, 0, err
	}
	// 先把 id 收完、关掉游标，再批量查详情。
	//
	// SQLite 只有一条连接（database.go 里 SetMaxOpenConns(1)），游标没关就再发
	// 一条查询会永远拿不到连接：这里以前是在 rows.Next() 循环里调 ruleMessageByID，
	// 等于把整个进程的数据库连接占死，任何「应用到已有邮件」的规则都能让站点挂住。
	// 收完 id 后也不能逐封点查：10 万封就是 20 万次往返。
	ids := make([]string, 0, 256)
	for rows.Next() {
		var messageID string
		if err := rows.Scan(&messageID); err != nil {
			rows.Close()
			return 0, 0, err
		}
		ids = append(ids, messageID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()

	// 单封失败不中止整批：以前第一封 rename 失败就把后面的邮件全跳过，
	// 接口仍返回 201，用户只看到「已应用 N 封」而不知道有一批没动。
	//
	// 命中就立刻应用，不要把匹配到的邮件攒起来：ruleMessage 带整段 body_text，
	// 十万封的邮箱攒满就是几百 MB，而且是「等全部扫完才开始动第一封」。
	var applied, failed int64
	var applyErrs []error
	applyOne := func(msg ruleMessage) {
		if err := a.applyRuleActions(ctx, msg.MailboxID, msg.ID, rule.ID, existingActions, false); err != nil {
			failed++
			applyErrs = append(applyErrs, fmt.Errorf("%s: %w", msg.ID, err))
			return
		}
		applied++
	}
	for start := 0; start < len(ids); start += ruleApplyScanBatch {
		end := min(start+ruleApplyScanBatch, len(ids))
		batch, err := a.ruleMessagesByIDs(ctx, ids[start:end])
		if err != nil {
			return applied, failed, err
		}
		for _, msg := range batch {
			// 「应用到已有邮件」不动回收站/垃圾邮件里的信：这两处是用户已经
			// 判定为待删除/垃圾的内容，规则再打标签/星标/移动会把它们拉回
			// 正常视图，甚至改变「清空回收站」的预期。
			if isTrashFolderName(msg.FolderName) || isSpamFolderName(msg.FolderName) {
				continue
			}
			if ruleMatches(rule, msg) {
				applyOne(msg)
			}
		}
	}
	return applied, failed, errors.Join(applyErrs...)
}

// ruleApplyScanBatch 是一次批量取详情、比对的邮件数。
//
// 「应用到已有邮件」以前对每一封邮件各发一次 SELECT（还带整段 body_text），
// 10 万封的邮箱就是 10 万次往返；这里按批取，把往返压到百分之一。
const ruleApplyScanBatch = 200

// ruleMessagesByIDs 批量取规则匹配需要的列，附件名单独一次查询再按 message_id 归组。
func (a *App) ruleMessagesByIDs(ctx context.Context, ids []string) ([]ruleMessage, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := a.db.QueryContext(ctx, `SELECT m.id,COALESCE(m.mailbox_id,''),COALESCE(f.name,''),COALESCE(m.from_addr,''),COALESCE(m.from_name,''),m.to_addrs,m.cc_addrs,m.subject,m.snippet,m.body_text,m.size_bytes,m.received_at
		FROM messages m LEFT JOIN folders f ON f.id=m.folder_id WHERE m.id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	messages := make([]ruleMessage, 0, len(ids))
	for rows.Next() {
		var msg ruleMessage
		var fromAddr, fromName, toAddrs, ccAddrs, receivedAt string
		if err := rows.Scan(&msg.ID, &msg.MailboxID, &msg.FolderName, &fromAddr, &fromName, &toAddrs, &ccAddrs, &msg.Subject, &msg.Snippet, &msg.BodyText, &msg.SizeBytes, &receivedAt); err != nil {
			rows.Close()
			return nil, err
		}
		msg = ruleMessageWithAddressFields(msg, fromAddr, fromName, toAddrs, ccAddrs)
		msg.ReceivedAt = parseTime(receivedAt)
		messages = append(messages, msg)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	values, err := a.ruleAttachmentValuesByMessages(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range messages {
		messages[i].AttachmentValues = values[messages[i].ID]
		messages[i].AttachmentNames = strings.Join(messages[i].AttachmentValues, " ")
	}
	return messages, nil
}

func (a *App) ruleAttachmentValuesByMessages(ctx context.Context, ids []string) (map[string][]string, error) {
	result := make(map[string][]string, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := a.db.QueryContext(ctx, `SELECT message_id,filename,content_type FROM attachments WHERE message_id IN (`+placeholders+`) ORDER BY message_id,filename`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var messageID, filename, contentType string
		if err := rows.Scan(&messageID, &filename, &contentType); err != nil {
			return nil, err
		}
		if filename != "" {
			result[messageID] = append(result[messageID], filename)
		}
		if contentType != "" {
			result[messageID] = append(result[messageID], contentType)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// ruleFolderReferences 返回把邮件搬进指定文件夹的收件规则名。
// 文件夹删掉后规则仍会在新邮件到达时把文件夹重新建出来，所以要提前告知用户。
func (a *App) ruleFolderReferences(ctx context.Context, userID, folderName string) []string {
	target := strings.TrimSpace(folderName)
	if target == "" {
		return []string{}
	}
	names := []string{}
	rows, err := a.db.QueryContext(ctx, `SELECT name,actions_json,action FROM mail_rules WHERE user_id=? ORDER BY created_at,id`, userID)
	if err != nil {
		a.log.Warn("failed to load rules for folder references", "user", userID, "error", err)
		return names
	}
	defer rows.Close()
	for rows.Next() {
		var name, actionsJSON, legacyAction string
		if err := rows.Scan(&name, &actionsJSON, &legacyAction); err != nil {
			continue
		}
		for _, action := range decodeRuleActions(actionsJSON, legacyAction) {
			if action.Type == "move" && strings.EqualFold(strings.TrimSpace(action.Value), target) {
				names = append(names, name)
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("failed to scan rules for folder references", "user", userID, "error", err)
	}
	return names
}
