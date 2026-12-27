package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

type mailboxReadAccess struct {
	Mailbox          *Mailbox
	Owner            bool
	ShareID          string
	Scope            string
	IncludeStarred   bool
	AllowAttachments bool

	// One access object per request. Load the custom scope only if the
	// caller needs labels, even when many messages repeat the same labels.
	shareVersion  int64
	labelsOnce    sync.Once
	allowedLabels map[string]bool
}

const mailboxShareSelect = `SELECT ms.id,ms.mailbox_id,mb.address,ms.owner_user_id,own.email,own.display_name,
	ms.shared_with_user_id,recipient.email,recipient.display_name,ms.scope,ms.include_starred,ms.allow_attachments,
	ms.version,ms.expires_at,ms.last_accessed_at,ms.revoked_at,ms.left_at,ms.created_at
	FROM mailbox_shares ms
	JOIN mailboxes mb ON mb.id=ms.mailbox_id
	JOIN users own ON own.id=ms.owner_user_id
	JOIN users recipient ON recipient.id=ms.shared_with_user_id`

type mailboxShareRequest struct {
	Scope            string   `json:"scope"`
	FolderIDs        []string `json:"folderIds"`
	LabelIDs         []string `json:"labelIds"`
	IncludeStarred   bool     `json:"includeStarred"`
	AllowAttachments *bool    `json:"allowAttachments"`
	ExpiresInDays    *int     `json:"expiresInDays"`
	ExpiresAt        *string  `json:"expiresAt"`
	Version          int      `json:"version"`
}

