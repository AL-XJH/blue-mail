package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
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

var shareUserLikeEscape = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func (a *App) handleSearchShareUsers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	params, err := url.ParseQuery(r.URL.RawQuery)
	query := strings.ToLower(strings.TrimSpace(params.Get("q")))
	if err != nil || len(params["q"]) > 1 || validateDisplayText(query, 320, false) != nil {
		badRequest(w, errors.New("invalid share user search"))
		return
	}
	type shareUser struct {
		ID          string `json:"id"`
		Email       string `json:"email"`
		DisplayName string `json:"displayName"`
	}
	items := []shareUser{}
	if len([]rune(query)) < 2 {
		respondJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	like := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(query) + "%"
	// Check effective permissions before applying the ten-result cap. Keep
	// memberships for a candidate together and use the regular group only if
	// no existing custom group is assigned, all in one statement snapshot.
	rows, err := a.db.QueryContext(r.Context(), `SELECT u.id,u.email,u.display_name,u.role,COALESCE(pg.permissions_json,'')
 FROM users u
 LEFT JOIN user_permission_groups g ON g.user_id=u.id AND g.group_id NOT IN (?,?)
  AND EXISTS (SELECT 1 FROM permission_groups assigned WHERE assigned.id=g.group_id)
 LEFT JOIN permission_groups pg ON pg.id=COALESCE(g.group_id,?)
 WHERE u.id<>? AND u.disabled=0 AND (LOWER(u.email) LIKE ? ESCAPE '!' OR LOWER(u.display_name) LIKE ? ESCAPE '!')
 ORDER BY CASE WHEN LOWER(u.email)=? THEN 0 ELSE 1 END,u.display_name,u.email,u.id`,
		PermissionGroupRegular, PermissionGroupSuperAdmin, PermissionGroupRegular, currentUser(r).ID, like, like, query)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to search users")
		return
	}
	defer rows.Close()
	permissions := map[string]bool{}
	var current string
	var included bool
	for rows.Next() {
		var item shareUser
		var role, raw string
		if err := rows.Scan(&item.ID, &item.Email, &item.DisplayName, &role, &raw); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan users")
			return
		}
		if current != item.ID {
			current = item.ID
			included = false
			clear(permissions)
		}
		if included {
			continue
		}
		if role != "admin" {
			_ = addStoredPermissions(raw, permissions)
			if !permissions[PermissionMailAccess] || !permissions[PermissionMailRead] {
				continue
			}
		}
		items = append(items, item)
		included = true
		if len(items) == 10 {
			break
		}
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to search users")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleListMailboxShares(w http.ResponseWriter, r *http.Request) {
	a.respondMailboxShareList(w, r, false)
}

func (a *App) handleListReceivedMailboxShares(w http.ResponseWriter, r *http.Request) {
	a.respondMailboxShareList(w, r, true)
}

