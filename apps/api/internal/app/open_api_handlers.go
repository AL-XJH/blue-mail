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
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"
)

func (a *App) handleOpenAPIListDomains(w http.ResponseWriter, r *http.Request) {
	limit := parseOpenAPILimit(r, 50, 100)
	sortValue, cursorID, err := parseOpenAPIListCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		badRequest(w, err)
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,name,status,dkim_selector,dkim_public_key,dns_status,dns_checked_at,created_at FROM domains
		WHERE (?='' OR name>? OR (name=? AND id>?)) ORDER BY name,id LIMIT ?`, sortValue, sortValue, sortValue, cursorID, limit+1)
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
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next = encodeOpenAPIListCursor(last.Name, last.ID)
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
}

func (a *App) handleOpenAPICreateDomain(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	id, err := a.createDomainTx(r.Context(), nil, req.Name)
	if err != nil {
		a.respondOpenAPICreateDomainError(w, err)
		return
	}
	domain, err := a.domainByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load domain")
		return
	}
	respondJSON(w, http.StatusCreated, domain)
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

func (a *App) handleOpenAPIUpdateDomain(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Status string `json:"status"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	status := strings.TrimSpace(req.Status)
	if status != "active" && status != "disabled" {
		badRequest(w, errors.New("invalid status"))
		return
	}
	id := chi.URLParam(r, "id")
	if status != "active" {
		if err := a.collectionTargetInUse(r.Context(), "domain", id); err != nil {
			respondCollectionGuardError(w, err)
			return
		}
	}
	res, err := a.db.ExecContext(r.Context(), `UPDATE domains SET status=?, updated_at=? WHERE id=?`, status, a.now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update domain")
		return
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		respondError(w, http.StatusNotFound, "domain not found")
		return
	}
	domain, err := a.domainByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load domain")
		return
	}
	respondJSON(w, http.StatusOK, domain)
}

func (a *App) handleOpenAPIDeleteDomain(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := a.collectionTargetInUse(r.Context(), "domain", id); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete domain")
		return
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM mailboxes WHERE domain_id=?`, id).Scan(&count); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to check domain")
		return
	}
	if count > 0 {
		badRequest(w, errors.New("domain still has mailboxes"))
		return
	}
	res, err := tx.ExecContext(r.Context(), `DELETE FROM domains WHERE id=?`, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete domain")
		return
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		respondError(w, http.StatusNotFound, "domain not found")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete domain")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleOpenAPIListMailboxes(w http.ResponseWriter, r *http.Request) {
	limit := parseOpenAPILimit(r, 50, 100)
	sortValue, cursorID, err := parseOpenAPIListCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		badRequest(w, err)
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT mb.id,mb.user_id,u.email,mb.domain_id,mb.local_part,mb.address,mb.display_name,mb.quota_mb,mb.status,mb.created_at
		FROM mailboxes mb JOIN users u ON u.id=mb.user_id
		WHERE (?='' OR mb.address>? OR (mb.address=? AND mb.id>?)) ORDER BY mb.address,mb.id LIMIT ?`, sortValue, sortValue, sortValue, cursorID, limit+1)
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
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next = encodeOpenAPIListCursor(last.Address, last.ID)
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
	if strings.TrimSpace(req.UserID) != "" && !a.canAdministerTarget(r, strings.TrimSpace(req.UserID)) {
		respondError(w, http.StatusForbidden, "cannot manage an account with permissions you do not hold")
		return
	}
	if strings.TrimSpace(req.UserID) == "" {
		// resolveMailboxOwnerTx falls back to the mailbox address when ownerEmail is
		// empty, so the checks must use that same effective address. Otherwise an
		// API caller can omit ownerEmail and bind an existing super-admin address
		// (or create a login) without the admin.users.create boundary.
		ownerEmail := normalizeEmail(req.OwnerEmail)
		if ownerEmail == "" {
			ownerEmail = normalizeEmail(address)
		}
		if ownerEmail != "" {
			var existingID string
			err := a.db.QueryRowContext(r.Context(), `SELECT id FROM users WHERE email=? AND disabled=0`, ownerEmail).Scan(&existingID)
			switch {
			case err == nil:
				if !a.canAdministerTarget(r, existingID) {
					respondError(w, http.StatusForbidden, "cannot manage an account with permissions you do not hold")
					return
				}
			case errors.Is(err, sql.ErrNoRows):
				if !userHasPermission(currentUser(r), PermissionUsersCreate) {
					respondError(w, http.StatusForbidden, "admin.users.create permission required to create a new owner")
					return
				}
			default:
				// 查询失败不能当成「账号不存在」：那样会既跳过 admin.users.create
				// 门禁又不做 dominance 检查。
				respondError(w, http.StatusInternalServerError, "failed to resolve mailbox owner")
				return
			}
		}
	}
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to hash password")
		return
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
	userID, err := a.resolveMailboxOwnerTx(r.Context(), tx, req.UserID, req.OwnerEmail, address, displayName, string(passwordHash))
	if err != nil {
		respondMailboxOwnerError(w, err)
		return
	}
	// 已存在的 owner 必须沿用其登录口令哈希；调用方传的 password 只能用于
	// 新建用户，不能用来给别人的邮箱设置一个已知口令。
	// 注意：这里已经在 tx 里，必须用 tx 查；a.db 只有一条连接，会自己等自己。
	var ownerPasswordHash string
	if err := tx.QueryRowContext(r.Context(), `SELECT password_hash FROM users WHERE id=?`, userID).Scan(&ownerPasswordHash); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load owner password")
		return
	}
	passwordHash = []byte(ownerPasswordHash)
	// Same rationale as the admin panel: an API caller with mailbox-write scope is
	// trusted to exceed a user's quota, but the creation is still counted.
	mailboxID, err := a.createMailboxWithPasswordHashTx(r.Context(), tx, userID, req.DomainID, localPart, displayName, string(passwordHash), quotaMB, "active", nil)
	if err != nil {
		a.respondOpenAPICreateMailboxError(w, err)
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

func (a *App) respondOpenAPICreateDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errInvalidDomain):
		badRequest(w, err)
	case isUniqueViolation(err):
		respondError(w, http.StatusConflict, "domain already exists")
	default:
		a.log.Warn("failed to create domain", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create domain")
	}
}