func (a *App) handleSearchShareUsers(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(query)) < 2 {
		respondJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	like := "%" + escapeLike(strings.ToLower(query)) + "%"
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,email,display_name,role FROM users
		WHERE id<>? AND disabled=0 AND (lower(email) LIKE ? ESCAPE '\' OR lower(display_name) LIKE ? ESCAPE '\')
		ORDER BY display_name,email LIMIT 10`, user.ID, like, like)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to search users")
		return
	}
	type shareUser struct {
		ID          string `json:"id"`
		Email       string `json:"email"`
		DisplayName string `json:"displayName"`
		Role        string `json:"-"`
	}
	candidates := []shareUser{}
	for rows.Next() {
		var item shareUser
		if err := rows.Scan(&item.ID, &item.Email, &item.DisplayName, &item.Role); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to scan users")
			return
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to scan users")
		return
	}
	if err := rows.Close(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to close user search")
		return
	}
	roles := make(map[string]string, len(candidates))
	for _, item := range candidates {
		roles[item.ID] = item.Role
	}
	allowed, err := a.shareUsersWithMailReadAccess(r.Context(), roles)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to check user permissions")
		return
	}
	items := []shareUser{}
	for _, item := range candidates {
		if allowed[item.ID] {
			items = append(items, item)
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// shareUsersWithMailReadAccess 批量判断候选用户是否拥有访问及读取邮件的权限，
// 避免共享用户搜索为每个候选重复加载完整授权信息。
func (a *App) shareUsersWithMailReadAccess(ctx context.Context, roles map[string]string) (map[string]bool, error) {
	allowed := make(map[string]bool, len(roles))
	ids := make([]string, 0, len(roles))
	for id, role := range roles {
		if role == "admin" {
			allowed[id] = true
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return allowed, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := a.db.QueryContext(ctx, `SELECT upg.user_id,pg.id,pg.permissions_json
		FROM user_permission_groups upg JOIN permission_groups pg ON pg.id=upg.group_id
		WHERE upg.user_id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	permissions := make(map[string]map[string]bool, len(ids))
	hasAssignableGroup := make(map[string]bool, len(ids))
	for rows.Next() {
		var userID, groupID, raw string
		if err := rows.Scan(&userID, &groupID, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		if !isAssignablePermissionGroupID(groupID) {
			continue
		}
		hasAssignableGroup[userID] = true
		if permissions[userID] == nil {
			permissions[userID] = map[string]bool{}
		}
		for _, permission := range decodeStoredPermissions(raw) {
			permissions[userID][permission] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var regularRaw string
	regularErr := a.db.QueryRowContext(ctx, `SELECT permissions_json FROM permission_groups WHERE id=?`, PermissionGroupRegular).Scan(&regularRaw)
	if regularErr != nil && !errors.Is(regularErr, sql.ErrNoRows) {
		return nil, regularErr
	}
	regularPermissions := decodeStoredPermissions(regularRaw)
	for _, id := range ids {
		if hasAssignableGroup[id] {
			continue
		}
		if permissions[id] == nil {
			permissions[id] = map[string]bool{}
		}
		for _, permission := range regularPermissions {
			permissions[id][permission] = true
		}
	}
	for _, id := range ids {
		if permissions[id][PermissionMailAccess] && permissions[id][PermissionMailRead] {
			allowed[id] = true
		}
	}
	return allowed, nil
}

func (a *App) handleListMailboxShares(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mailboxID := strings.TrimSpace(r.URL.Query().Get("mailboxId"))
	args := []any{user.ID}
	where := `ms.owner_user_id=? AND ms.owner_user_id=mb.user_id`
	if mailboxID != "" {
		if _, err := a.mailboxForCurrentUserWithID(r, mailboxID); err != nil {
			respondError(w, http.StatusNotFound, "mailbox not found")
			return
		}
		where += ` AND ms.mailbox_id=?`
		args = append(args, mailboxID)
	}
	a.respondMailboxShareList(w, r, where, args...)
}

func (a *App) handleListReceivedMailboxShares(w http.ResponseWriter, r *http.Request) {
	a.respondMailboxShareList(w, r, `ms.shared_with_user_id=? AND ms.owner_user_id=mb.user_id`, currentUser(r).ID)
}

func (a *App) respondMailboxShareList(w http.ResponseWriter, r *http.Request, where string, args ...any) {
	rows, err := a.db.QueryContext(r.Context(), mailboxShareSelect+` WHERE `+where+` ORDER BY ms.created_at DESC`, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox shares")
		return
	}
	items := []MailboxShare{}
	for rows.Next() {
		item, err := scanMailboxShare(rows)
		if err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to scan mailbox shares")
			return
		}
		items = append(items, *item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to scan mailbox shares")
		return
	}
	if err := rows.Close(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to close mailbox shares")
		return
	}
	refs := make([]*MailboxShare, len(items))
	for i := range items {
		items[i].Status = mailboxShareStatus(&items[i], a.now().UTC())
		refs[i] = &items[i]
	}
	if err := a.loadMailboxShareScopes(r.Context(), refs); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox share scope")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// Serialize grants with ownership transfers. Lock the mailbox before any
// share rows, in the same order as detachMailboxOwnerArtifactsTx.
func (a *App) lockShareMailboxTx(w http.ResponseWriter, r *http.Request, tx *sql.Tx, mailboxID string) bool {
	query := "SELECT 1 FROM mailboxes m WHERE m.id=? AND m.user_id=? AND m.status='active' AND EXISTS (SELECT 1 FROM domains d WHERE d.id=m.domain_id AND d.status='active')"
	switch a.config().DBDriver {
	case databaseDriverPostgres, databaseDriverMySQL:
		query += " FOR UPDATE"
	}
	var found int
	err := tx.QueryRowContext(r.Context(), query, mailboxID, currentUser(r).ID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return false
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to verify mailbox ownership")
		return false
	}
	return true
}

func (a *App) handleCreateMailboxShare(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MailboxID        string `json:"mailboxId"`
		SharedWithUserID string `json:"sharedWithUserId"`
		mailboxShareRequest
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, strings.TrimSpace(req.MailboxID))
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	target, err := a.userByID(r.Context(), strings.TrimSpace(req.SharedWithUserID))
	if err != nil || target.Disabled || target.ID == currentUser(r).ID || !userHasPermission(target, PermissionMailAccess) || !userHasPermission(target, PermissionMailRead) {
		badRequest(w, errors.New("请选择可使用邮件功能的站内用户"))
		return
	}
	folderIDs, labelIDs, err := a.validateMailboxShareScope(r.Context(), mb.ID, &req.mailboxShareRequest)
	if err != nil {
		badRequest(w, err)
		return
	}
	now := a.now().UTC()
	expiresAt, err := shareExpiration(now, req.ExpiresInDays, req.ExpiresAt)
	if err != nil {
		badRequest(w, err)
		return
	}
	allowAttachments := true
	if req.AllowAttachments != nil {
		allowAttachments = *req.AllowAttachments
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create mailbox share")
		return
	}
	defer tx.Rollback()
	if !a.lockShareMailboxTx(w, r, tx, mb.ID) {
		return
	}
	stamp := queueTimestamp(now)
	id := newID("shr")
	var existingID string
	var revokedAt, leftAt sql.NullString
	err = tx.QueryRowContext(r.Context(), `SELECT id,revoked_at,left_at FROM mailbox_shares WHERE mailbox_id=? AND shared_with_user_id=?`, mb.ID, target.ID).Scan(&existingID, &revokedAt, &leftAt)
	if err == nil {
		if !revokedAt.Valid && !leftAt.Valid {
			respondError(w, http.StatusConflict, "该邮箱已共享给此用户")
			return
		}
		id = existingID
		// 邮箱换过主人时，旧共享行还留着前一个 owner_user_id；不更新它的话
		// 新主人重新共享会写出一条「归属旧主人」的死行：自己读不到、对方也读不到，
		// 唯一约束还不允许再建一条。这里把归属一并改回当前邮箱主人。
		if _, err = tx.ExecContext(r.Context(), `UPDATE mailbox_shares SET owner_user_id=?,mailbox_id=?,scope=?,include_starred=?,allow_attachments=?,expires_at=?,last_accessed_at=NULL,
			revoked_at=NULL,left_at=NULL,version=version+1,updated_at=? WHERE id=?`, mb.UserID, mb.ID, req.Scope, req.IncludeStarred, allowAttachments, shareExpirationValue(expiresAt), stamp, id); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to restore mailbox share")
			return
		}
		if _, err = tx.ExecContext(r.Context(), `DELETE FROM mailbox_share_folders WHERE share_id=?`, id); err == nil {
			_, err = tx.ExecContext(r.Context(), `DELETE FROM mailbox_share_labels WHERE share_id=?`, id)
		}
	} else if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(r.Context(), `INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,include_starred,allow_attachments,version,expires_at,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, mb.ID, currentUser(r).ID, target.ID, req.Scope, req.IncludeStarred, allowAttachments, 1, shareExpirationValue(expiresAt), stamp, stamp)
	}
	if err != nil {
		if isUniqueViolation(err) {
			respondError(w, http.StatusConflict, "该邮箱已共享给此用户")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to create mailbox share")
		return
	}
	if err := saveMailboxShareScopes(r.Context(), tx, id, folderIDs, labelIDs); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save mailbox share scope")
		return
	}
	a.addMailboxShareAudit(r.Context(), tx, id, mb.ID, currentUser(r).ID, "created", map[string]any{"scope": req.Scope})
	a.addNotification(r.Context(), tx, target.ID, "mailbox_share_created", "收到邮箱共享", currentUser(r).Email+" 向你共享了 "+mb.Address, map[string]any{"shareId": id, "mailboxId": mb.ID}, "")
	if err := checkShareExpiration(expiresAt, a.now()); err != nil {
		badRequest(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create mailbox share")
		return
	}
	item, err := a.mailboxShareByID(r.Context(), id, currentUser(r).ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox share")
		return
	}
	respondJSON(w, http.StatusCreated, item)
}

func (a *App) handleUpdateMailboxShare(w http.ResponseWriter, r *http.Request) {
	var req mailboxShareRequest
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	share, err := a.mailboxShareByID(r.Context(), id, user.ID)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox share not found")
		return
	}
	if req.Version < 1 {
		badRequest(w, errors.New("version is required"))
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, share.MailboxID)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	folderIDs, labelIDs, err := a.validateMailboxShareScope(r.Context(), mb.ID, &req)
	if err != nil {
		badRequest(w, err)
		return
	}
	now := a.now().UTC()
	keepExpiration := req.ExpiresInDays == nil && req.ExpiresAt == nil
	expiresAt, err := shareExpiration(now, req.ExpiresInDays, req.ExpiresAt)
	if err != nil {
		badRequest(w, err)
		return
	}
	// 「不提交有效期」= 保持当前值（包括已经过去的那个），不是「改成永久」：
	// 以前这里把 expired 状态的共享静默写成 expires_at=NULL，受分享者从此
	// 永久可读；而撤销后又过期的共享会 200 却仍然过期。两种情况都要求重新
	// 选一个有效期，别让「保持当前」承担「续期」的语义。
	if keepExpiration {
		expiresAt = share.ExpiresAt
	}
	if err := checkShareExpiration(expiresAt, now); err != nil {
		badRequest(w, err)
		return
	}
	// 已撤销 / 受分享者已退出的共享不能被一次普通保存「复活」：老实现两个
	// UPDATE 都无条件写 revoked_at=NULL,left_at=NULL，编辑一下权限就把人放
	// 回来了，撤销形同虚设。恢复共享必须显式给一个有效期（新的期限，或明确
	// 「永久」= expiresInDays 0），这跟过期共享的续期口径保持一致。
	reviving := share.RevokedAt != nil || share.LeftAt != nil
	if reviving && keepExpiration {
		badRequest(w, errors.New("该共享已被撤销或对方已退出，请重新选择有效期后再保存"))
		return
	}
	// The retained deadline and permissions must come from the same version as the UPDATE.
	if share.Version != req.Version {
		respondError(w, http.StatusConflict, "共享设置已被其他页面修改，请刷新后重试")
		return
	}
	allowAttachments := share.AllowAttachments
	if req.AllowAttachments != nil {
		allowAttachments = *req.AllowAttachments
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox share")
		return
	}
	defer tx.Rollback()
	if !a.lockShareMailboxTx(w, r, tx, mb.ID) {
		return
	}
	stamp := queueTimestamp(now)
	var result sql.Result
	if keepExpiration {
		// 保持原 expires_at：永久共享必须显式传 expiresInDays=0，
		// 「没选有效期」不再等价于「永不过期」。
		result, err = tx.ExecContext(r.Context(), `UPDATE mailbox_shares SET scope=?,include_starred=?,allow_attachments=?,version=version+1,updated_at=?
			WHERE id=? AND owner_user_id=? AND mailbox_id=? AND version=? AND revoked_at IS NULL AND left_at IS NULL`, req.Scope, req.IncludeStarred, allowAttachments, stamp, id, user.ID, mb.ID, req.Version)
	} else if reviving {
		// 显式给了新有效期：这里是唯一允许清掉 revoked_at/left_at 的路径。
		result, err = tx.ExecContext(r.Context(), `UPDATE mailbox_shares SET scope=?,include_starred=?,allow_attachments=?,expires_at=?,revoked_at=NULL,left_at=NULL,version=version+1,updated_at=?
			WHERE id=? AND owner_user_id=? AND mailbox_id=? AND version=?`, req.Scope, req.IncludeStarred, allowAttachments, shareExpirationValue(expiresAt), stamp, id, user.ID, mb.ID, req.Version)
	} else {
		result, err = tx.ExecContext(r.Context(), `UPDATE mailbox_shares SET scope=?,include_starred=?,allow_attachments=?,expires_at=?,version=version+1,updated_at=?
			WHERE id=? AND owner_user_id=? AND mailbox_id=? AND version=? AND revoked_at IS NULL AND left_at IS NULL`, req.Scope, req.IncludeStarred, allowAttachments, shareExpirationValue(expiresAt), stamp, id, user.ID, mb.ID, req.Version)
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox share")
		return
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		var exists int
		if err := tx.QueryRowContext(r.Context(), `SELECT COUNT(1) FROM mailbox_shares WHERE id=? AND owner_user_id=?`, id, user.ID).Scan(&exists); err != nil {
			// 查询失败不能误报 404（BUG-041）。
			respondError(w, http.StatusInternalServerError, "failed to update mailbox share")
			return
		}
		if exists > 0 {
			respondError(w, http.StatusConflict, "共享设置已被其他页面修改，请刷新后重试")
		} else {
			respondError(w, http.StatusNotFound, "mailbox share not found")
		}
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM mailbox_share_folders WHERE share_id=?`, id); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox share folders")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM mailbox_share_labels WHERE share_id=?`, id); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox share labels")
		return
	}
	if err := saveMailboxShareScopes(r.Context(), tx, id, folderIDs, labelIDs); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox share scope")
		return
	}
	event := "updated"
	if share.Status == "expired" || share.Status == "revoked" || share.Status == "left" {
		event = "renewed"
	}
	a.addMailboxShareAudit(r.Context(), tx, id, mb.ID, user.ID, event, map[string]any{"scope": req.Scope, "allowAttachments": allowAttachments})
	a.addNotification(r.Context(), tx, share.SharedWithUserID, "mailbox_share_updated", "邮箱共享已更新", user.Email+" 更新了 "+mb.Address+" 的共享设置", map[string]any{"shareId": id, "mailboxId": mb.ID}, "")
	if err := checkShareExpiration(expiresAt, a.now()); err != nil {
		badRequest(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox share")
		return
	}
	item, err := a.mailboxShareByID(r.Context(), id, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox share")
		return
	}
	respondJSON(w, http.StatusOK, item)
}

func (a *App) handleDeleteMailboxShare(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	share, err := a.mailboxShareByID(r.Context(), id, user.ID)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox share not found")
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke mailbox share")
		return
	}
	defer tx.Rollback()
	stamp := queueTimestamp(a.now())
	result, err := tx.ExecContext(r.Context(), `UPDATE mailbox_shares SET revoked_at=?,version=version+1,updated_at=? WHERE id=? AND owner_user_id=? AND version=? AND revoked_at IS NULL`, stamp, stamp, id, user.ID, share.Version)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke mailbox share")
		return
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		respondError(w, http.StatusConflict, "共享已撤销或已变更，请刷新后重试")
		return
	}
	a.addMailboxShareAudit(r.Context(), tx, id, share.MailboxID, user.ID, "revoked", nil)
	a.addNotification(r.Context(), tx, share.SharedWithUserID, "mailbox_share_revoked", "邮箱共享已撤销", user.Email+" 撤销了 "+share.MailboxAddress+" 的共享", map[string]any{"shareId": id, "mailboxId": share.MailboxID}, "")
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke mailbox share")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleLeaveMailboxShare(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	share, err := a.mailboxShareForRecipient(r.Context(), id, user.ID)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox share not found")
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to leave mailbox share")
		return
	}
	defer tx.Rollback()
	stamp := queueTimestamp(a.now())
	result, err := tx.ExecContext(r.Context(), `UPDATE mailbox_shares SET left_at=?,version=version+1,updated_at=? WHERE id=? AND shared_with_user_id=? AND owner_user_id=? AND version=? AND left_at IS NULL`, stamp, stamp, id, user.ID, share.OwnerUserID, share.Version)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to leave mailbox share")
		return
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		respondError(w, http.StatusConflict, "已退出该共享或共享已变更，请刷新后重试")
		return
	}
	a.addMailboxShareAudit(r.Context(), tx, id, share.MailboxID, user.ID, "left", nil)
	a.addNotification(r.Context(), tx, share.OwnerUserID, "mailbox_share_left", "接收人已退出共享", user.Email+" 已退出 "+share.MailboxAddress+" 的共享", map[string]any{"shareId": id, "mailboxId": share.MailboxID}, "")
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to leave mailbox share")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleMailboxShareAudit(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if _, err := a.mailboxShareByID(r.Context(), id, currentUser(r).ID); err != nil {
		respondError(w, http.StatusNotFound, "mailbox share not found")
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT e.id,e.share_id,COALESCE(NULLIF(e.actor_email,''),u.email,''),e.event,e.details_json,e.created_at
		FROM mailbox_share_audit_events e LEFT JOIN users u ON u.id=e.actor_user_id WHERE e.share_id=? ORDER BY e.created_at DESC`, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox share audit")
		return
	}
	defer rows.Close()
	items := []MailboxShareAuditEvent{}
	for rows.Next() {
		var item MailboxShareAuditEvent
		var details, created string
		if err := rows.Scan(&item.ID, &item.ShareID, &item.ActorEmail, &item.Event, &details, &created); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan mailbox share audit")
			return
		}
		item.Details = map[string]any{}
		_ = json.Unmarshal([]byte(details), &item.Details)
		item.CreatedAt = parseTime(created)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to scan mailbox share audit")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// The two notification writers store UTC RFC3339Nano. Removing the final
// Z puts whole seconds before fractions, including prefix pairs .1 and .12.
const notificationSortTime = "REPLACE(created_at,'Z','')"

func (a *App) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(params["limit"]) > 1 || len(params["unread"]) > 1 || len(params["cursor"]) > 1 {
		badRequest(w, errors.New("invalid notification query"))
		return
	}
	limit := 100
	if params.Has("limit") {
		limit, err = strconv.Atoi(params.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			badRequest(w, errors.New("limit must be between 1 and 100"))
			return
		}
	}
	userID := currentUser(r).ID
	where := "user_id=?"
	args := []any{userID}
	switch params.Get("unread") {
	case "", "false":
	case "true":
		where += " AND read_at IS NULL"
	default:
		badRequest(w, errors.New("unread must be true or false"))
		return
	}
	if cursor := params.Get("cursor"); cursor != "" {
		if len(cursor) > 512 {
			badRequest(w, errors.New("invalid cursor"))
			return
		}
		stamp, id, err := parseOpenAPIListCursor(cursor)
		if err != nil || stamp == "" || parseTime(stamp).IsZero() || !strings.HasSuffix(stamp, "Z") || len(id) > 64 || strings.ContainsRune(id, 0) {
			badRequest(w, errors.New("invalid cursor"))
			return
		}
		// SQLite needs an explicit range on the expression to seek past earlier pages.
		key := strings.TrimSuffix(stamp, "Z")
		if a.config().DBDriver == databaseDriverSQLite {
			where += " AND " + notificationSortTime + "<=?"
			args = append(args, key)
		} else {
			where += " AND created_at<=?"
			args = append(args, stamp[:19]+"Z")
		}
		where += " AND (" + notificationSortTime + ",id)<(?,?)"
		args = append(args, key, id)
	}
	a.generateExpiringShareNotifications(r.Context(), userID)
	// Count all unread rows and fetch the page in one statement so concurrent
	// reads cannot change the badge between queries. The LEFT JOIN returns
	// the count even when no notification remains after the cursor.
	query := `SELECT counts.unread_count,page.id,page.type,page.title,page.body,page.data_json,page.read_at,page.created_at
 FROM (SELECT COUNT(*) AS unread_count FROM user_notifications WHERE user_id=? AND read_at IS NULL) counts
 LEFT JOIN (SELECT id,type,title,body,data_json,read_at,created_at,` + notificationSortTime + ` AS sort_time
 FROM user_notifications WHERE ` + where + ` ORDER BY sort_time DESC,id DESC LIMIT ?) page ON 1=1
 ORDER BY page.sort_time DESC,page.id DESC`
	args = append([]any{userID}, args...)
	rows, err := a.db.QueryContext(r.Context(), query, append(args, limit+1)...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load notifications")
		return
	}
	defer rows.Close()
	items := []UserNotification{}
	var lastCreated, next string
	var unreadCount int64
	for rows.Next() {
		if len(items) == limit {
			next = encodeOpenAPIListCursor(lastCreated, items[limit-1].ID)
			break
		}
		var item UserNotification
		var id, kind, title, body, data, created, readAt sql.NullString
		if err := rows.Scan(&unreadCount, &id, &kind, &title, &body, &data, &readAt, &created); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan notifications")
			return
		}
		if !id.Valid {
			continue
		}
		item.ID, item.Type, item.Title, item.Body = id.String, kind.String, title.String, body.String
		item.Data = map[string]any{}
		_ = json.Unmarshal([]byte(data.String), &item.Data)
		lastCreated = created.String
		item.CreatedAt = parseTime(lastCreated)
		if readAt.Valid {
			value := parseTime(readAt.String)
			item.ReadAt = &value
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to scan notifications")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "unreadCount": unreadCount, "nextCursor": next})
}

func (a *App) handleReadNotification(w http.ResponseWriter, r *http.Request) {
	result, err := a.db.ExecContext(r.Context(), `UPDATE user_notifications SET read_at=? WHERE id=? AND user_id=?`, a.now().UTC().Format(time.RFC3339Nano), strings.TrimSpace(chi.URLParam(r, "id")), currentUser(r).ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to read notification")
		return
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		respondError(w, http.StatusNotFound, "notification not found")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) mailboxReadAccessForRequest(r *http.Request) (*mailboxReadAccess, error) {
	return a.mailboxReadAccessWithID(r, r.URL.Query().Get("mailboxId"))
}

func (a *App) mailboxReadAccessWithID(r *http.Request, mailboxID string) (*mailboxReadAccess, error) {
	user := currentUser(r)
	if user == nil {
		return nil, errors.New("no user")
	}
	mailboxID = strings.TrimSpace(mailboxID)
	if mailboxID == "" {
		mb, err := a.mailboxForUser(r.Context(), user.ID)
		if err != nil {
			return nil, err
		}
		mb.Access = "owner"
		return &mailboxReadAccess{Mailbox: mb, Owner: true, Scope: "all", AllowAttachments: true}, nil
	}
	if mb, err := a.mailboxForCurrentUserWithID(r, mailboxID); err == nil {
		mb.Access = "owner"
		return &mailboxReadAccess{Mailbox: mb, Owner: true, Scope: "all", AllowAttachments: true}, nil
	}
	row := a.db.QueryRowContext(r.Context(), `SELECT mb.id,mb.user_id,mb.domain_id,mb.local_part,mb.address,mb.display_name,mb.quota_mb,mb.status,mb.created_at,
		ms.id,ms.scope,ms.include_starred,ms.allow_attachments,u.email,ms.version
		FROM mailbox_shares ms JOIN mailboxes mb ON mb.id=ms.mailbox_id JOIN domains d ON d.id=mb.domain_id JOIN users u ON u.id=mb.user_id
		WHERE ms.mailbox_id=? AND ms.shared_with_user_id=? AND ms.owner_user_id=mb.user_id
		AND ms.revoked_at IS NULL AND ms.left_at IS NULL AND (ms.expires_at IS NULL OR ms.expires_at>?) AND mb.status='active' AND d.status='active'
		AND u.disabled=0`, mailboxID, user.ID, queueTimestamp(a.now()))
	var mb Mailbox
	var created, shareID, scope, sharedBy string
	var version int64
	var includeStarred, allowAttachments bool
	if err := row.Scan(&mb.ID, &mb.UserID, &mb.DomainID, &mb.LocalPart, &mb.Address, &mb.DisplayName, &mb.QuotaMB, &mb.Status, &created,
		&shareID, &scope, &includeStarred, &allowAttachments, &sharedBy, &version); err != nil {
		return nil, err
	}
	mb.CreatedAt = parseTime(created)
	mb.Access = "read"
	mb.SharedBy = sharedBy
	mb.ShareScope = scope
	mb.ShareIncludesStarred = includeStarred
	mb.ShareAllowsAttachments = allowAttachments
	a.recordMailboxShareAccess(r.Context(), shareID, mb.ID, user.ID)
	return &mailboxReadAccess{Mailbox: &mb, ShareID: shareID, shareVersion: version, Scope: scope, IncludeStarred: includeStarred, AllowAttachments: allowAttachments}, nil
}

// shareAuthCountPositive 执行授权用的 COUNT 查询。R6 BUG-009：保持「出错即拒绝」，
// 但 DB 错误（SQLITE_BUSY、超时等）写 Warn 日志，避免故障伪装成无权限且无迹可查。
func (a *App) shareAuthCountPositive(ctx context.Context, check, query string, args ...any) bool {
	var count int
	if err := a.db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("mailbox share authorization query failed", "check", check, "error", err)
		}
		return false
	}
	return count > 0
}

func (a *App) mailboxShareCanReadFolder(ctx context.Context, access *mailboxReadAccess, folderID string) bool {
	if access == nil {
		return false
	}
	if access.Owner || access.Scope == "all" {
		return true
	}
	return a.shareAuthCountPositive(ctx, "folder", `SELECT COUNT(1) FROM mailbox_share_folders WHERE share_id=? AND folder_id=?`, access.ShareID, folderID)
}

func (a *App) mailboxShareCanReadLabel(ctx context.Context, access *mailboxReadAccess, labelID string) bool {
	if access == nil {
		return false
	}
	if access.Owner || access.Scope == "all" {
		return true
	}
	access.labelsOnce.Do(func() {
		labels, err := a.sharedLabelIDs(ctx, access)
		if err != nil {
			a.log.Warn("mailbox share authorization query failed", "check", "labels", "error", err)
			return
		}
		access.allowedLabels = labels
	})
	return ctx.Err() == nil && access.allowedLabels[labelID]
}

// Check the grant again when materializing the set. Never expose a partial
// result on a failed scan, or labels from a replacement grant or mailbox.
func (a *App) sharedLabelIDs(ctx context.Context, access *mailboxReadAccess) (map[string]bool, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT sl.label_id FROM mailbox_share_labels sl
  JOIN mailbox_shares s ON s.id=sl.share_id
  JOIN mail_labels l ON l.id=sl.label_id AND l.mailbox_id=s.mailbox_id
  WHERE sl.share_id=? AND s.version=? AND s.mailbox_id=? AND s.owner_user_id=?
  AND s.revoked_at IS NULL AND s.left_at IS NULL AND (s.expires_at IS NULL OR s.expires_at>?)
  LIMIT 101`, access.ShareID, access.shareVersion, access.Mailbox.ID, access.Mailbox.UserID, queueTimestamp(a.now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	labels := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		labels[id] = true
	}
	if len(labels) > 100 {
		return nil, errors.New("invalid share label count")
	}
	return labels, rows.Err()
}

