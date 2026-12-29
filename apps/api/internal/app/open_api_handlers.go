package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"
)

const openAPIDomainsSelect = `SELECT id,name,status,dkim_selector,dkim_public_key,dns_status,dns_checked_at,created_at FROM domains`

func (a *App) handleOpenAPIListDomains(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// Omit the optional field from the key for pre-existing filtered cursors.
	fields := []string{"status", "dnsStatus"}
	if r.URL.Query().Has("dnsDueBefore") {
		fields = append(fields, "dnsDueBefore")
	}
	page, err := parseOpenAPIResourcePage(r, "domains", fields...)
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args, err := domainsListQuery(page.filters)
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args = page.sql(query, args, "name", "id")
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list domains")
		return
	}
	defer rows.Close()
	items := []Domain{}
	for rows.Next() {
		item, err := scanDomain(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan domains")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list domains")
		return
	}
	next := ""
	if len(items) > page.limit {
		items = items[:page.limit]
		last := items[len(items)-1]
		next = page.nextCursor(last.Name, last.ID)
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
}

func (a *App) handleOpenAPIGetDomain(w http.ResponseWriter, r *http.Request) {
	domain, err := a.domainByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to load domain", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to load domain")
			return
		}
		respondError(w, http.StatusNotFound, "domain not found")
		return
	}
	respondJSON(w, http.StatusOK, domain)
}

const openAPIMailboxesSelect = `SELECT mb.id,mb.user_id,u.email,mb.domain_id,mb.local_part,mb.address,mb.display_name,mb.quota_mb,mb.status,mb.created_at
		FROM mailboxes mb JOIN users u ON u.id=mb.user_id`

func (a *App) handleOpenAPIListMailboxes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	page, err := parseOpenAPIResourcePage(r, "mailboxes", "status", "domainId", "userId")
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args, err := mailboxesListQuery(page.filters)
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args = page.sql(query, args, "mb.address", "mb.id")
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list mailboxes")
		return
	}
	defer rows.Close()
	items := []Mailbox{}
	for rows.Next() {
		item, err := scanMailbox(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan mailboxes")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list mailboxes")
		return
	}
	next := ""
	if len(items) > page.limit {
		items = items[:page.limit]
		last := items[len(items)-1]
		next = page.nextCursor(last.Address, last.ID)
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
}