func (a *App) respondOpenAPICreateMailboxError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errInvalidMailboxLocalPart),
		errors.Is(err, errReservedMailboxLocalPart),
		errors.Is(err, errInactiveDomain):
		badRequest(w, err)
	case errors.Is(err, errMailboxAddressIsLogin),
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
	id := chi.URLParam(r, "id")
	// #15：请求体必须在拿全局锁之前读完，慢速上传不能占住 collectionMu。
	var req struct {
		DisplayName string `json:"displayName"`
		QuotaMB     *int   `json:"quotaMb"`
		Status      string `json:"status"`
		UserID      string `json:"userId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	a.collectionMu.Lock()
	collectionLocked := true
	defer func() {
		if collectionLocked {
			a.collectionMu.Unlock()
		}
	}()
	current, err := a.mailboxByID(r.Context(), id)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to load mailbox for update", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to load mailbox")
			return
		}
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = current.DisplayName
	}
	if err := validateDisplayText(displayName, 80, false); err != nil {
		badRequest(w, fmt.Errorf("displayName: %w", err))
		return
	}
	// 省略 = 保留原值；显式 0 = 不限（与 Dovecot 0M / 配额校验同一口径）。
	quotaMB := current.QuotaMB
	if req.QuotaMB != nil {
		if *req.QuotaMB < 0 {
			badRequest(w, errors.New("quotaMb must not be negative"))
			return
		}
		quotaMB = *req.QuotaMB
	}
	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = current.Status
	}
	if status != "active" && status != "disabled" {
		badRequest(w, errors.New("invalid status"))
		return
	}
	userID := strings.TrimSpace(req.UserID)
	if userID == "" {
		userID = current.UserID
	}
	// #16：只有换主人时才要求新主人启用；原主人停用时仍需能改名/配额/停用邮箱（与管理端一致）。
	if userID != current.UserID {
		if err := a.ensureActiveUserExists(r.Context(), userID); err != nil {
			respondMailboxOwnerError(w, err)
			return
		}
	}
	if !a.adminTargetGuard(w, r, current.UserID) {
		return
	}
	if userID != current.UserID && !a.canAdministerTarget(r, userID) {
		respondError(w, http.StatusForbidden, "cannot manage an account with permissions you do not hold")
		return
	}
	if status != "active" || userID != current.UserID {
		if err := a.collectionTargetInUse(r.Context(), "mailbox", id); err != nil {
			respondCollectionGuardError(w, err)
			return
		}
	}
	stamp := a.now().UTC().Format(time.RFC3339Nano)
	ownerChanged := userID != current.UserID
	if ownerChanged && !a.mailboxReassignAllowed(r, current.UserID, userID) {
		respondError(w, http.StatusForbidden, "cannot reassign this mailbox")
		return
	}
	query := `UPDATE mailboxes SET user_id=?,display_name=?,quota_mb=?,status=?,updated_at=? WHERE id=?`
	args := []any{userID, displayName, quotaMB, status, stamp, id}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox")
		return
	}
	defer tx.Rollback()
	// 乐观并发：user_id/display_name/quota_mb/status 全字段写，读与写之间若
	// 另一个管理员改过这一行，直接覆盖会把对方刚改的配额/状态/归属一起退回。
	// 用 updated_at 做 CAS，冲突时让客户端重新读取再提交。
	var expectedUpdatedAt string
	if err := tx.QueryRowContext(r.Context(), `SELECT updated_at FROM mailboxes WHERE id=?`, id).Scan(&expectedUpdatedAt); err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	if ownerChanged {
		// 换主必须同时换掉邮箱口令：password_hash 是 SMTP/IMAP 认证用的。
		// 用新主人的登录口令，新旧主人都不会落在「邮箱存在但谁也认证不了」的状态。
		var ownerHash string
		if err := tx.QueryRowContext(r.Context(), `SELECT password_hash FROM users WHERE id=?`, userID).Scan(&ownerHash); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load mailbox owner")
			return
		}
		query = `UPDATE mailboxes SET user_id=?,display_name=?,quota_mb=?,status=?,password_hash=?,updated_at=? WHERE id=?`
		args = []any{userID, displayName, quotaMB, status, ownerHash, stamp, id}
	}
	query = strings.Replace(query, " WHERE id=?", " WHERE id=? AND updated_at=?", 1)
	args = append(args, expectedUpdatedAt)
	res, err := tx.ExecContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox")
		return
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		// 行还在但 updated_at 变了（或在此之间被删）。前者是可重试冲突，
		// 后者是 404，用一次查询区分。
		var stillThere int
		if err := tx.QueryRowContext(r.Context(), `SELECT COUNT(1) FROM mailboxes WHERE id=?`, id).Scan(&stillThere); err != nil || stillThere == 0 {
			respondError(w, http.StatusNotFound, "mailbox not found")
			return
		}
		respondError(w, http.StatusConflict, "mailbox was modified by another request; reload and retry")
		return
	}
	var detached detachedMailboxFiles
	if ownerChanged {
		detached, err = a.detachMailboxOwnerArtifactsTx(r.Context(), tx, id, stamp)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to detach mailbox owner artifacts")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox")
		return
	}
	mailbox, err := a.mailboxByID(r.Context(), id)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to load mailbox after update", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to load mailbox")
			return
		}
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	a.collectionMu.Unlock()
	collectionLocked = false
	a.removeDetachedMailboxFiles(detached)
	respondJSON(w, http.StatusOK, mailbox)
}

func (a *App) handleOpenAPIDeleteMailbox(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := a.collectionTargetInUse(r.Context(), "mailbox", id); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	a.collectionMu.Lock()
	collectionLocked := true
	defer func() {
		if collectionLocked {
			a.collectionMu.Unlock()
		}
	}()
	var owner string
	if err := a.db.QueryRowContext(r.Context(), `SELECT user_id FROM mailboxes WHERE id=?`, id).Scan(&owner); err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	// 删除别人的邮箱也要过 dominance：否则有 admin.mailboxes.delete 的客服
	// 可以删掉超管邮箱，再用 create 建回来改成自己的口令。
	if !a.adminTargetGuard(w, r, owner) {
		return
	}
	current := currentUser(r)
	if current != nil && owner == current.ID {
		var count int
		if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM mailboxes WHERE user_id=?`, owner).Scan(&count); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to check mailbox")
			return
		}
		if count <= 1 {
			badRequest(w, errors.New("cannot delete your last mailbox"))
			return
		}
	}
	if err := a.collectionTargetInUse(r.Context(), "mailbox", id); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	removeFiles, err := a.deleteMailboxRecord(r.Context(), id, owner)
	if err != nil {
		if errors.Is(err, errMailboxOwnerChanged) {
			respondError(w, http.StatusConflict, "mailbox was re-assigned by another request; reload and retry")
			return
		}
		if errors.Is(err, errNotFound) {
			respondError(w, http.StatusNotFound, "mailbox not found")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to delete mailbox")
		return
	}
	a.collectionMu.Unlock()
	collectionLocked = false
	removeFiles()
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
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
	var userID string
	if err := a.db.QueryRowContext(r.Context(), `SELECT user_id FROM mailboxes WHERE id=?`, chi.URLParam(r, "id")).Scan(&userID); err != nil {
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
	if _, err := tx.ExecContext(r.Context(), `UPDATE users SET password_hash=?,updated_at=? WHERE id=?`, string(hash), now, userID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reset password")
		return
	}
	res, err := tx.ExecContext(r.Context(), `UPDATE mailboxes SET password_hash=?,updated_at=? WHERE user_id=?`, string(hash), now, userID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reset mailbox passwords")
		return
	}
	// Same containment as the admin UI reset: this endpoint resets somebody else's
	// password, so their sessions and API tokens go with it.
	if err := a.containUserAfterAdminResetTx(r.Context(), tx, userID, now); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke sessions")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save password")
		return
	}
	affected, _ := res.RowsAffected()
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
		respondError(w, http.StatusNotFound, "mailbox not found")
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
			_, _ = a.db.ExecContext(r.Context(), `DELETE FROM send_idempotency_keys WHERE user_id=? AND idempotency_key=? AND sent_message_id=''`, currentUser(r).ID, idempotencyKey)
		}
		a.respondSendError(w, err)
		return
	}
	status := openAPISendStatusFromMessage(msg, mb.Address)
	if msg.SendQueueID != "" {
		if item, err := a.loadSendQueueEntryForUser(r.Context(), msg.SendQueueID, mb.UserID); err == nil {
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
		"user", userID, "idempotency_key", key, "message", messageID, "queue", queueID, "error", err)
}