// mailShareVisibilitySQL 返回「这条 SQL 里哪些邮件对当前访问者可见」的附加条件。
//
// owner 和 scope=all 不需要过滤；只共享了部分文件夹/标签（scope=custom）时必须逐条过滤。
// 线程接口以前漏了这一步：只校验了锚点那一封，然后按 mailbox_id 把整条线程（甚至整个
// 邮箱的所有线程）返回，等于把没共享的 Sent / Drafts / 私人文件夹一起给了对方。
func (a *App) mailShareVisibilitySQL(access *mailboxReadAccess, alias string) (string, []any) {
	if access == nil || access.Owner || access.Scope == "all" {
		return "", nil
	}
	clause := " AND (EXISTS (SELECT 1 FROM mailbox_share_folders msf WHERE msf.share_id=? AND msf.folder_id=" + alias + ".folder_id)" +
		" OR EXISTS (SELECT 1 FROM message_labels ml JOIN mailbox_share_labels msl ON msl.label_id=ml.label_id WHERE ml.message_id=" + alias + ".id AND msl.share_id=?)"
	args := []any{access.ShareID, access.ShareID}
	if access.IncludeStarred {
		clause += " OR " + alias + ".is_starred=1"
	}
	return clause + ")", args
}

func (a *App) mailboxShareCanReadMessage(ctx context.Context, access *mailboxReadAccess, messageID string) bool {
	if access == nil {
		return false
	}
	if access.Owner || access.Scope == "all" {
		return a.shareAuthCountPositive(ctx, "message_owner", `SELECT COUNT(1) FROM messages WHERE id=? AND mailbox_id=?`, messageID, access.Mailbox.ID)
	}
	return a.shareAuthCountPositive(ctx, "message", `SELECT COUNT(1) FROM messages m
		WHERE m.id=? AND m.mailbox_id=? AND (
			EXISTS (SELECT 1 FROM mailbox_share_folders msf WHERE msf.share_id=? AND msf.folder_id=m.folder_id)
			OR EXISTS (SELECT 1 FROM message_labels ml JOIN mailbox_share_labels msl ON msl.label_id=ml.label_id WHERE ml.message_id=m.id AND msl.share_id=?)
			OR (?=1 AND m.is_starred=1)
		)`, messageID, access.Mailbox.ID, access.ShareID, access.ShareID, access.IncludeStarred)
}