func (a *App) respondMailboxShareList(w http.ResponseWriter, r *http.Request, received bool) {
	w.Header().Set("Cache-Control", "no-store")
	p, err := parseAdminListParams(r, "mailboxId", "status", "scope", "allowAttachments")
	if err != nil {
		badRequest(w, err)
		return
	}
	counts := map[string]int{"active": 0, "expiring": 0, "expired": 0, "revoked": 0, "left": 0}
	status := p.values.Get("status")
	if _, ok := counts[status]; status != "" && !ok {
		badRequest(w, errors.New("invalid share status"))
		return
	}
	where, peer := "ms.owner_user_id=?", "recipient"
	if received {
		where, peer = "ms.shared_with_user_id=?", "own"
	}
	where += " AND ms.owner_user_id=mb.user_id"
	args := []any{currentUser(r).ID}
	if p.like != "" {
		where += " AND (LOWER(mb.address) LIKE ? ESCAPE '!' OR LOWER(" + peer + ".email) LIKE ? ESCAPE '!' OR LOWER(" + peer + ".display_name) LIKE ? ESCAPE '!')"
		args = append(args, p.like, p.like, p.like)
	}
	if scope := p.values.Get("scope"); scope != "" {
		if scope != "all" && scope != "custom" {
			badRequest(w, errors.New("invalid share scope"))
			return
		}
		where += " AND ms.scope=?"
		args = append(args, scope)
	}
	if p.values.Has("allowAttachments") {
		switch p.values.Get("allowAttachments") {
		case "true":
			where += " AND ms.allow_attachments=1"
		case "false":
			where += " AND ms.allow_attachments=0"
		default:
			badRequest(w, errors.New("allowAttachments must be true or false"))
			return
		}
	}
	if mailboxID := strings.TrimSpace(p.values.Get("mailboxId")); mailboxID != "" {
		if !received {
			if _, err := a.mailboxForCurrentUserWithID(r, mailboxID); err != nil {
				respondError(w, http.StatusNotFound, "mailbox not found")
				return
			}
		}
		where += " AND ms.mailbox_id=?"
		args = append(args, mailboxID)
	}
	// Keep each share version and its folders and labels in one snapshot.
	var opts *sql.TxOptions
	if a.config().DBDriver != databaseDriverSQLite {
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	fail := func() { respondError(w, http.StatusInternalServerError, "failed to load mailbox shares") }
	tx, err := a.db.BeginTx(r.Context(), opts)
	if err != nil {
		fail()
		return
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(r.Context(), mailboxShareSelect+` WHERE `+where+` ORDER BY REPLACE(ms.created_at,'Z','') DESC,ms.id DESC`, args...)
	if err != nil {
		fail()
		return
	}
	defer rows.Close()
	// Use the same expiry rules as grant reads, including legacy time offsets.
	// Counts span all status tabs, but only the requested page needs scopes.
	now, total := a.now().UTC(), 0
	items := []MailboxShare{}
	for rows.Next() {
		item, err := scanMailboxShare(rows)
		if err != nil {
			fail()
			return
		}
		item.Status = mailboxShareStatus(item, now)
		counts[item.Status]++
		if status != "" && item.Status != status {
			continue
		}
		total++
		if total <= p.offset || p.limit > 0 && len(items) == p.limit {
			continue
		}
		items = append(items, *item)
	}
	if rows.Err() != nil || rows.Close() != nil {
		fail()
		return
	}
	refs := make([]*MailboxShare, len(items))
	for i := range items {
		refs[i] = &items[i]
	}
	if err := loadMailboxShareScopesWith(r.Context(), tx, refs); err != nil {
		fail()
		return
	}
	if err := tx.Commit(); err != nil {
		fail()
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "statusCounts": counts, "hasMore": total-p.offset > len(items)})
}

// Lock both accounts in a stable order before taking a session or mailbox
// lock. An empty recipient means the operation only removes access.
func (a *App) requireShareWriteTx(w http.ResponseWriter, r *http.Request, tx *sql.Tx, recipient string) (lockedSession, bool) {
	actor := currentUser(r).ID
	ids := []string{actor}
	if recipient != "" {
		ids = append(ids, recipient)
		if recipient < actor {
			ids[0], ids[1] = ids[1], ids[0]
		}
	}
	query := "SELECT id,role FROM users WHERE id=? AND disabled=0"
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	roles := make(map[string]string, len(ids))
	for _, id := range ids {
		var found, role string
		err := tx.QueryRowContext(r.Context(), query, id).Scan(&found, &role)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to verify mailbox share accounts")
			return lockedSession{}, false
		}
		roles[found] = role
	}
	if _, ok := roles[actor]; !ok {
		respondExpiredSession(w)
		return lockedSession{}, false
	}
	session, ok := a.requireLockedSessionTx(w, r, tx, actor)
	if !ok {
		return lockedSession{}, false
	}
	for _, id := range ids {
		if role, found := roles[id]; found {
			grants, err := authorizationForUserWith(r.Context(), tx, id, role)
			if err != nil {
				respondError(w, http.StatusInternalServerError, "failed to load permissions")
				return lockedSession{}, false
			}
			u := &User{Role: role, Permissions: grants.Permissions}
			if userHasPermission(u, PermissionMailAccess) && userHasPermission(u, PermissionMailRead) {
				continue
			}
		}
		if id == actor {
			respondError(w, http.StatusForbidden, "permission required")
		} else {
			badRequest(w, errors.New("请选择可使用邮件功能的站内用户"))
		}
		return lockedSession{}, false
	}
	return session, true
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

// Check the session and both route permissions again inside the write
// transaction. Authorization can change while a request waits for locks.
func (a *App) beginMailboxShareWrite(w http.ResponseWriter, r *http.Request) (*sql.Tx, lockedSession) {
	tx, actor, session := a.beginAdminSessionWriteWithSession(w, r, PermissionMailAccess)
	if tx == nil {
		return nil, lockedSession{}
	}
	if !userHasPermission(actor, PermissionMailRead) {
		tx.Rollback()
		respondError(w, http.StatusForbidden, "permission required")
		return nil, lockedSession{}
	}
	return tx, session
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
	targetID := strings.TrimSpace(req.SharedWithUserID)
	if targetID == "" || targetID == currentUser(r).ID {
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
		respondError(w, http.StatusInternalServerError, "failed to start mailbox share write")
		return
	}
	defer tx.Rollback()
	session, ok := a.requireShareWriteTx(w, r, tx, targetID)
	if !ok {
		return
	}
	if !a.lockShareMailboxTx(w, r, tx, mb.ID) {
		return
	}
	stamp := queueTimestamp(now)
	id := newID("shr")
	var existingID string
	var revokedAt, leftAt sql.NullString
	err = tx.QueryRowContext(r.Context(), `SELECT id,revoked_at,left_at FROM mailbox_shares WHERE mailbox_id=? AND shared_with_user_id=?`, mb.ID, targetID).Scan(&existingID, &revokedAt, &leftAt)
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
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, mb.ID, currentUser(r).ID, targetID, req.Scope, req.IncludeStarred, allowAttachments, 1, shareExpirationValue(expiresAt), stamp, stamp)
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
	if err := a.addMailboxShareAudit(r.Context(), tx, id, mb.ID, currentUser(r).ID, "created", map[string]any{"scope": req.Scope}); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to record mailbox share audit")
		return
	}
	a.addNotification(r.Context(), tx, targetID, "mailbox_share_created", "收到邮箱共享", currentUser(r).Email+" 向你共享了 "+mb.Address, map[string]any{"shareId": id, "mailboxId": mb.ID}, "")
	a.commitMailboxShare(w, r, tx, session, id, expiresAt, http.StatusCreated)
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
		respondError(w, http.StatusInternalServerError, "failed to start mailbox share write")
		return
	}
	defer tx.Rollback()
	session, ok := a.requireShareWriteTx(w, r, tx, share.SharedWithUserID)
	if !ok {
		return
	}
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
	if err := a.addMailboxShareAudit(r.Context(), tx, id, mb.ID, user.ID, event, map[string]any{"scope": req.Scope, "allowAttachments": allowAttachments}); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to record mailbox share audit")
		return
	}
	a.addNotification(r.Context(), tx, share.SharedWithUserID, "mailbox_share_updated", "邮箱共享已更新", user.Email+" 更新了 "+mb.Address+" 的共享设置", map[string]any{"shareId": id, "mailboxId": mb.ID}, "")
	if err := checkShareExpiration(expiresAt, a.now()); err != nil {
		badRequest(w, err)
		return
	}
	item, err := a.mailboxShareByIDWith(r.Context(), tx, id, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox share")
		return
	}
	// The database returns IDs in display order. Both lists have unique IDs.
	sameIDs := func(saved, requested []string) bool {
		if len(saved) != len(requested) {
			return false
		}
		ids := make(map[string]bool, len(saved))
		for _, id := range saved {
			ids[id] = true
		}
		for _, id := range requested {
			if !ids[id] {
				return false
			}
		}
		return true
	}
	if !sameIDs(item.FolderIDs, folderIDs) || !sameIDs(item.LabelIDs, labelIDs) {
		respondError(w, http.StatusConflict, "共享范围已变更，请刷新后重试")
		return
	}
	now = a.now().UTC()
	if err := checkShareExpiration(item.ExpiresAt, now); err != nil {
		badRequest(w, err)
		return
	}
	item.Status = mailboxShareStatus(item, now)
	if a.commitSessionWrite(w, tx, session, "failed to update mailbox share") {
		respondJSON(w, http.StatusOK, item)
	}
}