func (a *App) handleOpenAPISendStatus(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	item, err := a.loadSendQueueEntryForUser(r.Context(), id, user.ID)
	if err != nil {
		item, err = a.loadSendQueueEntryForSentMessage(r.Context(), id, user.ID)
	}
	if err == nil {
		mailboxAddress := ""
		if mb, mbErr := a.mailboxByID(r.Context(), item.MailboxID); mbErr == nil {
			mailboxAddress = mb.Address
		}
		status := openAPISendStatusFromQueue(item, mailboxAddress)
		if err := a.applyDeliveryStatus(r.Context(), &status); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load delivery status")
			return
		}
		respondJSON(w, http.StatusOK, status)
		return
	}
	msg, err := a.loadOpenAPISentMessageForUser(r.Context(), id, user.ID)
	if err != nil {
		respondError(w, http.StatusNotFound, "send item not found")
		return
	}
	mailboxAddress := ""
	if mb, mbErr := a.mailboxByID(r.Context(), msg.MailboxID); mbErr == nil {
		mailboxAddress = mb.Address
	}
	// 决策5：纯本站收件人没有队列行，状态取自 local 投递回执。
	status := openAPISendStatusFromMessage(msg, mailboxAddress)
	if err := a.applyDeliveryStatus(r.Context(), &status); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load delivery status")
		return
	}
	respondJSON(w, http.StatusOK, status)
}