func (a *App) loadMessageForReadRequest(r *http.Request, id string, includeBody bool) (*MailMessage, error) {
	var mailboxID string
	if err := a.db.QueryRowContext(r.Context(), `SELECT COALESCE(mailbox_id,'') FROM messages WHERE id=?`, id).Scan(&mailboxID); err != nil || mailboxID == "" {
		return nil, sql.ErrNoRows
	}
	access, err := a.mailboxReadAccessWithID(r, mailboxID)
	if err != nil || !a.mailboxShareCanReadMessage(r.Context(), access, id) {
		return nil, sql.ErrNoRows
	}
	msg, err := a.messageByID(r.Context(), id, includeBody)
	if err != nil {
		return nil, err
	}
	if !access.Owner && access.Scope == "custom" {
		visible := msg.Labels[:0]
		for _, label := range msg.Labels {
			if a.mailboxShareCanReadLabel(r.Context(), access, label.ID) {
				visible = append(visible, label)
			}
		}
		msg.Labels = visible
	}
	return msg, nil
}

func (a *App) mailboxShareByID(ctx context.Context, id, ownerUserID string) (*MailboxShare, error) {
	row := a.db.QueryRowContext(ctx, mailboxShareSelect+` WHERE ms.id=? AND ms.owner_user_id=? AND ms.owner_user_id=mb.user_id`, id, ownerUserID)
	item, err := scanMailboxShare(row)
	if err != nil {
		return nil, err
	}
	item.Status = mailboxShareStatus(item, a.now().UTC())
	if err := a.loadMailboxShareScopes(ctx, []*MailboxShare{item}); err != nil {
		return nil, err
	}
	return item, nil
}