func (a *App) handleOpenAPICreateMailbox(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DomainID    string `json:"domainId"`
		LocalPart   string `json:"localPart"`
		DisplayName string `json:"displayName"`
		Password    string `json:"password"`
		QuotaMB     *int   `json:"quotaMb"`
		OwnerEmail  string `json:"ownerEmail"`
		UserID      string `json:"userId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if err := requireString("domainId", req.DomainID); err != nil {
		badRequest(w, err)
		return
	}
	if err := requireString("localPart", req.LocalPart); err != nil {
		badRequest(w, err)
		return
	}
	if err := validatePasswordLength(req.Password); err != nil {
		badRequest(w, err)
		return
	}
	domain, err := a.domainByID(r.Context(), req.DomainID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to load domain for mailbox creation", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to load domain")
			return
		}
		respondError(w, http.StatusNotFound, "domain not found")
		return
	}
	localPart, err := requireCleanLocalPart(req.LocalPart)
	if err != nil {
		badRequest(w, err)
		return
	}
	if localPart == "" {
		badRequest(w, errors.New("localPart is required"))
		return
	}
	// 省略 = 默认 1024；显式 0 = 不限（与 Dovecot 0M、配额校验同一口径）。
	quotaMB := 1024
	if req.QuotaMB != nil {
		if *req.QuotaMB < 0 {
			badRequest(w, errors.New("quotaMb must not be negative"))
			return
		}
		quotaMB = *req.QuotaMB
	}
	address := localPart + "@" + domain.Name
	if err := validatePasswordForAccount(req.Password, address); err != nil {
		badRequest(w, err)
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = address
	}
	if err := validateDisplayText(displayName, 80, false); err != nil {
		badRequest(w, fmt.Errorf("displayName: %w", err))
		return
	}
	if _, ok := r.Context().Value(apiTokenScopesContextKey).(map[string]bool); !ok {
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	// Pin the selected owner. Losing a user between lookup and commit must
	// never turn an attachment into account creation, or vice versa.
	userID := strings.TrimSpace(req.UserID)
	checkedEmail := ""
	if userID == "" {
		checkedEmail = normalizeEmail(req.OwnerEmail)
		if checkedEmail == "" {
			checkedEmail = normalizeEmail(address)
		}
		if !strings.Contains(checkedEmail, "@") {
			badRequest(w, errors.New("invalid owner email"))
			return
		}
		err := a.db.QueryRowContext(r.Context(), "SELECT id FROM users WHERE email=?", checkedEmail).Scan(&userID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusInternalServerError, "failed to resolve mailbox owner")
			return
		}
	}
	var passwordHash string
	if userID == "" {
		if !userHasPermission(currentUser(r), PermissionUsersCreate) {
			respondError(w, http.StatusForbidden, "admin.users.create permission required to create a new owner")
			return
		}
		if err := validatePasswordForAccount(req.Password, checkedEmail); err != nil {
			badRequest(w, err)
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to hash password")
			return
		}
		passwordHash = string(hash)
	}
	// 与删除域共用 collectionMu，避免在「域无邮箱」检查与删除之间插入邮箱。
	a.collectionMu.Lock()
	defer a.collectionMu.Unlock()
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	var write *adminWriteTx
	if userID == "" {
		write = a.guardAdminCredentialTx(w, r, tx, "mailboxes:write")
		if write == nil {
			return
		}
		actor := currentUser(r)
		fresh := &User{ID: actor.ID, Role: actor.Role}
		if err := a.attachUserGrants(r.Context(), tx, fresh); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load permissions")
			return
		}
		if !userHasPermission(fresh, PermissionMailboxesCreate) || !userHasPermission(fresh, PermissionUsersCreate) {
			respondError(w, http.StatusForbidden, "permission required to create mailbox and owner")
			return
		}
		userID = newID("usr")
		now := a.now().UTC().Format(time.RFC3339Nano)
		_, err = tx.ExecContext(r.Context(), "INSERT INTO users(id,email,display_name,role,password_hash,disabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)", userID, checkedEmail, displayName, "user", passwordHash, 0, now, now)
		if err != nil {
			if isUniqueViolation(err) {
				respondError(w, http.StatusConflict, "owner changed, reload and retry")
			} else {
				respondError(w, http.StatusInternalServerError, "failed to create mailbox owner")
			}
			return
		}
	} else {
		write = a.guardAdminTargetTx(w, r, tx, userID, checkedEmail, PermissionMailboxesCreate, "mailboxes:write")
		if write == nil {
			return
		}
		var disabled int
		if err := tx.QueryRowContext(r.Context(), "SELECT password_hash,disabled FROM users WHERE id=?", userID).Scan(&passwordHash, &disabled); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load owner password")
			return
		}
		if intBool(disabled) {
			badRequest(w, errors.New("owner user is disabled"))
			return
		}
	}
	// Same rationale as the admin panel: an API caller with mailbox-write scope is
	// trusted to exceed a user's quota, but the creation is still counted.
	mailboxID, err := a.createMailboxWithPasswordHashTx(r.Context(), tx, userID, req.DomainID, localPart, displayName, passwordHash, quotaMB, "active", nil)
	if err != nil {
		a.respondOpenAPICreateMailboxError(w, err)
		return
	}
	mailbox, err := createdMailboxTx(r.Context(), tx, Mailbox{ID: mailboxID, UserID: userID, DomainID: req.DomainID, LocalPart: localPart, DisplayName: displayName, QuotaMB: quotaMB})
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox")
		return
	}
	if !write.commitOrRespond(w, "failed to create mailbox") {
		return
	}
	respondJSON(w, http.StatusCreated, mailbox)
}

func (a *App) respondOpenAPICreateMailboxError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errInvalidMailboxLocalPart),
		errors.Is(err, errReservedMailboxLocalPart),
		errors.Is(err, errInactiveDomain):
		badRequest(w, err)
	case errors.Is(err, errMailboxAddressIsLogin) || errors.Is(err, errMailboxAddressIsAlias),
		errors.Is(err, errMailboxCountLimitReached),
		errors.Is(err, errMailboxDailyLimitReached):
		respondError(w, http.StatusConflict, err.Error())
	case isUniqueViolation(err):
		respondError(w, http.StatusConflict, "mailbox address already exists")
	default:
		a.log.Warn("failed to create mailbox", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create mailbox")
	}
}

func (a *App) handleOpenAPIGetMailbox(w http.ResponseWriter, r *http.Request) {
	mailbox, err := a.mailboxByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to load mailbox", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to load mailbox")
			return
		}
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	respondJSON(w, http.StatusOK, mailbox)
}

func (a *App) handleOpenAPIUpdateMailbox(w http.ResponseWriter, r *http.Request) {
	if _, ok := r.Context().Value(apiTokenScopesContextKey).(map[string]bool); !ok {
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	a.updateMailbox(w, r, true)
}

func (a *App) handleOpenAPIDeleteMailbox(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := a.collectionTargetInUse(r.Context(), "mailbox", id); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	if _, ok := r.Context().Value(apiTokenScopesContextKey).(map[string]bool); !ok {
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	a.deleteAuthorizedMailbox(w, r, id, func(owner string) *adminWriteTx {
		tx, err := a.db.BeginTx(r.Context(), nil)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to start transaction")
			return nil
		}
		write := a.guardAdminTargetTx(w, r, tx, owner, "", PermissionMailboxesDelete, "mailboxes:write")
		if write == nil {
			tx.Rollback()
			return nil
		}
		return write
	})
}

func (a *App) handleOpenAPIResetMailboxPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if err := validatePasswordLength(req.Password); err != nil {
		badRequest(w, err)
		return
	}
	mailboxID := chi.URLParam(r, "id")
	var userID string
	if err := a.db.QueryRowContext(r.Context(), `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusInternalServerError, "failed to load mailbox")
			return
		}
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	// 这条路径同样不能成为「普通管理员改掉超级管理员口令」的后门。
	if !a.adminTargetGuard(w, r, userID) {
		return
	}
	var targetEmail string
	if err := a.db.QueryRowContext(r.Context(), `SELECT email FROM users WHERE id=?`, userID).Scan(&targetEmail); err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	if err := validatePasswordForAccount(req.Password, targetEmail); err != nil {
		badRequest(w, err)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to hash password")
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	write := a.guardAdminResetTx(w, r, tx, userID, targetEmail)
	if write == nil {
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE users SET password_hash=?,updated_at=? WHERE id=?`, string(hash), now, userID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reset password")
		return
	}
	// Keep the user -> mailbox lock order used for reassignment. If the
	// address changed hands during bcrypt, roll back the old owner's reset.
	ownerQuery := "SELECT user_id FROM mailboxes WHERE id=?"
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		ownerQuery += " FOR UPDATE"
	}
	var owner string
	err = tx.QueryRowContext(r.Context(), ownerQuery, mailboxID).Scan(&owner)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	case err != nil:
		respondError(w, http.StatusInternalServerError, "failed to load mailbox")
		return
	case owner != userID:
		respondError(w, http.StatusConflict, "mailbox owner changed, reload and retry")
		return
	}
	res, err := tx.ExecContext(r.Context(), `UPDATE mailboxes SET password_hash=?,updated_at=? WHERE user_id=?`, string(hash), now, userID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reset mailbox passwords")
		return
	}
	affected, err := res.RowsAffected()
	if err != nil || affected == 0 {
		respondError(w, http.StatusInternalServerError, "failed to reset mailbox passwords")
		return
	}
	// Same containment as the admin UI reset: this endpoint resets somebody else's
	// password, so their sessions and API tokens go with it.
	if err := a.containUserAfterAdminResetTx(r.Context(), tx, userID, now); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke sessions")
		return
	}
	if total, err := verifyPasswordChangeTx(r.Context(), tx, userID, string(hash)); err != nil || total != affected {
		respondError(w, http.StatusInternalServerError, "failed to verify password update")
		return
	}
	if !write.commitOrRespond(w, "failed to save password") {
		return
	}
	a.auditAdmin(r, "user.password.reset", userID)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "affectedMailboxes": affected})
}

func (a *App) handleOpenAPISendMail(w http.ResponseWriter, r *http.Request) {
	var req mailComposeInput
	if err := a.decodeComposeJSON(r, &req); err != nil {
		respondComposeDecodeError(w, err)
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, req.MailboxID)
	if err != nil {
		respondOpenAPILookupError(w, err, "mailbox")
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	requestJSON, _ := json.Marshal(req)
	requestSum := sha256.Sum256(requestJSON)
	requestHash := hex.EncodeToString(requestSum[:])
	if idempotencyKey != "" {
		if len(idempotencyKey) > 128 || strings.ContainsAny(idempotencyKey, "\r\n") {
			badRequest(w, errors.New("invalid Idempotency-Key"))
			return
		}
		status, replayed, err := a.reserveOpenAPISendIdempotency(r.Context(), currentUser(r).ID, idempotencyKey, requestHash)
		if err != nil {
			if errors.Is(err, errIdempotencyKeyReused) || errors.Is(err, errIdempotencyKeyInProgress) {
				respondError(w, http.StatusConflict, err.Error())
				return
			}
			a.log.Warn("failed to reserve send idempotency key", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to reserve idempotency key")
			return
		}
		if replayed {
			w.Header().Set("Idempotency-Replayed", "true")
			respondJSON(w, http.StatusOK, status)
			return
		}
	}
	msg, err := a.sendMailWithSource(r.Context(), currentUser(r), mb, req, sendSourceOpenAPI)
	if err != nil {
		if idempotencyKey != "" {
			// The request itself may have been canceled during delivery. Release
			// only this pending request so a retry need not wait for expiry.
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			if _, cleanupErr := a.db.ExecContext(cleanupCtx, `DELETE FROM send_idempotency_keys WHERE user_id=? AND idempotency_key=? AND request_hash=? AND sent_message_id=''`, currentUser(r).ID, idempotencyKey, requestHash); cleanupErr != nil {
				a.log.Warn("failed to release send idempotency key", "error", cleanupErr)
			}
		}
		a.respondSendError(w, err)
		return
	}
	status := openAPISendStatusFromMessage(msg, mb.Address)
	if msg.SendQueueID != "" {
		if item, err := a.loadOpenAPIQueueForSend(r.Context(), msg.SendQueueID, msg.ID, mb.UserID); err == nil {
			status = openAPISendStatusFromQueue(item, mb.Address)
		}
	} else {
		item, err := a.loadLatestSendQueueForMailboxMessage(r.Context(), msg.ID, mb.ID)
		if err == nil {
			status = openAPISendStatusFromQueue(item, mb.Address)
		}
	}
	if err := a.applyDeliveryStatus(r.Context(), &status); err != nil {
		// 邮件已经入队/发出，不能因为回执查询失败改成 500 让客户端重发。
		// 查询失败时不带回执，避免把残缺的收件人状态当成完整结果。
		a.log.Warn("failed to load delivery status after send", "message", status.MessageID, "error", err)
	}
	if idempotencyKey != "" {
		a.finalizeOpenAPISendIdempotency(r.Context(), currentUser(r).ID, idempotencyKey, status.MessageID, status.QueueID)
	}
	respondJSON(w, http.StatusCreated, status)
}

// finalizeOpenAPISendIdempotency 回写幂等键的最终结果。
// 这次写失败不能让错误消失：行会停在「已预留、sent_message_id 为空」，
// 客户端用同一个 Idempotency-Key 重试只会拿到 409，而邮件其实已经发出去了
// （该行要到 24 小时后才被清理语句删掉）。此时唯一能救场的线索是日志。
func (a *App) finalizeOpenAPISendIdempotency(ctx context.Context, userID, key, messageID, queueID string) {
	// 发送本身可能已让客户端断开；回写必须脱离请求取消，否则三次重试都会
	// 立即失败，把幂等行卡在「已预留、sent_message_id 为空」直到 24 小时清理。
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if _, err = a.db.ExecContext(finalizeCtx, `UPDATE send_idempotency_keys SET sent_message_id=?,queue_id=? WHERE user_id=? AND idempotency_key=?`, messageID, queueID, userID, key); err == nil {
			return
		}
		if attempt < 2 {
			time.Sleep(time.Duration(attempt+1) * 100 * time.Millisecond)
		}
	}
	a.log.Warn("failed to finalize send idempotency key",
		"user", userID, "message", messageID, "queue", queueID, "error", err)
}

func (a *App) handleOpenAPISendStatus(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	item, err := a.readOpenAPISendQueue(r, id)
	var status openAPISendStatus
	switch {
	case err == nil:
		status = openAPISendStatusFromQueue(item, sendQueueMailboxAddress(item))
	case errors.Is(err, sql.ErrNoRows):
		// Local deliveries can have a Sent copy without a queue row.
		msg, err := a.loadOpenAPISentMessageForUser(r.Context(), id, user.ID)
		if err != nil {
			respondOpenAPISendQueueLookupError(w, err)
			return
		}
		status = openAPISendStatusFromMessage(msg, msg.MailboxAddress)
	default:
		respondOpenAPISendQueueLookupError(w, err)
		return
	}
	if err := a.applyDeliveryStatus(r.Context(), &status); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load delivery status")
		return
	}
	respondJSON(w, http.StatusOK, status)
}

// Keep messages first on SQLite. Starting from folders forces a temporary
// sort across folders even when a small page can use the received_at index.
const openAPIMessageFrom = ` FROM messages m CROSS JOIN folders f
	WHERE f.id=m.folder_id AND f.mailbox_id=m.mailbox_id AND m.mailbox_id=?
	AND EXISTS (SELECT 1 FROM mailboxes WHERE id=? AND user_id=? AND status='active')`

// openAPIMessageFilters adds optional flag filters and a half-open received_at
// range. Compare against the stored UTC format so the time indexes stay usable.
func openAPIMessageFilters(params url.Values) (string, []any, error) {
	var where strings.Builder
	var args []any
	for _, filter := range []struct{ name, clause string }{
		{"isRead", " AND m.is_read=?"},
		{"isStarred", " AND m.is_starred=?"},
		{"hasAttachments", " AND m.has_attachments=?"},
	} {
		values, exists := params[filter.name]
		if !exists {
			continue
		}
		if len(values) != 1 || values[0] != "true" && values[0] != "false" {
			return "", nil, fmt.Errorf("%s must be a single true or false value", filter.name)
		}
		where.WriteString(filter.clause)
		args = append(args, boolInt(values[0] == "true"))
	}
	bounds, err := parseAccountTimeRange(params, "receivedFrom", "receivedBefore")
	if err != nil {
		return "", nil, err
	}
	for _, filter := range []struct {
		name, clause string
		stamp        time.Time
	}{
		{"receivedFrom", " AND m.received_at>=?", bounds.from},
		{"receivedBefore", " AND m.received_at<?", bounds.before},
	} {
		if filter.stamp.IsZero() {
			continue
		}
		utc := filter.stamp.UTC()
		if utc.Year() < 0 || utc.Year() > 9999 {
			return "", nil, fmt.Errorf("%s is outside the supported UTC range", filter.name)
		}
		where.WriteString(filter.clause)
		args = append(args, utc.Format(messageTimestampLayout))
	}
	if bounds.from.IsZero() && !bounds.before.IsZero() {
		// An empty legacy timestamp is unknown and would otherwise sort before every bound.
		where.WriteString(" AND m.received_at>''")
	}
	return where.String(), args, nil
}

func (a *App) handleOpenAPIMailboxMessages(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mailboxID := strings.TrimSpace(chi.URLParam(r, "id"))
	params, paramsErr := url.ParseQuery(r.URL.RawQuery)
	folder := strings.TrimSpace(params.Get("folder"))
	if folder == "" {
		folder = "Inbox"
	}
	allFolders := strings.EqualFold(folder, "all")
	// Resolve the folder while checking ownership. A unique match allows the
	// mailbox/folder/time index to seek directly to even a nearly empty folder.
	var matches int
	var folderID sql.NullString
	var err error
	if allFolders {
		err = a.db.QueryRowContext(r.Context(), `SELECT 1 FROM mailboxes WHERE id=? AND user_id=? AND status='active'`, mailboxID, user.ID).Scan(&matches)
	} else {
		err = a.db.QueryRowContext(r.Context(), `SELECT COUNT(f.id),MIN(f.id)
			FROM mailboxes mb LEFT JOIN folders f ON f.mailbox_id=mb.id AND LOWER(f.name)=LOWER(?)
			WHERE mb.id=? AND mb.user_id=? AND mb.status='active' GROUP BY mb.id`, folder, mailboxID, user.ID).Scan(&matches, &folderID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox")
		return
	}
	if paramsErr != nil {
		badRequest(w, errors.New("invalid query parameters"))
		return
	}
	limit := parseOpenAPILimit(r, 30, 100)
	cursorReceivedAt, cursorID, offset, err := parseMessageListCursor(params.Get("cursor"))
	if err != nil {
		badRequest(w, err)
		return
	}
	q := strings.TrimSpace(params.Get("q"))
	like, err := apiMessageSearchLike(q)
	if err != nil {
		badRequest(w, err)
		return
	}
	filters, filterArgs, err := openAPIMessageFilters(params)
	if err != nil {
		badRequest(w, err)
		return
	}
	// Recheck the mailbox and name against the rows being returned in case of
	// a concurrent transfer or rename. Legacy case variants must all match.
	where := openAPIMessageFrom + filters
	args := []any{mailboxID, mailboxID, user.ID}
	args = append(args, filterArgs...)
	if !allFolders {
		if matches == 0 {
			respondJSON(w, http.StatusOK, map[string]any{"items": []MailMessage{}, "nextCursor": ""})
			return
		}
		if matches == 1 {
			where += " AND m.folder_id=?"
			args = append(args, folderID.String)
		}
		where += " AND lower(f.name)=lower(?)"
		args = append(args, folder)
	}
	if q != "" {
		if a.canUseMessageFTS(q) {
			// 同 webmail：FTS 结果与附件名 UNION 成一个 IN 子查询，避免 OR 让
			// SQLite 放弃 FTS 索引驱动。
			where += " AND m.id IN (SELECT id FROM messages WHERE rowid IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?) UNION SELECT sa.message_id FROM attachments sa WHERE LOWER(sa.filename) LIKE LOWER(?) ESCAPE '!')"
			args = append(args, messageFTSLiteralQuery(q, openAPISearchColumns), like)
		} else {
			filter, filterArgs, err := apiMessageSearchLikeFilter(q, like)
			if err != nil {
				badRequest(w, err)
				return
			}
			where += " AND (" + filter + ")"
			args = append(args, filterArgs...)
		}
	}
	if cursorReceivedAt != "" {
		where += " AND (m.received_at,m.id) < (?,?)"
		args = append(args, cursorReceivedAt, cursorID)
	}
	args = append(args, limit+1)
	query := `SELECT m.id,m.mailbox_id,m.folder_id,f.name,m.message_uid,m.imap_uid,m.imap_modseq,m.message_id,COALESCE(m.thread_id,''),m.subject,m.from_addr,COALESCE(m.from_name,''),m.to_addrs,m.cc_addrs,m.bcc_addrs,m.sent_at,m.received_at,m.snippet,m.is_read,m.is_starred,m.has_attachments,m.size_bytes,substr(COALESCE(m.body_text,''),1,8000),` + localThreadCountSQL + `
		` + where + `
		ORDER BY m.received_at DESC,m.id DESC LIMIT ?`
	if offset > 0 {
		query += " OFFSET ?"
		args = append(args, offset)
	}
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load messages")
		return
	}
	defer rows.Close()
	items := []MailMessage{}
	nextCursor := ""
	for rows.Next() {
		if len(items) == limit {
			last := items[limit-1]
			nextCursor = encodeMessageListCursor(last.ReceivedAt, last.ID)
			break
		}
		item, err := scanMessageSummary(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan messages")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load messages")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": nextCursor})
}

type domainScanner interface{ Scan(dest ...any) error }

func scanDomain(row domainScanner) (Domain, error) {
	var item Domain
	var checked sql.NullString
	var created string
	err := row.Scan(&item.ID, &item.Name, &item.Status, &item.DKIMSelector, &item.DKIMPublicKey, &item.DNSStatus, &checked, &created)
	if err != nil {
		return item, err
	}
	item.DNSCheckedAt = nullableTime(checked)
	item.CreatedAt = parseTime(created)
	return item, nil
}

type mailboxScanner interface{ Scan(dest ...any) error }

func scanMailbox(row mailboxScanner) (Mailbox, error) {
	return scanMailboxWith(row)
}

func scanMailboxWith(row mailboxScanner, extra ...any) (Mailbox, error) {
	var item Mailbox
	var created string
	dest := []any{&item.ID, &item.UserID, &item.UserEmail, &item.DomainID, &item.LocalPart, &item.Address, &item.DisplayName, &item.QuotaMB, &item.Status, &created}
	err := row.Scan(append(dest, extra...)...)
	if err != nil {
		return item, err
	}
	item.CreatedAt = parseTime(created)
	return item, nil
}

type openAPISendStatus struct {
	ID                string                   `json:"id"`
	QueueID           string                   `json:"queueId,omitempty"`
	Status            string                   `json:"status"`
	QueueStatus       string                   `json:"queueStatus,omitempty"`
	MessageID         string                   `json:"messageId"`
	RFCMessageID      string                   `json:"rfcMessageId"`
	MailboxID         string                   `json:"mailboxId"`
	MailboxAddress    string                   `json:"mailboxAddress,omitempty"`
	Subject           string                   `json:"subject,omitempty"`
	Recipients        []string                 `json:"recipients,omitempty"`
	AttemptCount      int                      `json:"attemptCount,omitempty"`
	MaxAttempts       int                      `json:"maxAttempts,omitempty"`
	NextAttemptAt     *time.Time               `json:"nextAttemptAt,omitempty"`
	LastError         string                   `json:"lastError,omitempty"`
	CreatedAt         time.Time                `json:"createdAt"`
	UpdatedAt         *time.Time               `json:"updatedAt,omitempty"`
	DeliveredAt       *time.Time               `json:"deliveredAt,omitempty"`
	RecipientStatuses []openAPIRecipientStatus `json:"recipientStatuses,omitempty"`
}

type openAPIRecipientStatus struct {
	queueID    string
	Recipient  string    `json:"recipient"`
	Status     string    `json:"status"`
	Reason     string    `json:"reason,omitempty"`
	Provider   string    `json:"provider,omitempty"`
	OccurredAt time.Time `json:"occurredAt"`
}

func sendQueueMailboxAddress(item SendQueueEntry) string {
	if item.MailboxAddress != "" {
		return item.MailboxAddress
	}
	return item.MailFrom
}

func openAPISendStatusFromQueue(item SendQueueEntry, mailboxAddress string) openAPISendStatus {
	status := item.Status
	if status == sendQueueStatusDelivered {
		status = "relayed"
	}
	return openAPISendStatus{
		ID:             firstNonEmpty(item.SentMessageID, item.ID),
		QueueID:        item.ID,
		Status:         status,
		QueueStatus:    item.Status,
		MessageID:      item.SentMessageID,
		RFCMessageID:   item.MessageID,
		MailboxID:      item.MailboxID,
		MailboxAddress: mailboxAddress,
		Subject:        item.Subject,
		Recipients:     item.Recipients,
		AttemptCount:   item.AttemptCount,
		MaxAttempts:    item.MaxAttempts,
		NextAttemptAt:  timePtr(item.NextAttemptAt),
		LastError:      item.LastError,
		CreatedAt:      item.CreatedAt,
		UpdatedAt:      timePtr(item.UpdatedAt),
		DeliveredAt:    item.DeliveredAt,
	}
}

var (
	errIdempotencyKeyReused     = errors.New("Idempotency-Key was already used with a different request")
	errIdempotencyKeyInProgress = errors.New("a request with this Idempotency-Key is still processing")
)

func (a *App) reserveOpenAPISendIdempotency(ctx context.Context, userID, key, requestHash string) (openAPISendStatus, bool, error) {
	now := a.now().UTC()
	cutoff := now.Add(-24 * time.Hour)
	// UTC RFC3339Nano omits trailing zeros, so e.g. .11Z sorts before .1Z.
	// Keep the indexed whole-second bound and compare variable fractions
	// without the Z suffix. This also handles existing whole-second rows.
	if _, err := a.db.ExecContext(ctx, `DELETE FROM send_idempotency_keys WHERE created_at<=? AND REPLACE(created_at,'Z','')<=?`,
		cutoff.Format(time.RFC3339), strings.TrimSuffix(cutoff.Format(time.RFC3339Nano), "Z")); err != nil {
		return openAPISendStatus{}, false, err
	}
	query := insertIgnoreSQL(a.config().DBDriver, `INSERT INTO send_idempotency_keys(user_id,idempotency_key,request_hash,created_at) VALUES(?,?,?,?)`, `(user_id,idempotency_key)`)
	res, err := a.db.ExecContext(ctx, query, userID, key, requestHash, now.Format(time.RFC3339Nano))
	if err != nil {
		return openAPISendStatus{}, false, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return openAPISendStatus{}, false, err
	} else if n > 0 {
		return openAPISendStatus{}, false, nil
	}
	var storedHash, sentMessageID, queueID string
	if err := a.db.QueryRowContext(ctx, `SELECT request_hash,sent_message_id,queue_id FROM send_idempotency_keys WHERE user_id=? AND idempotency_key=?`, userID, key).Scan(&storedHash, &sentMessageID, &queueID); err != nil {
		return openAPISendStatus{}, false, err
	}
	if storedHash != requestHash {
		return openAPISendStatus{}, false, errIdempotencyKeyReused
	}
	if sentMessageID == "" {
		return openAPISendStatus{}, false, errIdempotencyKeyInProgress
	}
	var item SendQueueEntry
	if queueID != "" {
		item, err = a.loadOpenAPIQueueForSend(ctx, queueID, sentMessageID, userID)
	}
	if queueID == "" || errors.Is(err, sql.ErrNoRows) {
		// Clearing the queue can remove its row before the idempotency key expires.
		item, err = a.loadLatestSendQueueForMessage(ctx, sentMessageID, userID)
	}
	var status openAPISendStatus
	switch {
	case err == nil:
		status = openAPISendStatusFromQueue(item, sendQueueMailboxAddress(item))
	case errors.Is(err, sql.ErrNoRows):
		msg, err := a.loadOpenAPISentMessageForUser(ctx, sentMessageID, userID)
		if errors.Is(err, sql.ErrNoRows) {
			// The reservation still proves the send was accepted, even if its Sent copy was removed.
			return openAPISendStatus{ID: sentMessageID, MessageID: sentMessageID, Status: sendAuditAccepted}, true, nil
		}
		if err != nil {
			return openAPISendStatus{}, false, err
		}
		status = openAPISendStatusFromMessage(msg, msg.MailboxAddress)
	default:
		return openAPISendStatus{}, false, err
	}
	if err := a.applyDeliveryStatus(ctx, &status); err != nil {
		a.log.Warn("failed to load delivery status for idempotent replay", "message", status.MessageID, "error", err)
	}
	return status, true, nil
}

func (a *App) applyDeliveryStatus(ctx context.Context, status *openAPISendStatus) error {
	items := []openAPISendStatus{*status}
	if err := a.applyDeliveryStatusBatch(ctx, items); err != nil {
		return err
	}
	*status = items[0]
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

type openAPIListCursor struct {
	Sort string `json:"sort"`
	ID   string `json:"id"`
}

// columns is a fixed pair of SQL identifiers supplied by the handler. Keep the
// first page separate so a cursor can seek directly into the sort index.
func openAPIListPage(query, columns, sortValue, cursorID string, limit int) (string, []any) {
	var args []any
	if sortValue != "" {
		query += " WHERE (" + columns + ") > (?,?)"
		args = []any{sortValue, cursorID}
	}
	return query + " ORDER BY " + columns + " LIMIT ?", append(args, limit+1)
}

func encodeOpenAPIListCursor(sortValue, id string) string {
	payload, _ := json.Marshal(openAPIListCursor{Sort: sortValue, ID: id})
	return base64.RawURLEncoding.EncodeToString(payload)
}

func parseOpenAPIListCursor(raw string) (sortValue, id string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return "", "", errors.New("invalid cursor")
	}
	var cursor openAPIListCursor
	if err := json.Unmarshal(data, &cursor); err != nil || cursor.Sort == "" || cursor.ID == "" {
		return "", "", errors.New("invalid cursor")
	}
	return cursor.Sort, cursor.ID, nil
}

func openAPISendStatusFromMessage(msg *MailMessage, mailboxAddress string) openAPISendStatus {
	recipients := append(append([]string{}, msg.To...), msg.CC...)
	recipients = append(recipients, msg.BCC...)
	return openAPISendStatus{
		ID:             msg.ID,
		Status:         sendAuditAccepted,
		MessageID:      msg.ID,
		RFCMessageID:   msg.MessageID,
		MailboxID:      msg.MailboxID,
		MailboxAddress: mailboxAddress,
		Subject:        msg.Subject,
		Recipients:     dedupeEmails(recipients),
		CreatedAt:      msg.ReceivedAt,
	}
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (a *App) respondSendError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNoRecipients), errors.Is(err, errTooManyRecipients), errors.Is(err, errInvalidRecipient), errors.Is(err, errInvalidMIME), errors.Is(err, errAttachmentTooLarge), errors.Is(err, errTooManyAttachments):
		a.respondComposeInputError(w, err)
	case errors.Is(err, errSMTPRateLimited):
		respondError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, errSenderNotAuthorized):
		respondError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, errMailboxQuotaExceeded):
		respondError(w, http.StatusInsufficientStorage, err.Error())
	case errors.Is(err, errMessageTooLarge):
		// 与 webmail 的 /mail/send 一致；500 会让 API 客户端把"附件太大"
		// 当成服务端故障，带着整份附件重试。
		respondError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, errSendQueueInFlight):
		respondError(w, http.StatusConflict, "同一封邮件正在投递中，请稍后重发")
	default:
		a.log.Warn("failed to send message", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to send message")
	}
}

const openAPIQueueSelect = `SELECT sq.id,sq.mailbox_id,COALESCE(mb.address,''),sq.sent_message_id,sq.message_id,COALESCE(m.subject,''),sq.source,sq.mail_from,sq.header_from,sq.recipients_json,sq.status,sq.attempt_count,sq.max_attempts,sq.next_attempt_at,sq.last_error,sq.created_at,sq.updated_at,sq.delivered_at,` + sendQueuePayloadAvailableColumn + `
		FROM send_queue sq JOIN mailboxes mb ON mb.id=sq.mailbox_id LEFT JOIN messages m ON m.id=sq.sent_message_id`

// Status and event readers load their own receipts. Avoid fetching every
// historical rejection for the webmail retry view. Resolve both ID forms
// in one snapshot, giving an owned queue ID priority over a Sent ID match.
const openAPIQueueRead = openAPIQueueSelect + `
 WHERE sq.id=COALESCE(
 (SELECT q.id FROM send_queue q JOIN mailboxes b ON b.id=q.mailbox_id WHERE q.id=? AND b.user_id=?),
 (SELECT q.id FROM send_queue q JOIN mailboxes b ON b.id=q.mailbox_id WHERE q.sent_message_id=? AND b.user_id=?
 ORDER BY q.created_at DESC,q.id DESC LIMIT 1))`

func (a *App) readOpenAPISendQueue(r *http.Request, id string) (SendQueueEntry, error) {
	userID := currentUser(r).ID
	id = strings.TrimSpace(id)
	if id == "" {
		return SendQueueEntry{}, sql.ErrNoRows
	}
	return scanSendQueueEntry(a.db.QueryRowContext(r.Context(), openAPIQueueRead, id, userID, id, userID))
}

// A successful send and its replay must retain the queue state even if
// optional receipts are unavailable. A resubmission can reuse a queue ID
// for a different Sent copy, so match both identifiers.
func (a *App) loadOpenAPIQueueForSend(ctx context.Context, queueID, sentMessageID, userID string) (SendQueueEntry, error) {
	return scanSendQueueEntry(a.db.QueryRowContext(ctx, openAPIQueueSelect+
		" WHERE sq.id=? AND sq.sent_message_id=? AND mb.user_id=?", queueID, sentMessageID, userID))
}

func (a *App) loadLatestSendQueueForMessage(ctx context.Context, sentMessageID, userID string) (SendQueueEntry, error) {
	row := a.db.QueryRowContext(ctx, openAPIQueueSelect+`
		WHERE sq.sent_message_id=? AND mb.user_id=? ORDER BY sq.created_at DESC, sq.id DESC LIMIT 1`, sentMessageID, userID)
	return scanSendQueueEntry(row)
}

func (a *App) loadLatestSendQueueForMailboxMessage(ctx context.Context, sentMessageID, mailboxID string) (SendQueueEntry, error) {
	row := a.db.QueryRowContext(ctx, openAPIQueueSelect+`
		WHERE sq.sent_message_id=? AND sq.mailbox_id=? ORDER BY sq.created_at DESC, sq.id DESC LIMIT 1`, sentMessageID, mailboxID)
	return scanSendQueueEntry(row)
}

// Resolve the primary key first. Keeping the RFC fallback separate lets
// SQLite use the partial (mailbox_id,message_id) index instead of scanning
// the mailbox for an OR across two different keys. Scope both candidates
// before choosing a winner, including when an exact ID is outside Sent.
const openAPISentCandidate = `SELECT m.id FROM mailboxes mb JOIN messages m ON m.mailbox_id=mb.id
 JOIN folders f ON f.id=m.folder_id AND f.mailbox_id=mb.id
 WHERE mb.user_id=? AND LOWER(f.name)='sent' AND `
const openAPISentLookup = `SELECT m.id,m.mailbox_id,mb.address,m.message_id,m.subject,m.to_addrs,m.cc_addrs,m.bcc_addrs,m.received_at
 FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id
 WHERE m.id=COALESCE((` + openAPISentCandidate + `m.id=?),
 (` + openAPISentCandidate + `m.message_id<>'' AND m.message_id=? ORDER BY m.received_at DESC,m.id DESC LIMIT 1))`

func (a *App) loadOpenAPISentMessageForUser(ctx context.Context, id, userID string) (*MailMessage, error) {
	var msg MailMessage
	var to, cc, bcc, received string
	err := a.db.QueryRowContext(ctx, openAPISentLookup, userID, id, userID, id).Scan(&msg.ID, &msg.MailboxID, &msg.MailboxAddress, &msg.MessageID, &msg.Subject, &to, &cc, &bcc, &received)
	if err != nil {
		return nil, err
	}
	msg.Subject = decodeMIMEHeader(msg.Subject)
	msg.To, msg.CC, msg.BCC = jsonDecodeSlice(to), jsonDecodeSlice(cc), jsonDecodeSlice(bcc)
	msg.ReceivedAt = parseTime(received)
	return &msg, nil
}

func parseOpenAPILimit(r *http.Request, defaultLimit, maxLimit int) int {
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit <= 0 {
		return defaultLimit
	}
	if limit > maxLimit {
		return maxLimit
	}
	return limit
}