func (a *App) handleOpenAPIMailboxMessages(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mailboxID := strings.TrimSpace(chi.URLParam(r, "id"))
	if _, err := a.mailboxForUserByID(r.Context(), user.ID, mailboxID); err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	limit := parseOpenAPILimit(r, 30, 100)
	cursorReceivedAt, cursorID, offset, err := parseMessageListCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		badRequest(w, err)
		return
	}
	folder := strings.TrimSpace(r.URL.Query().Get("folder"))
	if folder == "" {
		folder = "Inbox"
	}
	where := "m.mailbox_id=?"
	args := []any{mailboxID}
	if folder != "" && !strings.EqualFold(folder, "all") {
		where += " AND lower(f.name)=lower(?)"
		args = append(args, folder)
	}
	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		if err := validateMessageSearchQuery(q); err != nil {
			badRequest(w, err)
			return
		}
		if a.canUseMessageFTS(q) {
			// 同 webmail：FTS 结果与附件名 UNION 成一个 IN 子查询，避免 OR 让
			// SQLite 放弃 FTS 索引驱动。
			where += " AND m.id IN (SELECT id FROM messages WHERE rowid IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?) UNION SELECT sa.message_id FROM attachments sa WHERE LOWER(sa.filename) LIKE LOWER(?) ESCAPE '\\')"
			args = append(args, messageFTSLiteralQuery(q, openAPISearchColumns), "%"+escapeLike(q)+"%")
		} else {
			where += ` AND (LOWER(m.subject) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.from_addr) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.from_name) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.to_addrs) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.cc_addrs) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.bcc_addrs) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.recipient_addr) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.snippet) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.body_text) LIKE LOWER(?) ESCAPE '\' OR EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND LOWER(sa.filename) LIKE LOWER(?) ESCAPE '\'))`
			like := "%" + escapeLike(q) + "%"
			args = append(args, like, like, like, like, like, like, like, like, like, like)
		}
	}
	if cursorReceivedAt != "" {
		where += " AND (m.received_at,m.id) < (?,?)"
		args = append(args, cursorReceivedAt, cursorID)
	}
	args = append(args, limit+1)
	query := `SELECT m.id,m.mailbox_id,m.folder_id,f.name,m.message_uid,m.imap_uid,m.imap_modseq,m.message_id,COALESCE(m.thread_id,''),m.subject,m.from_addr,COALESCE(m.from_name,''),m.to_addrs,m.cc_addrs,m.bcc_addrs,m.sent_at,m.received_at,m.snippet,m.is_read,m.is_starred,m.has_attachments,m.size_bytes,substr(COALESCE(m.body_text,''),1,8000),` + localThreadCountSQL + `
		FROM messages m JOIN folders f ON f.id=m.folder_id
		WHERE ` + where + `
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
	for rows.Next() {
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
	nextCursor := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		nextCursor = encodeMessageListCursor(last.ReceivedAt, last.ID)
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
	var item Mailbox
	var created string
	err := row.Scan(&item.ID, &item.UserID, &item.UserEmail, &item.DomainID, &item.LocalPart, &item.Address, &item.DisplayName, &item.QuotaMB, &item.Status, &created)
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
	_, _ = a.db.ExecContext(ctx, `DELETE FROM send_idempotency_keys WHERE created_at<?`, a.now().UTC().Add(-24*time.Hour).Format(time.RFC3339Nano))
	query := insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO send_idempotency_keys(user_id,idempotency_key,request_hash,created_at) VALUES(?,?,?,?)`, `(user_id,idempotency_key)`)
	res, err := a.db.ExecContext(ctx, query, userID, key, requestHash, a.now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return openAPISendStatus{}, false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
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
	if queueID == "" {
		// 本地投递或发送时队列查询失败可能没有存量 queue_id；与首次响应一样，
		// 优先按消息 id 找回队列和收件状态，避免重放返回另一套状态契约。
		item, err := a.loadLatestSendQueueForMessage(ctx, sentMessageID, userID)
		if err == nil {
			status := openAPISendStatusFromQueue(item, sendQueueMailboxAddress(item))
			if err := a.applyDeliveryStatus(ctx, &status); err != nil {
				a.log.Warn("failed to load delivery status for idempotent replay", "message", status.MessageID, "error", err)
			}
			return status, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to load send queue for idempotent replay", "message", sentMessageID, "error", err)
		}
		status := openAPISendStatus{ID: sentMessageID, MessageID: sentMessageID, Status: sendAuditAccepted}
		msg, msgErr := a.loadOpenAPISentMessageForUser(ctx, sentMessageID, userID)
		if msgErr == nil {
			mailboxAddress := ""
			if mb, mbErr := a.mailboxByID(ctx, msg.MailboxID); mbErr == nil {
				mailboxAddress = mb.Address
			}
			status = openAPISendStatusFromMessage(msg, mailboxAddress)
			if err := a.applyDeliveryStatus(ctx, &status); err != nil {
				a.log.Warn("failed to load delivery status for idempotent replay", "message", status.MessageID, "error", err)
			}
		} else if !errors.Is(msgErr, sql.ErrNoRows) {
			a.log.Warn("failed to load sent message for idempotent replay", "message", sentMessageID, "error", msgErr)
		}
		return status, true, nil
	}
	item, err := a.loadSendQueueEntryForUser(ctx, queueID, userID)
	if err != nil {
		return openAPISendStatus{}, false, err
	}
	status := openAPISendStatusFromQueue(item, sendQueueMailboxAddress(item))
	if err := a.applyDeliveryStatus(ctx, &status); err != nil {
		a.log.Warn("failed to load delivery status for idempotent replay", "message", status.MessageID, "error", err)
	}
	return status, true, nil
}