func (a *App) mailboxShareForRecipient(ctx context.Context, id, recipientUserID string) (*MailboxShare, error) {
	row := a.db.QueryRowContext(ctx, mailboxShareSelect+` WHERE ms.id=? AND ms.shared_with_user_id=? AND ms.owner_user_id=mb.user_id`, id, recipientUserID)
	item, err := scanMailboxShare(row)
	if err != nil {
		return nil, err
	}
	item.Status = mailboxShareStatus(item, a.now().UTC())
	return item, nil
}

type rowScanner interface{ Scan(...any) error }

func scanMailboxShare(row rowScanner) (*MailboxShare, error) {
	var item MailboxShare
	var expiresAt, lastAccessedAt, revokedAt, leftAt sql.NullString
	var createdAt string
	if err := row.Scan(&item.ID, &item.MailboxID, &item.MailboxAddress, &item.OwnerUserID, &item.OwnerEmail, &item.OwnerName,
		&item.SharedWithUserID, &item.SharedWithEmail, &item.SharedWithName, &item.Scope, &item.IncludeStarred, &item.AllowAttachments,
		&item.Version, &expiresAt, &lastAccessedAt, &revokedAt, &leftAt, &createdAt); err != nil {
		return nil, err
	}
	item.CreatedAt = parseTime(createdAt)
	assignNullableTime(&item.ExpiresAt, expiresAt)
	assignNullableTime(&item.LastAccessedAt, lastAccessedAt)
	assignNullableTime(&item.RevokedAt, revokedAt)
	assignNullableTime(&item.LeftAt, leftAt)
	return &item, nil
}