// A reviewed version protects the time between showing a confirmation and
// receiving DELETE. The UPDATE still checks for changes after this read.
func checkShareRemoval(w http.ResponseWriter, r *http.Request, share *MailboxShare, err error) bool {
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "mailbox share not found")
		return false
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox share")
		return false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["version"]) > 1 {
		badRequest(w, errors.New("invalid share version"))
		return false
	}
	if !q.Has("version") {
		return true
	}
	version, err := strconv.Atoi(q.Get("version"))
	if err != nil || version < 1 || strconv.Itoa(version) != q.Get("version") {
		badRequest(w, errors.New("invalid share version"))
		return false
	}
	if version != share.Version {
		respondError(w, http.StatusConflict, "共享设置已变更，请刷新后重试")
		return false
	}
	return true
}

func (a *App) handleDeleteMailboxShare(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	share, err := a.mailboxShareByID(r.Context(), id, user.ID)
	if !checkShareRemoval(w, r, share, err) {
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start mailbox share write")
		return
	}
	defer tx.Rollback()
	session, ok := a.requireShareWriteTx(w, r, tx, "")
	if !ok {
		return
	}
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
	if err := a.addMailboxShareAudit(r.Context(), tx, id, share.MailboxID, user.ID, "revoked", nil); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to record mailbox share audit")
		return
	}
	a.addNotification(r.Context(), tx, share.SharedWithUserID, "mailbox_share_revoked", "邮箱共享已撤销", user.Email+" 撤销了 "+share.MailboxAddress+" 的共享", map[string]any{"shareId": id, "mailboxId": share.MailboxID}, "")
	if !a.commitSessionWrite(w, tx, session, "failed to revoke mailbox share") {
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleLeaveMailboxShare(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	share, err := a.mailboxShareForRecipient(r.Context(), id, user.ID)
	if !checkShareRemoval(w, r, share, err) {
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start mailbox share write")
		return
	}
	defer tx.Rollback()
	session, ok := a.requireShareWriteTx(w, r, tx, "")
	if !ok {
		return
	}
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
	if err := a.addMailboxShareAudit(r.Context(), tx, id, share.MailboxID, user.ID, "left", nil); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to record mailbox share audit")
		return
	}
	a.addNotification(r.Context(), tx, share.OwnerUserID, "mailbox_share_left", "接收人已退出共享", user.Email+" 已退出 "+share.MailboxAddress+" 的共享", map[string]any{"shareId": id, "mailboxId": share.MailboxID}, "")
	if !a.commitSessionWrite(w, tx, session, "failed to leave mailbox share") {
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleMailboxShareAudit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	owner := currentUser(r).ID
	params, err := parseAdminListFilters(r, "event", "limit", "cursor")
	if err != nil {
		badRequest(w, err)
		return
	}
	event := params.values.Get("event")
	switch event {
	case "", "created", "updated", "renewed", "revoked", "left", "accessed":
	default:
		badRequest(w, errors.New("invalid share audit event"))
		return
	}
	// Existing clients omit limit and expect the entire timeline.
	page := openAPIResourcePage{filterKey: hashToken(jsonEncode([]string{"shareAudit", owner, id, event}))}
	if params.values.Has("limit") {
		page.limit, err = strconv.Atoi(params.values.Get("limit"))
		if err != nil || page.limit < 1 || page.limit > 100 {
			badRequest(w, errors.New("limit must be between 1 and 100"))
			return
		}
	}
	page, err = page.withCursor(params.values.Get("cursor"))
	if err != nil || page.after.ID != "" && (len(page.after.ID) > 64 || parseTime(page.after.Sort).IsZero() || !strings.HasSuffix(page.after.Sort, "Z")) {
		badRequest(w, errors.New("invalid share audit cursor"))
		return
	}
	// Join to the current owner in the same snapshot. An empty LEFT JOIN
	// distinguishes an empty filtered timeline from an inaccessible share.
	const sortTime = "REPLACE(e.created_at,'Z','')"
	query := `SELECT ms.id,e.id,COALESCE(NULLIF(e.actor_email,''),u.email,''),e.event,e.details_json,e.created_at
  FROM mailbox_shares ms JOIN mailboxes mb ON mb.id=ms.mailbox_id AND mb.user_id=ms.owner_user_id
  LEFT JOIN mailbox_share_audit_events e ON e.share_id=ms.id AND e.mailbox_id=ms.mailbox_id`
	var args []any
	if event != "" {
		query += " AND e.event=?"
		args = append(args, event)
	}
	if page.after.ID != "" {
		query += " AND (" + sortTime + ",e.id)<(?,?)"
		args = append(args, strings.TrimSuffix(page.after.Sort, "Z"), page.after.ID)
	}
	query += " LEFT JOIN users u ON u.id=e.actor_user_id WHERE ms.id=? AND ms.owner_user_id=? ORDER BY " + sortTime + " DESC,e.id DESC"
	args = append(args, id, owner)
	if page.limit > 0 {
		query += " LIMIT ?"
		args = append(args, page.limit+1)
	}
	fail := func() { respondError(w, http.StatusInternalServerError, "failed to load mailbox share audit") }
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		fail()
		return
	}
	defer rows.Close()
	items := []MailboxShareAuditEvent{}
	var found bool
	var next, lastCreated string
	for rows.Next() {
		found = true
		if page.limit > 0 && len(items) == page.limit {
			next = page.nextCursor(lastCreated, items[page.limit-1].ID)
			break
		}
		var item MailboxShareAuditEvent
		var eventID, kind, details, created sql.NullString
		if err := rows.Scan(&item.ShareID, &eventID, &item.ActorEmail, &kind, &details, &created); err != nil {
			fail()
			return
		}
		if !eventID.Valid {
			continue
		}
		lastCreated = created.String
		item.ID, item.Event, item.CreatedAt = eventID.String, kind.String, parseTime(lastCreated)
		item.Details = map[string]any{}
		_ = json.Unmarshal([]byte(details.String), &item.Details)
		items = append(items, item)
	}
	if rows.Err() != nil {
		fail()
		return
	}
	if !found {
		respondError(w, http.StatusNotFound, "mailbox share not found")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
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
	a.markNotificationsRead(w, r, []string{strings.TrimSpace(chi.URLParam(r, "id"))})
}

func (a *App) handleReadNotifications(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	a.markNotificationsRead(w, r, req.IDs)
}

// Only acknowledge explicit IDs. Notifications that arrive after the user
// loaded the page stay unread, and retries preserve the first read timestamp.
func (a *App) markNotificationsRead(w http.ResponseWriter, r *http.Request, ids []string) {
	w.Header().Set("Cache-Control", "no-store")
	if len(ids) < 1 || len(ids) > 100 {
		badRequest(w, errors.New("select 1 to 100 notifications"))
		return
	}
	ctx := r.Context()
	userID := currentUser(r).ID
	args := []any{a.now().UTC().Format(time.RFC3339Nano), userID}
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || len(id) > 64 || strings.TrimSpace(id) != id || strings.ContainsRune(id, 0) || seen[id] {
			badRequest(w, errors.New("invalid or duplicate notification ID"))
			return
		}
		seen[id] = true
		args = append(args, id)
	}
	fail := func() { respondError(w, http.StatusInternalServerError, "failed to mark notifications read") }
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		fail()
		return
	}
	defer tx.Rollback()
	scope := "user_id=? AND id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")"
	res, err := tx.ExecContext(ctx, "UPDATE user_notifications SET read_at=? WHERE read_at IS NULL AND "+scope, args...)
	if err != nil {
		fail()
		return
	}
	changed, err := res.RowsAffected()
	if err != nil {
		fail()
		return
	}
	if changed != int64(len(ids)) {
		// A missing or foreign ID rolls back the whole selection. Already read
		// notifications still count as valid members of the requested set.
		var found int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM user_notifications WHERE read_at IS NOT NULL AND "+scope, args[1:]...).Scan(&found); err != nil {
			fail()
			return
		}
		if found != len(ids) {
			respondError(w, http.StatusNotFound, "notification not found")
			return
		}
	}
	var unreadCount int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM user_notifications WHERE user_id=? AND read_at IS NULL", userID).Scan(&unreadCount); err != nil {
		fail()
		return
	}
	if err := tx.Commit(); err != nil {
		fail()
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "updated": changed, "unreadCount": unreadCount})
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
		ms.id,ms.scope,ms.include_starred,ms.allow_attachments,u.email,ms.version,ms.last_accessed_at
		FROM mailbox_shares ms JOIN mailboxes mb ON mb.id=ms.mailbox_id JOIN domains d ON d.id=mb.domain_id JOIN users u ON u.id=mb.user_id
		WHERE ms.mailbox_id=? AND ms.shared_with_user_id=? AND ms.owner_user_id=mb.user_id
		AND ms.revoked_at IS NULL AND ms.left_at IS NULL AND (ms.expires_at IS NULL OR ms.expires_at>?) AND mb.status='active' AND d.status='active'
		AND u.disabled=0`, mailboxID, user.ID, queueTimestamp(a.now()))
	var mb Mailbox
	var created, shareID, scope, sharedBy string
	var version int64
	var lastAccess sql.NullString
	var includeStarred, allowAttachments bool
	if err := row.Scan(&mb.ID, &mb.UserID, &mb.DomainID, &mb.LocalPart, &mb.Address, &mb.DisplayName, &mb.QuotaMB, &mb.Status, &created,
		&shareID, &scope, &includeStarred, &allowAttachments, &sharedBy, &version, &lastAccess); err != nil {
		return nil, err
	}
	mb.CreatedAt = parseTime(created)
	mb.Access = "read"
	mb.SharedBy = sharedBy
	mb.ShareScope = scope
	mb.ShareIncludesStarred = includeStarred
	mb.ShareAllowsAttachments = allowAttachments
	// Skip the write transaction inside the one-hour reporting window.
	// The conditional write still arbitrates simultaneous readers.
	if !lastAccess.Valid || parseTime(lastAccess.String).Before(a.now().Add(-time.Hour)) {
		if err := a.recordMailboxShareAccess(r.Context(), shareID, mb.ID, user.ID, version); err != nil {
			a.log.Warn("failed to record mailbox share access", "error", err, "share_id", shareID)
		}
	}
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
	return a.mailboxShareByIDWith(ctx, a.db, id, ownerUserID)
}

func (a *App) mailboxShareByIDWith(ctx context.Context, db userQueryer, id, ownerUserID string) (*MailboxShare, error) {
	row := db.QueryRowContext(ctx, mailboxShareSelect+` WHERE ms.id=? AND ms.owner_user_id=? AND ms.owner_user_id=mb.user_id`, id, ownerUserID)
	item, err := scanMailboxShare(row)
	if err != nil {
		return nil, err
	}
	item.Status = mailboxShareStatus(item, a.now().UTC())
	if err := loadMailboxShareScopesWith(ctx, db, []*MailboxShare{item}); err != nil {
		return nil, err
	}
	return item, nil
}

// Materialize the response before releasing the write lock. Reading after
// commit could return a subsequent edit or fail after granting access.
func (a *App) commitMailboxShare(w http.ResponseWriter, r *http.Request, tx *sql.Tx, session lockedSession, id string, deadline *time.Time, status int) {
	item, err := a.mailboxShareByIDWith(r.Context(), tx, id, currentUser(r).ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox share")
		return
	}
	if err := checkShareExpiration(deadline, a.now()); err != nil {
		badRequest(w, err)
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to save mailbox share") {
		return
	}
	respondJSON(w, status, item)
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
	return loadMailboxShareScopesWith(ctx, a.db, items)
}

// Folder and label memberships are independent. UNION ALL keeps them in one
// round trip without multiplying rows. Each ID is bound twice, so chunk long
// lists below the older SQLite limit of 999 parameters within the same snapshot.
func loadMailboxShareScopesWith(ctx context.Context, db dbRowsQueryer, items []*MailboxShare) error {
	for batch := range slices.Chunk(items, 450) {
		if err := loadMailboxShareScopeBatch(ctx, db, batch); err != nil {
			return err
		}
	}
	return nil
}

func loadMailboxShareScopeBatch(ctx context.Context, db dbRowsQueryer, items []*MailboxShare) error {
	byID := make(map[string]*MailboxShare, len(items))
	args := make([]any, 0, 2*len(items))
	for _, item := range items {
		item.FolderIDs, item.FolderNames = []string{}, []string{}
		item.LabelIDs, item.LabelNames = []string{}, []string{}
		byID[item.ID] = item
		args = append(args, item.ID)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(items)), ",")
	rows, err := db.QueryContext(ctx, `SELECT msf.share_id AS share_id,0 AS is_label,f.id AS item_id,f.name AS item_name,f.sort_order AS position_key
        FROM mailbox_share_folders msf JOIN folders f ON f.id=msf.folder_id WHERE msf.share_id IN (`+placeholders+`)
        UNION ALL
        SELECT msl.share_id,1,l.id,l.name,l.sort_order
        FROM mailbox_share_labels msl JOIN mail_labels l ON l.id=msl.label_id WHERE msl.share_id IN (`+placeholders+`)
        ORDER BY share_id,is_label,position_key,item_name,item_id`, append(args, args...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var shareID, id, name string
	var label, position int
	for rows.Next() {
		if err := rows.Scan(&shareID, &label, &id, &name, &position); err != nil {
			return err
		}
		item := byID[shareID]
		if item == nil {
			continue
		}
		if label == 1 {
			item.LabelIDs = append(item.LabelIDs, id)
			item.LabelNames = append(item.LabelNames, name)
		} else {
			item.FolderIDs = append(item.FolderIDs, id)
			item.FolderNames = append(item.FolderNames, name)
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

// A grant and its audit row must commit together. For revoke and leave,
// still attempt to remove access if the database permits the transaction
// to continue after a failed audit insert.
func (a *App) addMailboxShareAudit(ctx context.Context, executor dbExecutor, shareID, mailboxID, actorUserID, event string, details map[string]any) error {
	if details == nil {
		details = map[string]any{}
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return err
	}
	res, err := executor.ExecContext(ctx, `INSERT INTO mailbox_share_audit_events(id,share_id,mailbox_id,actor_user_id,actor_email,event,details_json,created_at)
		VALUES(?,?,?,?,(SELECT email FROM users WHERE id=?),?,?,?)`,
		newID("sha"), shareID, mailboxID, actorUserID, actorUserID, event, string(encoded), queueTimestamp(a.now()))
	if err == nil {
		var n int64
		if n, err = res.RowsAffected(); err == nil && n != 1 {
			err = errors.New("missing mailbox share audit row")
		}
	}
	if err != nil {
		a.log.Warn("failed to record mailbox share audit event", "error", err, "share_id", shareID, "event", event)
	}
	return err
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

// Keep the throttle timestamp and its audit event atomic. A replacement
// grant must not inherit a pending access from the previous version.
func (a *App) recordMailboxShareAccess(ctx context.Context, shareID, mailboxID, actorUserID string, version int64) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := a.now().UTC()
	result, err := tx.ExecContext(ctx, `UPDATE mailbox_shares SET last_accessed_at=?
 WHERE id=? AND mailbox_id=? AND shared_with_user_id=? AND version=?
 AND revoked_at IS NULL AND left_at IS NULL AND (expires_at IS NULL OR expires_at>?)
 AND (last_accessed_at IS NULL OR last_accessed_at<?)`,
		queueTimestamp(now), shareID, mailboxID, actorUserID, version, queueTimestamp(now), queueTimestamp(now.Add(-time.Hour)))
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if err := a.addMailboxShareAudit(ctx, tx, shareID, mailboxID, actorUserID, "accessed", nil); err != nil {
		return err
	}
	return tx.Commit()
}

func expiringShareQuery(driver string) string {
	// 去重键包含到期时间和接收人。续期后应再次通知，已读的同一提醒则保留原状。
	keySQL := `'share-expiring:' || ms.id || ':' || ms.expires_at || ':' || ?`
	if driver == databaseDriverMySQL {
		keySQL = `CONCAT('share-expiring:',ms.id,':',ms.expires_at,':',?)`
	}
	return `SELECT ms.id,ms.mailbox_id,mb.address,ms.expires_at
 FROM mailbox_shares ms JOIN mailboxes mb ON mb.id=ms.mailbox_id AND mb.user_id=ms.owner_user_id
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
	// Release the SQLite read connection before writing. Recheck each share in
	// the insert statement since the mailbox or share may have changed.
	const batchSize = 100
	for len(items) > 0 && ctx.Err() == nil {
		n := min(len(items), batchSize)
		now := a.now().UTC()
		args := make([]any, 0, 8*n+6)
		args = append(args, userID, now.Format(time.RFC3339Nano))
		for _, item := range items[:n] {
			data := jsonEncode(map[string]string{"shareId": item.id, "mailboxId": item.mailboxID, "expiresAt": item.expiresAt})
			key := "share-expiring:" + item.id + ":" + item.expiresAt + ":" + userID
			args = append(args, newID("ntf"), item.id, item.mailboxID, item.address, item.expiresAt, item.address+" 的共享将在 7 天内到期", data, key)
		}
		args = append(args, userID, userID, queueTimestamp(now), queueTimestamp(now.Add(7*24*time.Hour)))
		query := `INSERT INTO user_notifications(id,user_id,type,title,body,data_json,dedupe_key,created_at)
 SELECT candidate.notification_id,?,'mailbox_share_expiring','邮箱共享即将到期',candidate.body,candidate.data_json,candidate.dedupe_key,?
 FROM (SELECT ? AS notification_id,? AS share_id,? AS mailbox_id,? AS address,? AS expires_at,? AS body,? AS data_json,? AS dedupe_key` +
			strings.Repeat(" UNION ALL SELECT ?,?,?,?,?,?,?,?", n-1) + `) AS candidate
 WHERE EXISTS (SELECT 1 FROM mailbox_shares ms JOIN mailboxes mb ON mb.id=ms.mailbox_id AND mb.user_id=ms.owner_user_id
 WHERE ms.id=candidate.share_id AND ms.mailbox_id=candidate.mailbox_id AND mb.address=candidate.address
 AND (ms.owner_user_id=? OR ms.shared_with_user_id=?) AND ms.revoked_at IS NULL AND ms.left_at IS NULL
 AND ms.expires_at=candidate.expires_at AND ms.expires_at>? AND ms.expires_at<=?)`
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