func (a *App) applyDeliveryStatus(ctx context.Context, status *openAPISendStatus) error {
	// 规则转发/转发验证入队的行没有本地 Sent 副本，sent_message_id 是空串。
	// 这类行按 queue_id 查回执；两个标识都为空时才不查，否则空串会把库里
	// 所有同类行的收件地址和拒收原因一起混进这条状态（跨账号泄漏）。
	sentMessageID := strings.TrimSpace(status.MessageID)
	queueID := strings.TrimSpace(status.QueueID)
	if sentMessageID == "" && queueID == "" {
		return nil
	}
	query := `SELECT recipient,status,reason,provider,occurred_at FROM delivery_events
		WHERE sent_message_id=? ORDER BY occurred_at DESC,id DESC`
	arg := sentMessageID
	if sentMessageID == "" {
		query = `SELECT recipient,status,reason,provider,occurred_at FROM delivery_events
			WHERE queue_id=? ORDER BY occurred_at DESC,id DESC`
		arg = queueID
	}
	rows, err := a.db.QueryContext(ctx, query, arg)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := map[string]bool{}
	counts := map[string]int{}
	localCounts := map[string]int{}
	nonLocal := 0
	statuses := make([]openAPIRecipientStatus, 0, len(status.Recipients))
	for rows.Next() {
		var item openAPIRecipientStatus
		var occurredAt string
		if err := rows.Scan(&item.Recipient, &item.Status, &item.Reason, &item.Provider, &occurredAt); err != nil {
			return err
		}
		if seen[item.Recipient] {
			continue
		}
		seen[item.Recipient] = true
		item.OccurredAt = parseTime(occurredAt)
		statuses = append(statuses, item)
		if item.Provider == "local" {
			localCounts[item.Status]++
		} else {
			counts[item.Status]++
			nonLocal++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	status.RecipientStatuses = append(status.RecipientStatuses, statuses...)
	// 决策5：local 与 smtp 任一部分终态失败，整封标记 failed。
	if counts["failed"] > 0 || localCounts["failed"] > 0 || (status.Status == sendQueueStatusFailed && status.MaxAttempts > 0 && status.AttemptCount >= status.MaxAttempts) {
		status.Status = sendQueueStatusFailed
		return nil
	}
	// 决策5：local 回执不代表 SMTP 部分；有队列行时由 smtp/webhook 回执决定整体状态。
	if nonLocal == 0 {
		if status.QueueID == "" && localCounts["delivered"] > 0 {
			status.Status = "delivered"
		}
		return nil
	}
	if nonLocal < len(status.Recipients) || len(counts) > 1 {
		status.Status = "partial"
		return nil
	}
	for _, value := range []string{"complained", "bounced", "rejected", "deferred", "delivered"} {
		if counts[value] > 0 {
			status.Status = value
			return nil
		}
	}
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

func (a *App) resolveMailboxOwnerTx(ctx context.Context, tx *sql.Tx, userID, ownerEmail, address, displayName, passwordHash string) (string, error) {
	userID = strings.TrimSpace(userID)
	if userID != "" {
		var disabled int
		if err := tx.QueryRowContext(ctx, `SELECT disabled FROM users WHERE id=?`, userID).Scan(&disabled); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", errNotFound
			}
			return "", err
		}
		if intBool(disabled) {
			return "", errMailboxOwnerDisabled
		}
		return userID, nil
	}
	email := normalizeEmail(ownerEmail)
	if email == "" {
		email = address
	}
	if !strings.Contains(email, "@") {
		return "", errMailboxOwnerEmailInvalid
	}
	// #52：停用用户仍占着 users.email UNIQUE，不能落到 INSERT 撞约束返回 500。
	var existing string
	var existingDisabled int
	err := tx.QueryRowContext(ctx, `SELECT id,disabled FROM users WHERE email=?`, email).Scan(&existing, &existingDisabled)
	if err == nil {
		if intBool(existingDisabled) {
			return "", errMailboxOwnerDisabled
		}
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	userID = newID("usr")
	now := a.now().UTC().Format(time.RFC3339Nano)
	if displayName == "" {
		displayName = email
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO users(id,email,display_name,role,password_hash,disabled,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, userID, email, displayName, "user", passwordHash, 0, now, now)
	return userID, err
}

func (a *App) ensureActiveUserExists(ctx context.Context, userID string) error {
	var disabled int
	if err := a.db.QueryRowContext(ctx, `SELECT disabled FROM users WHERE id=?`, userID).Scan(&disabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errNotFound
		}
		return err
	}
	if intBool(disabled) {
		return errMailboxOwnerDisabled
	}
	return nil
}

var (
	errMailboxOwnerDisabled     = errors.New("owner user is disabled")
	errMailboxOwnerEmailInvalid = errors.New("invalid owner email")
)

func respondMailboxOwnerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		respondError(w, http.StatusNotFound, "owner user not found")
	case errors.Is(err, errMailboxOwnerDisabled), errors.Is(err, errMailboxOwnerEmailInvalid):
		badRequest(w, err)
	case err != nil:
		// 数据库故障等内部错误不能按 400 返回 err.Error()，否则
		// UNIQUE constraint failed 一类库内文案会泄漏给调用方，也会被误当成输入错误。
		respondError(w, http.StatusInternalServerError, "failed to resolve mailbox owner")
	}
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

func (a *App) loadLatestSendQueueForMessage(ctx context.Context, sentMessageID, userID string) (SendQueueEntry, error) {
	row := a.db.QueryRowContext(ctx, `SELECT sq.id,sq.mailbox_id,COALESCE(mb.address,''),sq.sent_message_id,sq.message_id,COALESCE(m.subject,''),sq.source,sq.mail_from,sq.header_from,sq.recipients_json,sq.status,sq.attempt_count,sq.max_attempts,sq.next_attempt_at,sq.last_error,sq.created_at,sq.updated_at,sq.delivered_at,`+sendQueuePayloadAvailableColumn+`
		FROM send_queue sq JOIN mailboxes mb ON mb.id=sq.mailbox_id LEFT JOIN messages m ON m.id=sq.sent_message_id
		WHERE sq.sent_message_id=? AND mb.user_id=? ORDER BY sq.created_at DESC, sq.id DESC LIMIT 1`, sentMessageID, userID)
	return scanSendQueueEntry(row)
}

func (a *App) loadLatestSendQueueForMailboxMessage(ctx context.Context, sentMessageID, mailboxID string) (SendQueueEntry, error) {
	row := a.db.QueryRowContext(ctx, `SELECT sq.id,sq.mailbox_id,COALESCE(mb.address,''),sq.sent_message_id,sq.message_id,COALESCE(m.subject,''),sq.source,sq.mail_from,sq.header_from,sq.recipients_json,sq.status,sq.attempt_count,sq.max_attempts,sq.next_attempt_at,sq.last_error,sq.created_at,sq.updated_at,sq.delivered_at,`+sendQueuePayloadAvailableColumn+`
		FROM send_queue sq JOIN mailboxes mb ON mb.id=sq.mailbox_id LEFT JOIN messages m ON m.id=sq.sent_message_id
		WHERE sq.sent_message_id=? AND sq.mailbox_id=? ORDER BY sq.created_at DESC, sq.id DESC LIMIT 1`, sentMessageID, mailboxID)
	return scanSendQueueEntry(row)
}

func (a *App) loadSendQueueEntryForSentMessage(ctx context.Context, sentMessageID, userID string) (SendQueueEntry, error) {
	return a.loadLatestSendQueueForMessage(ctx, sentMessageID, userID)
}

func (a *App) loadOpenAPISentMessageForUser(ctx context.Context, id, userID string) (*MailMessage, error) {
	var messageID string
	err := a.db.QueryRowContext(ctx, `SELECT m.id
		FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id JOIN folders f ON f.id=m.folder_id
		WHERE (m.id=? OR m.message_id=?) AND mb.user_id=? AND lower(f.name)='sent'
		ORDER BY m.received_at DESC LIMIT 1`, id, id, userID).Scan(&messageID)
	if err != nil {
		return nil, err
	}
	return a.messageByID(ctx, messageID, false)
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