func assignNullableTime(target **time.Time, value sql.NullString) {
	if value.Valid && strings.TrimSpace(value.String) != "" {
		parsed := parseTime(value.String)
		*target = &parsed
	}
}

func mailboxShareStatus(item *MailboxShare, now time.Time) string {
	if item.RevokedAt != nil {
		return "revoked"
	}
	if item.LeftAt != nil {
		return "left"
	}
	if item.ExpiresAt == nil {
		return "active"
	}
	if !item.ExpiresAt.After(now) {
		return "expired"
	}
	if !item.ExpiresAt.After(now.Add(7 * 24 * time.Hour)) {
		return "expiring"
	}
	return "active"
}

func (a *App) loadMailboxShareScopes(ctx context.Context, items []*MailboxShare) error {
	if len(items) == 0 {
		return nil
	}
	byID := make(map[string]*MailboxShare, len(items))
	ids := make([]string, 0, len(items))
	args := make([]any, 0, len(items))
	for _, item := range items {
		item.FolderIDs, item.FolderNames = []string{}, []string{}
		item.LabelIDs, item.LabelNames = []string{}, []string{}
		byID[item.ID] = item
		ids = append(ids, item.ID)
		args = append(args, item.ID)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := a.db.QueryContext(ctx, `SELECT msf.share_id,f.id,f.name FROM mailbox_share_folders msf JOIN folders f ON f.id=msf.folder_id WHERE msf.share_id IN (`+placeholders+`) ORDER BY msf.share_id,f.sort_order,f.name`, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var shareID, id, name string
		if err := rows.Scan(&shareID, &id, &name); err != nil {
			rows.Close()
			return err
		}
		if item := byID[shareID]; item != nil {
			item.FolderIDs = append(item.FolderIDs, id)
			item.FolderNames = append(item.FolderNames, name)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	rows, err = a.db.QueryContext(ctx, `SELECT msl.share_id,l.id,l.name FROM mailbox_share_labels msl JOIN mail_labels l ON l.id=msl.label_id WHERE msl.share_id IN (`+placeholders+`) ORDER BY msl.share_id,l.sort_order,l.name`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var shareID, id, name string
		if err := rows.Scan(&shareID, &id, &name); err != nil {
			return err
		}
		if item := byID[shareID]; item != nil {
			item.LabelIDs = append(item.LabelIDs, id)
			item.LabelNames = append(item.LabelNames, name)
		}
	}
	return rows.Err()
}

func (a *App) validateMailboxShareScope(ctx context.Context, mailboxID string, req *mailboxShareRequest) ([]string, []string, error) {
	req.Scope = strings.ToLower(strings.TrimSpace(req.Scope))
	if req.Scope != "all" && req.Scope != "custom" {
		return nil, nil, errors.New("invalid share scope")
	}
	folderIDs, labelIDs := uniqueNonEmpty(req.FolderIDs), uniqueNonEmpty(req.LabelIDs)
	if len(folderIDs) > 100 || len(labelIDs) > 100 {
		return nil, nil, errors.New("共享范围过大")
	}
	if req.Scope == "custom" && len(folderIDs) == 0 && len(labelIDs) == 0 && !req.IncludeStarred {
		return nil, nil, errors.New("请至少选择一个文件夹、标签或星标邮件")
	}
	if req.Scope == "all" {
		folderIDs, labelIDs, req.IncludeStarred = nil, nil, false
	}
	// uniqueNonEmpty 已去重，每个主键只能命中一行。任一 ID 缺失或属于
	// 其他邮箱时，命中数都会小于请求数。空范围不执行查询。
	ownsAll := func(check, query string, ids []string) bool {
		if len(ids) == 0 {
			return true
		}
		args := make([]any, 1, len(ids)+1)
		args[0] = mailboxID
		for _, id := range ids {
			args = append(args, id)
		}
		var count int
		query += strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")"
		if err := a.db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
			a.log.Warn("mailbox share authorization query failed", "check", check, "error", err)
			return false
		}
		return count == len(ids)
	}
	if !ownsAll("folder_mailbox", "SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND id IN (", folderIDs) {
		return nil, nil, errors.New("共享文件夹无效")
	}
	if !ownsAll("label_mailbox", "SELECT COUNT(*) FROM mail_labels WHERE mailbox_id=? AND id IN (", labelIDs) {
		return nil, nil, errors.New("共享标签无效")
	}
	return folderIDs, labelIDs, nil
}

// Recheck after waiting for locks and writing notifications, just before commit.
func checkShareExpiration(deadline *time.Time, now time.Time) error {
	if deadline != nil && !deadline.After(now) {
		return errors.New("该共享已过期，请选择新的有效期后再保存")
	}
	return nil
}

func shareExpirationValue(deadline *time.Time) any {
	if deadline == nil {
		return nil
	}
	return queueTimestamp(*deadline)
}

func shareExpiration(now time.Time, days *int, raw *string) (*time.Time, error) {
	if days != nil && raw != nil {
		return nil, errors.New("只能选择一种有效期")
	}
	if days != nil {
		switch *days {
		case 0:
			return nil, nil
		case 7, 30, 90:
			deadline := now.Add(time.Duration(*days) * 24 * time.Hour)
			return &deadline, nil
		default:
			return nil, errors.New("invalid expiration")
		}
	}
	if raw == nil {
		return nil, nil
	}
	value := strings.TrimSpace(*raw)
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339Nano, value)
	}
	if err != nil || !parsed.After(now) {
		return nil, errors.New("自定义到期时间必须晚于当前时间")
	}
	return &parsed, nil
}

func saveMailboxShareScopes(ctx context.Context, tx *sql.Tx, shareID string, folderIDs, labelIDs []string) error {
	// Each list is bounded to 100 IDs during validation.
	insert := func(query string, ids []string) error {
		if len(ids) == 0 {
			return nil
		}
		args := make([]any, 0, 2*len(ids))
		for _, id := range ids {
			args = append(args, shareID, id)
		}
		_, err := tx.ExecContext(ctx, query+strings.TrimSuffix(strings.Repeat("(?,?),", len(ids)), ","), args...)
		return err
	}
	if err := insert("INSERT INTO mailbox_share_folders(share_id,folder_id) VALUES ", folderIDs); err != nil {
		return err
	}
	return insert("INSERT INTO mailbox_share_labels(share_id,label_id) VALUES ", labelIDs)
}

// addMailboxShareAudit records who touched a shared mailbox. It cannot return an
// error without changing every caller, so a failure is at least logged: silently
// losing an audit row would leave cross-account access untraceable.
func (a *App) addMailboxShareAudit(ctx context.Context, executor dbExecutor, shareID, mailboxID, actorUserID, event string, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	encoded, _ := json.Marshal(details)
	if _, err := executor.ExecContext(ctx, `INSERT INTO mailbox_share_audit_events(id,share_id,mailbox_id,actor_user_id,actor_email,event,details_json,created_at)
		VALUES(?,?,?,?,(SELECT email FROM users WHERE id=?),?,?,?)`,
		newID("sha"), shareID, mailboxID, actorUserID, actorUserID, event, string(encoded), a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		a.log.Warn("failed to record mailbox share audit event", "error", err, "share_id", shareID, "event", event)
	}
}

func (a *App) addNotification(ctx context.Context, executor dbExecutor, userID, kind, title, body string, data map[string]any, dedupeKey string) {
	if data == nil {
		data = map[string]any{}
	}
	encoded, _ := json.Marshal(data)
	var dedupe any
	if dedupeKey != "" {
		dedupe = dedupeKey
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO user_notifications(id,user_id,type,title,body,data_json,dedupe_key,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		newID("ntf"), userID, kind, title, body, string(encoded), dedupe, a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		// Duplicate dedupe_key collisions are expected and benign.
		if !isUniqueViolation(err) {
			a.log.Warn("failed to record user notification", "error", err, "user_id", userID, "type", kind)
		}
	}
}

func (a *App) recordMailboxShareAccess(ctx context.Context, shareID, mailboxID, actorUserID string) {
	now := a.now().UTC()
	result, err := a.db.ExecContext(ctx, `UPDATE mailbox_shares SET last_accessed_at=? WHERE id=? AND (last_accessed_at IS NULL OR last_accessed_at<?)`,
		queueTimestamp(now), shareID, queueTimestamp(now.Add(-time.Hour)))
	if err != nil {
		a.log.Warn("failed to record mailbox share access", "error", err, "share_id", shareID)
		return
	}
	if affected, _ := result.RowsAffected(); affected > 0 {
		a.addMailboxShareAudit(ctx, a.db, shareID, mailboxID, actorUserID, "accessed", nil)
	}
}

func expiringShareQuery(driver string) string {
	// 去重键包含到期时间和接收人。续期后应再次通知，已读的同一提醒则保留原状。
	keySQL := `'share-expiring:' || ms.id || ':' || ms.expires_at || ':' || ?`
	if driver == databaseDriverMySQL {
		keySQL = `CONCAT('share-expiring:',ms.id,':',ms.expires_at,':',?)`
	}
	return `SELECT ms.id,ms.mailbox_id,mb.address,ms.expires_at
 FROM mailbox_shares ms JOIN mailboxes mb ON mb.id=ms.mailbox_id
 WHERE (ms.owner_user_id=? OR ms.shared_with_user_id=?) AND ms.revoked_at IS NULL AND ms.left_at IS NULL
 AND ms.expires_at>? AND ms.expires_at<=?
 AND NOT EXISTS (SELECT 1 FROM user_notifications n WHERE n.dedupe_key=` + keySQL + `)`
}

func (a *App) generateExpiringShareNotifications(ctx context.Context, userID string) {
	now := a.now().UTC()
	driver := a.config().DBDriver
	rows, err := a.db.QueryContext(ctx, expiringShareQuery(driver),
		userID, userID, queueTimestamp(now), queueTimestamp(now.Add(7*24*time.Hour)), userID)
	if err != nil {
		a.log.Warn("failed to load expiring shares", "error", err)
		return
	}
	type expiring struct{ id, mailboxID, address, expiresAt string }
	var items []expiring
	for rows.Next() {
		var item expiring
		if err := rows.Scan(&item.id, &item.mailboxID, &item.address, &item.expiresAt); err != nil {
			a.log.Warn("failed to scan expiring share", "error", err)
			continue
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("expiring share list read incompletely", "error", err)
	}
	rows.Close()
	// 先释放 SQLite 连接。每批至多 800 个参数，唯一约束兜住并发轮询。
	const batchSize = 100
	for len(items) > 0 && ctx.Err() == nil {
		n := min(len(items), batchSize)
		args := make([]any, 0, 8*n)
		for _, item := range items[:n] {
			data := jsonEncode(map[string]string{"shareId": item.id, "mailboxId": item.mailboxID, "expiresAt": item.expiresAt})
			key := "share-expiring:" + item.id + ":" + item.expiresAt + ":" + userID
			args = append(args, newID("ntf"), userID, "mailbox_share_expiring", "邮箱共享即将到期", item.address+" 的共享将在 7 天内到期", data, key, a.now().UTC().Format(time.RFC3339Nano))
		}
		query := `INSERT INTO user_notifications(id,user_id,type,title,body,data_json,dedupe_key,created_at) VALUES ` + strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?),", n), ",")
		if driver == databaseDriverMySQL {
			query += " ON DUPLICATE KEY UPDATE id=id"
		} else {
			query += " ON CONFLICT(dedupe_key) DO NOTHING"
		}
		if _, err := a.db.ExecContext(ctx, query, args...); err != nil {
			a.log.Warn("failed to record expiring share notifications", "error", err, "user_id", userID)
		}
		items = items[n:]
	}
}

func uniqueNonEmpty(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func escapeLike(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `%`, `\%`)
	return strings.ReplaceAll(value, `_`, `\_`)
}
