package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"
)

func (a *App) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	var out struct {
		Users           int64 `json:"users"`
		ActiveUsers     int64 `json:"activeUsers"`
		Domains         int64 `json:"domains"`
		Mailboxes       int64 `json:"mailboxes"`
		ActiveMailboxes int64 `json:"activeMailboxes"`
		Aliases         int64 `json:"aliases"`
		Messages        int64 `json:"messages"`
		UnreadMessages  int64 `json:"unreadMessages"`
		StorageBytes    int64 `json:"storageBytes"`
	}
	ctx := r.Context()
	// 按表合并聚合，避免对 messages 大表连扫 3 遍（总数/未读/容量一次扫描拿齐）。
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN disabled=0 THEN 1 ELSE 0 END),0) FROM users`).Scan(&out.Users, &out.ActiveUsers); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load overview")
		return
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM domains`).Scan(&out.Domains); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load overview")
		return
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN status='active' THEN 1 ELSE 0 END),0) FROM mailboxes`).Scan(&out.Mailboxes, &out.ActiveMailboxes); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load overview")
		return
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM aliases`).Scan(&out.Aliases); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load overview")
		return
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN is_read=0 THEN 1 ELSE 0 END),0), COALESCE(SUM(size_bytes),0) FROM messages`).Scan(&out.Messages, &out.UnreadMessages, &out.StorageBytes); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load overview")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

func (a *App) handleListUsers(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT u.id,u.email,u.display_name,u.role,u.disabled,u.two_factor_enabled,u.created_at,COUNT(mb.id),COALESCE(GROUP_CONCAT(mb.address), '')
		FROM users u LEFT JOIN mailboxes mb ON mb.user_id=u.id
		GROUP BY u.id,u.email,u.display_name,u.role,u.disabled,u.two_factor_enabled,u.created_at
		ORDER BY u.created_at DESC`)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list users")
		return
	}
	defer rows.Close()
	items := []AdminUser{}
	for rows.Next() {
		var item AdminUser
		var disabled, twoFactorEnabled int
		var created, mailboxCSV string
		if err := rows.Scan(&item.ID, &item.Email, &item.DisplayName, &item.Role, &disabled, &twoFactorEnabled, &created, &item.MailboxCount, &mailboxCSV); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan users")
			return
		}
		item.Disabled = intBool(disabled)
		item.TwoFactorEnabled = intBool(twoFactorEnabled)
		item.CreatedAt = parseTime(created)
		item.Mailboxes = splitCSV(mailboxCSV)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list users")
		return
	}
	if err := rows.Close(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list users")
		return
	}
	// 只有 admin.users.view 才需要逐用户的授权明细（权限清单、限额、2FA）。
	// 只被授予 admin.mailboxes.view 的委派账号也能调这个接口（邮箱归属下拉要用），
	// 但不该顺带拿到全站账号的权限矩阵与 2FA 状态。
	if userHasPermission(currentUser(r), PermissionUsersView) {
		// 批量装配权限组/限额/邮箱配额计数，避免每个用户 2 条 SQL 的 N+1。
		if err := a.attachUsersAuthorizationBatch(r.Context(), items); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load user permissions")
			return
		}
	} else {
		// 不泄露「这个账号开了 2FA」这类元数据：字段来自 SQL 直查，不随
		// attachUserAuthorization 走，必须单独清掉。
		for i := range items {
			items[i].TwoFactorEnabled = false
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) requireAdminReauth(w http.ResponseWriter, r *http.Request, password string) bool {
	user := currentUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "登录状态已失效")
		return false
	}
	ip := r.RemoteAddr
	if err := a.beginReauth(r.Context(), user.Email, ip); err != nil {
		if errors.Is(err, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
		} else {
			respondError(w, http.StatusInternalServerError, "failed to check reauthentication")
		}
		return false
	}
	defer a.releaseReauthAttempt(user.Email, ip)
	if err := a.verifyCurrentPassword(r.Context(), user.ID, password); err != nil {
		if recordErr := a.recordReauthFailure(r.Context(), user.Email, ip); errors.Is(recordErr, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			return false
		}
		respondError(w, http.StatusUnauthorized, "当前密码错误")
		return false
	}
	_ = a.clearLoginAccountFailures(r.Context(), user.Email)
	return true
}

func (a *App) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email              string   `json:"email"`
		DisplayName        string   `json:"displayName"`
		Role               string   `json:"role"`
		Password           string   `json:"password"`
		CurrentPassword    string   `json:"currentPassword"`
		Disabled           bool     `json:"disabled"`
		PermissionGroupIDs []string `json:"permissionGroupIds"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if !a.requireAdminReauth(w, r, req.CurrentPassword) {
		return
	}
	actor := currentUser(r)
	email := normalizeEmail(req.Email)
	if email == "" || !strings.Contains(email, "@") {
		badRequest(w, errors.New("invalid email"))
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = email
	}
	if err := validateDisplayText(displayName, 80, false); err != nil {
		badRequest(w, fmt.Errorf("displayName: %w", err))
		return
	}
	role := strings.TrimSpace(req.Role)
	if role == "" {
		role = "user"
	}
	if role != "admin" && role != "user" {
		badRequest(w, errors.New("invalid role"))
		return
	}
	if role == "admin" && (actor == nil || actor.Role != "admin") {
		respondError(w, http.StatusForbidden, "only administrators can create administrator users")
		return
	}
	if err := validatePasswordForAccount(req.Password, email); err != nil {
		badRequest(w, err)
		return
	}
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to hash password")
		return
	}
	id := newID("usr")
	now := a.now().UTC().Format(time.RFC3339Nano)
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(r.Context(), `INSERT INTO users(id,email,display_name,role,password_hash,disabled,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, id, email, displayName, role, string(passwordHash), boolInt(req.Disabled), now, now); err != nil {
		if isUniqueViolation(err) {
			respondError(w, http.StatusConflict, "该邮箱已被注册")
			return
		}
		// 其它错误不回显驱动原文（里面带表名、SQL 片段），只落日志。
		a.log.Warn("failed to create user", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create user")
		return
	}
	permissionGroupIDs := req.PermissionGroupIDs
	if role == "admin" {
		permissionGroupIDs = nil
	}
	if err := a.setUserPermissionGroups(r.Context(), tx, id, permissionGroupIDs, actor); err != nil {
		badRequest(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create user")
		return
	}
	user, err := a.adminUserByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	respondJSON(w, http.StatusCreated, user)
}

func (a *App) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	current := currentUser(r)
	var req struct {
		// 缺省（nil）表示「不动显示名」：列表里的快捷操作只该改它明说的字段，
		// 否则一个管理员点「停用」会把另一个管理员刚改的显示名按旧快照写回去。
		DisplayName *string `json:"displayName"`
		// 缺省（nil）表示「不动角色」：只改显示名/状态的请求不该顺手把角色
		// 重写成默认值 user，否则一次改名就把管理员降级并清空权限组。
		Role               *string   `json:"role"`
		Disabled           *bool     `json:"disabled"`
		PermissionGroupIDs *[]string `json:"permissionGroupIds"`
		CurrentPassword    string    `json:"currentPassword"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	var displayNameOverride *string
	if req.DisplayName != nil {
		trimmed := strings.TrimSpace(*req.DisplayName)
		if trimmed == "" {
			badRequest(w, errors.New("displayName is required"))
			return
		}
		if err := validateDisplayText(trimmed, 80, false); err != nil {
			badRequest(w, fmt.Errorf("displayName: %w", err))
			return
		}
		displayNameOverride = &trimmed
	}
	existing, err := a.userByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusNotFound, "user not found")
		return
	}
	role := existing.Role
	if req.Role != nil {
		role = strings.TrimSpace(*req.Role)
		if role != "admin" && role != "user" {
			badRequest(w, errors.New("invalid role"))
			return
		}
	}
	displayName := existing.DisplayName
	if displayNameOverride != nil {
		displayName = *displayNameOverride
	}
	if current == nil || (current.Role != "admin" && (existing.Role == "admin" || role == "admin")) {
		respondError(w, http.StatusForbidden, "only administrators can modify administrator users")
		return
	}
	// 改显示名、改状态都是账号控制面的一部分，统一按「能不能管理这个账号」判定：
	// 少了这道校验，只有 admin.users.update 的客服可以重命名权限高于自己的账号
	// （前端会带 permissionGroupIds 被下面那条挡住，直接调 API 却成功）。
	if current.ID != id && !a.canAdministerTarget(r, id) {
		respondError(w, http.StatusForbidden, "cannot manage an account with permissions you do not hold")
		return
	}
	disabled := existing.Disabled
	if req.Disabled != nil {
		disabled = *req.Disabled
	}
	if disabled && !existing.Disabled && !a.canAdministerTarget(r, id) {
		respondError(w, http.StatusForbidden, "cannot disable an account with permissions you do not hold")
		return
	}
	// 只在本次由启用改为停用时检查收集目标：已停用的账号改显示名不受影响。
	if disabled && !existing.Disabled {
		if err := a.collectionTargetInUse(r.Context(), "user", id); err != nil {
			respondCollectionGuardError(w, err)
			return
		}
	}
	if a.isDefaultAdminUser(existing) && (role != "admin" || disabled) {
		badRequest(w, errors.New("default administrator must remain an active super administrator"))
		return
	}
	if err := a.ensureAdminRemains(r.Context(), id, role, disabled); err != nil {
		badRequest(w, err)
		return
	}
	// 角色变更（尤其提升为超级管理员）与重置密码、删除用户同级，必须再认证（BUG-025）。
	// 放在受保护账号检查之后：被保护的账号仍先得到 400，而不是密码错误。
	if role != existing.Role {
		if !a.requireAdminReauth(w, r, req.CurrentPassword) {
			return
		}
	}
	// 只有请求显式改了角色或权限组才重算权限：旧条件是「目标现在/曾经是管理员
	// 就重算」，于是管理员改别人的显示名时也会按 permissionGroupIDs 的零值
	// 把权限组清空。
	// 角色只在真的变了才算改动：前端常把当前 role 原样带回来，那种「改名」
	// 不该被当成改权限组（否则委派管理员改同级账号的昵称会被判成越权）。
	roleChanged := req.Role != nil && role != existing.Role
	shouldUpdatePermissionGroups := roleChanged || req.PermissionGroupIDs != nil
	var permissionGroupIDs []string
	if role == "user" {
		if req.PermissionGroupIDs != nil {
			permissionGroupIDs = *req.PermissionGroupIDs
		} else if existing.Role == "user" {
			for _, groupID := range existing.PermissionGroupIDs {
				if isAssignablePermissionGroupID(groupID) {
					permissionGroupIDs = append(permissionGroupIDs, groupID)
				}
			}
		}
	}
	if current != nil && current.ID != id && shouldUpdatePermissionGroups && !a.canAdministerTarget(r, id) {
		respondError(w, http.StatusForbidden, "cannot change permission groups of an account with permissions you do not hold")
		return
	}
	if current != nil && current.ID == id {
		next := *existing
		next.Role = role
		next.Disabled = disabled
		if shouldUpdatePermissionGroups {
			if role == "admin" {
				next.Permissions = allPermissionKeys()
			} else {
				permissions, err := a.effectivePermissionsForUserGroups(r.Context(), nil, permissionGroupIDs)
				if err != nil {
					// 不存在/不可分配的权限组是输入错误，与他改路径一致回 400（BUG-008）。
					if errors.Is(err, errPermissionGroupNotAssignable) || strings.Contains(err.Error(), "permission group not") {
						badRequest(w, err)
						return
					}
					a.respondInternalError(w, err)
					return
				}
				next.Permissions = permissions
			}
		}
		if next.Disabled || !userHasAdminAccess(&next) {
			badRequest(w, errors.New("cannot remove your own admin access"))
			return
		}
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	// 事务内重读当前角色/停用状态：请求没显式改的字段一律沿用库里的值，
	// 免得把并发发生的停用又写回启用（那种情况下面的会话撤销也不会执行）。
	var liveRole string
	var liveDisabled int
	if err := tx.QueryRowContext(r.Context(), `SELECT role,disabled FROM users WHERE id=?`, id).Scan(&liveRole, &liveDisabled); err != nil {
		respondError(w, http.StatusNotFound, "user not found")
		return
	}
	if req.Role == nil {
		role = liveRole
	}
	if req.Disabled == nil {
		disabled = intBool(liveDisabled)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(r.Context(), `UPDATE users SET display_name=?, role=?, disabled=?, updated_at=? WHERE id=?`,
		displayName, role, boolInt(disabled), now, id); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update user")
		return
	}
	// 事务内再检查一次：事务外的预检查看不到并发的另一个降级请求。
	if err := a.ensureAdminRemainsWith(r.Context(), tx, id, role, disabled); err != nil {
		badRequest(w, err)
		return
	}
	// 停用是 containment 动作：不撤销现有会话的话，被停用的账号在管理员
	// 重新启用时，所有旧 Cookie 和 90 天 API token 会一起复活。
	if disabled && !intBool(liveDisabled) {
		if err := revokeUserSessionsTx(r.Context(), tx, id, ""); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to revoke sessions")
			return
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE api_tokens SET disabled=1, token_hash='revoked:'||id, updated_at=? WHERE user_id=? AND token_hash NOT LIKE 'revoked:%'`, now, id); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to revoke API tokens")
			return
		}
		if err := deleteUserTelegramBindingTx(r.Context(), tx, id); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to revoke Telegram binding")
			return
		}
	}
	if shouldUpdatePermissionGroups {
		if err := a.setUserPermissionGroups(r.Context(), tx, id, permissionGroupIDs, current); err != nil {
			badRequest(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update user")
		return
	}
	user, err := a.adminUserByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusNotFound, "user not found")
		return
	}
	respondJSON(w, http.StatusOK, user)
}

func (a *App) handleResetUserPassword(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !a.adminTargetGuard(w, r, id) {
		return
	}
	var req struct {
		Password        string `json:"password"`
		CurrentPassword string `json:"currentPassword"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if !a.requireAdminReauth(w, r, req.CurrentPassword) {
		return
	}
	var targetEmail string
	if err := a.db.QueryRowContext(r.Context(), `SELECT email FROM users WHERE id=?`, id).Scan(&targetEmail); err != nil {
		respondError(w, http.StatusNotFound, "user not found")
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
	res, err := tx.ExecContext(r.Context(), `UPDATE users SET password_hash=?, updated_at=? WHERE id=?`, string(hash), now, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reset password")
		return
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		respondError(w, http.StatusNotFound, "user not found")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE mailboxes SET password_hash=?, updated_at=? WHERE user_id=?`, string(hash), now, id); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox passwords")
		return
	}
	// An administrator reset is typically a response to a compromised account, so every
	// session and API token of the target user is cut off — including any session the
	// administrator's own browser might hold for that user.
	if err := a.containUserAfterAdminResetTx(r.Context(), tx, id, now); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke sessions")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save password")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// adminDeleteReauth 读 DELETE 请求体里的 currentPassword 并要求再认证。
// 删除用户/邮箱是不可逆操作，与创建用户、重置密码同等级：仅凭一个未锁屏的
// 管理员会话就能清空账号和全部邮件，不能只靠 CSRF 兜底。
func (a *App) adminDeleteReauth(w http.ResponseWriter, r *http.Request) bool {
	var req struct {
		CurrentPassword string `json:"currentPassword"`
	}
	// 空 body（老客户端/脚本）按未提供处理：requireAdminReauth 会返回 401。
	_ = decodeJSON(r, &req)
	return a.requireAdminReauth(w, r, req.CurrentPassword)
}

func (a *App) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := a.collectionTargetInUse(r.Context(), "user", id); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	// 先解码请求体并校验当前口令，再拿集合锁：bcrypt 很慢，慢客户端也可能
	// 迟迟不发完 body，不能让这段等待占着全局锁卡住所有集合变更。
	// 但受保护账号的拒绝必须排在校验口令之前：否则管理员会先被要求输口令，
	// 口令不对时还会误报成「当前密码错误」，而删除本来就不该发生。
	if target, err := a.userByID(r.Context(), id); err == nil && a.isDefaultAdminUser(target) {
		badRequest(w, errors.New("default administrator cannot be deleted"))
		return
	}
	if !a.adminDeleteReauth(w, r) {
		return
	}
	a.collectionMu.Lock()
	collectionLocked := true
	defer func() {
		if collectionLocked {
			a.collectionMu.Unlock()
		}
	}()
	current := currentUser(r)
	if current != nil && current.ID == id {
		badRequest(w, errors.New("cannot delete your own user"))
		return
	}
	if target, err := a.userByID(r.Context(), id); err != nil {
		respondError(w, http.StatusNotFound, "user not found")
		return
	} else if a.isDefaultAdminUser(target) {
		badRequest(w, errors.New("default administrator cannot be deleted"))
		return
	} else if !a.canAdministerTarget(r, id) {
		respondError(w, http.StatusForbidden, "cannot delete an account with permissions you do not hold")
		return
	}
	if err := a.ensureAdminRemains(r.Context(), id, "user", true); err != nil {
		badRequest(w, err)
		return
	}
	if err := a.collectionTargetInUse(r.Context(), "user", id); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	// 删用户不能只靠外键级联：messages/attachments 行会消失，但磁盘上的
	// 邮件原文和附件目录没有任何行再指向它们，永远留在服务器上。先把每个
	// 邮箱的邮件文件和 maildir 树清掉，再删用户。
	removeFiles, err := a.purgeUserMailDataRecord(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete user mail data")
		return
	}
	a.collectionMu.Unlock()
	collectionLocked = false
	removeFiles()
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// errMailboxOwnerChanged 表示归属检查通过后邮箱被改派给了别人。
var errMailboxOwnerChanged = errors.New("mailbox owner changed concurrently")

// quarantinedMaildir 记录被挪到隔离路径的 maildir 目录，事务失败时可以放回。
type quarantinedMaildir struct {
	base       string
	quarantine string
}

// quarantineMaildir 在邮箱行仍存在、集合锁仍持有时，把 maildir 目录整体挪到
// maildir 根下的唯一隔离路径。这样同地址的新邮箱只能新建自己的目录，旧文件
// 即使残留也不会被新邮箱导入，更不会被清理回调里的 RemoveAll 连坐删除。
// 目录不存在或挪动失败时返回空的隔离路径：宁可不删，也不能删到新邮箱。
func (a *App) quarantineMaildir(base string) quarantinedMaildir {
	item := quarantinedMaildir{base: base}
	root := strings.TrimSpace(a.config().MaildirRoot)
	if root == "" {
		return item
	}
	cleanRoot := filepath.Clean(root)
	rel, err := filepath.Rel(cleanRoot, filepath.Clean(base))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || !strings.Contains(rel, string(filepath.Separator)) {
		a.log.Warn("refusing to quarantine maildir outside root", "path", base)
		return item
	}
	info, err := os.Lstat(base)
	if err != nil {
		if !os.IsNotExist(err) {
			a.log.Warn("failed to inspect maildir before quarantine", "path", base, "error", err)
		}
		return item
	}
	if !info.IsDir() {
		return item
	}
	dir := filepath.Join(root, ".purged")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		a.log.Warn("failed to prepare maildir quarantine", "path", dir, "error", err)
		return item
	}
	target := filepath.Join(dir, newID("purge"))
	if err := os.Rename(base, target); err != nil {
		a.log.Warn("failed to quarantine maildir", "path", base, "error", err)
		return item
	}
	item.quarantine = target
	return item
}

// restoreQuarantinedMaildirs 在删库事务失败时把隔离目录放回原位。
func (a *App) restoreQuarantinedMaildirs(items []quarantinedMaildir) {
	for _, item := range items {
		if item.quarantine == "" {
			continue
		}
		if _, err := os.Lstat(item.base); err == nil {
			a.log.Warn("maildir path recreated before restore; keeping quarantined copy", "path", item.base, "quarantine", item.quarantine)
			continue
		} else if !os.IsNotExist(err) {
			a.log.Warn("failed to inspect maildir restore target", "path", item.base, "error", err)
			continue
		}
		if err := os.Rename(item.quarantine, item.base); err != nil {
			a.log.Warn("failed to restore quarantined maildir", "path", item.base, "error", err)
		}
	}
}

// removeQuarantinedMaildirs 删除隔离目录；调用方应在释放集合锁后执行。
func (a *App) removeQuarantinedMaildirs(items []quarantinedMaildir) {
	for _, item := range items {
		if item.quarantine == "" {
			continue
		}
		if err := os.RemoveAll(item.quarantine); err != nil {
			a.log.Warn("failed to remove quarantined mailbox directory", "path", item.quarantine, "error", err)
		}
	}
}

// deleteMailboxRecord 先收集文件路径，再删邮箱行（级联清库），最后返回删磁盘的回调。
// 反过来的话 DELETE 失败时邮箱还在、邮件已经没了。调用方可在释放集合锁后再执行回调。
func (a *App) deleteMailboxRecord(ctx context.Context, mailboxID, expectedUserID string) (func(), error) {
	var domain, localPart, ownerID string
	if err := a.db.QueryRowContext(ctx, `SELECT d.name,m.local_part,m.user_id FROM mailboxes m JOIN domains d ON d.id=m.domain_id WHERE m.id=?`, mailboxID).Scan(&domain, &localPart, &ownerID); err != nil {
		return nil, err
	}
	// 守卫在事务外通过后邮箱可能被改派给别的用户：把归属写进 DELETE 条件。
	if expectedUserID != "" && ownerID != expectedUserID {
		return nil, errMailboxOwnerChanged
	}
	type artifact struct {
		id, rawPath string
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id,COALESCE(raw_path,'') FROM messages WHERE mailbox_id=?`, mailboxID)
	if err != nil {
		return nil, err
	}
	artifacts := []artifact{}
	for rows.Next() {
		var item artifact
		if err := rows.Scan(&item.id, &item.rawPath); err != nil {
			rows.Close()
			return nil, err
		}
		artifacts = append(artifacts, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	// 删行前先把目录挪走：此时旧邮箱行还在，同地址不可能已经建出新邮箱；
	// 事务失败再把目录放回，避免出现「邮箱还在、邮件却不见了」。
	base := filepath.Join(strings.TrimSpace(a.config().MaildirRoot), domain, localPart)
	quarantined := a.quarantineMaildir(base)
	committed := false
	defer func() {
		if !committed {
			a.restoreQuarantinedMaildirs([]quarantinedMaildir{quarantined})
		}
	}()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// 这几张表的 mailbox_id 是裸 TEXT、没有外键，删邮箱不会带走它们。留着的话
	// 用户仍能在设置页看到并「管理」指向已删邮箱的签名/规则/拦截条目。
	for _, table := range []string{"mail_signatures", "mail_rules", "blocked_senders", "allowed_senders"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE mailbox_id=?`, mailboxID); err != nil {
			return nil, err
		}
	}
	// 待重试表没有外键，删邮箱/账号（级联）带不走它；留着就是指向不存在
	// 账号的孤儿行，还会被清理任务一直留 30 天。
	if _, err := tx.ExecContext(ctx, `DELETE FROM external_imap_pending_fetches WHERE account_id IN (SELECT id FROM external_imap_accounts WHERE mailbox_id=?)`, mailboxID); err != nil {
		return nil, err
	}
	deleteQuery := `DELETE FROM mailboxes WHERE id=?`
	deleteArgs := []any{mailboxID}
	if expectedUserID != "" {
		deleteQuery = `DELETE FROM mailboxes WHERE id=? AND user_id=?`
		deleteArgs = append(deleteArgs, expectedUserID)
	}
	res, err := tx.ExecContext(ctx, deleteQuery, deleteArgs...)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	committed = true
	return func() {
		for _, item := range artifacts {
			if item.rawPath != "" {
				if ok, err := a.pathIsUnderMaildirRoot(item.rawPath); err == nil && ok {
					if rmErr := os.Remove(item.rawPath); rmErr != nil && !os.IsNotExist(rmErr) {
						a.log.Warn("failed to remove mailbox message file", "path", item.rawPath, "error", rmErr)
					}
				}
			}
			if item.id != "" {
				if rmErr := os.RemoveAll(filepath.Join(strings.TrimSpace(a.config().DataDir), "attachments", item.id)); rmErr != nil {
					a.log.Warn("failed to remove mailbox attachments", "message", item.id, "error", rmErr)
				}
			}
		}
		a.removeQuarantinedMaildirs([]quarantinedMaildir{quarantined})
	}, nil
}

// purgeUserMailDataRecord 删除用户及其邮件库记录，返回释放集合锁后再执行的文件清理回调。
func (a *App) purgeUserMailDataRecord(ctx context.Context, userID string) (func(), error) {
	type mailboxPath struct {
		id, domain, localPart string
	}
	type messageArtifact struct {
		id, rawPath string
	}
	rows, err := a.db.QueryContext(ctx, `SELECT m.id,d.name,m.local_part FROM mailboxes m JOIN domains d ON d.id=m.domain_id WHERE m.user_id=?`, userID)
	if err != nil {
		return nil, err
	}
	mailboxes := []mailboxPath{}
	for rows.Next() {
		var item mailboxPath
		if err := rows.Scan(&item.id, &item.domain, &item.localPart); err != nil {
			rows.Close()
			return nil, err
		}
		mailboxes = append(mailboxes, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	artifacts := []messageArtifact{}
	for _, mb := range mailboxes {
		msgRows, err := a.db.QueryContext(ctx, `SELECT id,COALESCE(raw_path,'') FROM messages WHERE mailbox_id=?`, mb.id)
		if err != nil {
			return nil, err
		}
		for msgRows.Next() {
			var item messageArtifact
			if err := msgRows.Scan(&item.id, &item.rawPath); err != nil {
				msgRows.Close()
				return nil, err
			}
			artifacts = append(artifacts, item)
		}
		if err := msgRows.Err(); err != nil {
			msgRows.Close()
			return nil, err
		}
		msgRows.Close()
	}
	// 删用户前先把每个 mailbox 目录挪到唯一隔离路径：此时这些邮箱行还在，
	// 同地址的新邮箱无法提前占住旧目录；事务失败时再整体放回。
	quarantined := make([]quarantinedMaildir, 0, len(mailboxes))
	for _, mb := range mailboxes {
		base := filepath.Join(strings.TrimSpace(a.config().MaildirRoot), mb.domain, mb.localPart)
		quarantined = append(quarantined, a.quarantineMaildir(base))
	}
	committed := false
	defer func() {
		if !committed {
			a.restoreQuarantinedMaildirs(quarantined)
		}
	}()
	// 先删用户（外键级联清库），成功后再删磁盘。反过来一旦 DELETE 失败，
	// 账号还在但邮件已被清空，用户看到的是一个空邮箱。
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM external_imap_pending_fetches WHERE account_id IN (SELECT id FROM external_imap_accounts WHERE user_id=?)`, userID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id=?`, userID); err != nil {
		return nil, err
	}
	// 偏好与转发验证状态挂在 system_settings 的 `<前缀><userID>:` 键上，用户删了
	// 也不会被外键带走；不清理会一直留在库里（换同名 id 时会复活）。
	keyColumn := keyColumnSQL(databaseDriverSQLite)
	if _, err := tx.ExecContext(ctx, `DELETE FROM system_settings WHERE `+keyColumn+` LIKE ? OR `+keyColumn+` LIKE ?`,
		"userPreference:"+userID+":%", forwardAddressSettingPrefix+userID+":%"); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	committed = true
	return func() {
		if path := a.avatarPath(userID); path != "" {
			if rmErr := os.Remove(path); rmErr != nil && !os.IsNotExist(rmErr) {
				a.log.Warn("failed to remove purged avatar", "path", path, "error", rmErr)
			}
		}
		for _, item := range artifacts {
			if item.rawPath != "" {
				if ok, err := a.pathIsUnderMaildirRoot(item.rawPath); err == nil && ok {
					if rmErr := os.Remove(item.rawPath); rmErr != nil && !os.IsNotExist(rmErr) {
						a.log.Warn("failed to remove purged message file", "path", item.rawPath, "error", rmErr)
					}
				}
			}
			if item.id != "" {
				if rmErr := os.RemoveAll(filepath.Join(strings.TrimSpace(a.config().DataDir), "attachments", item.id)); rmErr != nil {
					a.log.Warn("failed to remove purged attachments", "message", item.id, "error", rmErr)
				}
			}
		}
		a.removeQuarantinedMaildirs(quarantined)
	}, nil
}

func (a *App) handleListDomains(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,name,status,dkim_selector,dkim_public_key,dns_status,dns_checked_at,created_at FROM domains ORDER BY name`)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list domains")
		return
	}
	defer rows.Close()
	items := []Domain{}
	for rows.Next() {
		var d Domain
		var checked sql.NullString
		var created string
		if err := rows.Scan(&d.ID, &d.Name, &d.Status, &d.DKIMSelector, &d.DKIMPublicKey, &d.DNSStatus, &checked, &created); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan domains")
			return
		}
		d.DNSCheckedAt = nullableTime(checked)
		d.CreatedAt = parseTime(created)
		items = append(items, d)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list domains")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleCreateDomain(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	id, err := a.createDomainTx(r.Context(), nil, req.Name)
	if err != nil {
		badRequest(w, err)
		return
	}
	d, err := a.domainByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load domain")
		return
	}
	respondJSON(w, http.StatusCreated, d)
}

func (a *App) handleUpdateDomain(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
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
	if status != "active" {
		if err := a.collectionTargetInUse(r.Context(), "domain", id); err != nil {
			respondCollectionGuardError(w, err)
			return
		}
	}
	res, err := a.db.ExecContext(r.Context(), `UPDATE domains SET status=?, updated_at=? WHERE id=?`,
		status, a.now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update domain")
		return
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		respondError(w, http.StatusNotFound, "domain not found")
		return
	}
	d, err := a.domainByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load domain")
		return
	}
	respondJSON(w, http.StatusOK, d)
}

func (a *App) handleDeleteDomain(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := a.collectionTargetInUse(r.Context(), "domain", id); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	var count int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM mailboxes WHERE domain_id=?`, id).Scan(&count); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to check domain")
		return
	}
	if count > 0 {
		badRequest(w, errors.New("domain still has mailboxes"))
		return
	}
	res, err := a.db.ExecContext(r.Context(), `DELETE FROM domains WHERE id=?`, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete domain")
		return
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		respondError(w, http.StatusNotFound, "domain not found")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleListMailboxes(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT mb.id,mb.user_id,u.email,mb.domain_id,mb.local_part,mb.address,mb.display_name,mb.quota_mb,mb.status,mb.created_at
		FROM mailboxes mb JOIN users u ON u.id=mb.user_id ORDER BY mb.address`)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list mailboxes")
		return
	}
	defer rows.Close()
	items := []Mailbox{}
	for rows.Next() {
		var m Mailbox
		var created string
		if err := rows.Scan(&m.ID, &m.UserID, &m.UserEmail, &m.DomainID, &m.LocalPart, &m.Address, &m.DisplayName, &m.QuotaMB, &m.Status, &created); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan mailboxes")
			return
		}
		m.CreatedAt = parseTime(created)
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list mailboxes")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleCreateMailbox(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DomainID    string `json:"domainId"`
		LocalPart   string `json:"localPart"`
		DisplayName string `json:"displayName"`
		// Retained for older clients; credentials and role always come from userId.
		Password   string `json:"password"`
		QuotaMB    *int   `json:"quotaMb"`
		Role       string `json:"role"`
		OwnerEmail string `json:"ownerEmail"`
		UserID     string `json:"userId"`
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
	userID := strings.TrimSpace(req.UserID)
	if userID == "" {
		badRequest(w, errors.New("请选择已启用的所属用户"))
		return
	}
	domain, err := a.domainByID(r.Context(), req.DomainID)
	if err != nil {
		respondError(w, http.StatusNotFound, "domain not found")
		return
	}
	local, err := requireCleanLocalPart(req.LocalPart)
	if err != nil {
		badRequest(w, err)
		return
	}
	// 省略 = 默认 1024；显式 0 = 不限（前端表单标注的「0 为不限」）。
	quotaMB := 1024
	if req.QuotaMB != nil {
		if *req.QuotaMB < 0 {
			badRequest(w, errors.New("quotaMb must not be negative"))
			return
		}
		quotaMB = *req.QuotaMB
	}
	address := local + "@" + domain.Name
	// 别名创建/更新路由由 collectionMutationLock 串行化；建邮箱必须拿同一把
	// 锁，否则下面的 COUNT 与 INSERT 之间能插进一个同址别名，造成同一地址
	// 既是邮箱又是别名（重复投递，并可用该地址伪造 From）。
	a.collectionMu.Lock()
	defer a.collectionMu.Unlock()
	// 反向检查：地址已被某个别名当来源时也不能建邮箱——入站会先投邮箱再展开
	// 同名别名（一封信投两份），且别名主人能拿这个地址当 From 发信。
	var aliasSourceCount int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM aliases WHERE LOWER(source)=?`, strings.ToLower(address)).Scan(&aliasSourceCount); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to validate mailbox address")
		return
	}
	if aliasSourceCount > 0 {
		respondError(w, http.StatusConflict, "该地址已被现有别名使用，请先删除该别名")
		return
	}
	// 委派管理员不能把超管的邮箱地址删掉再建到自己名下；创建同样要过 dominance。
	if !a.adminTargetGuard(w, r, userID) {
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

	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	var passwordHash string
	var disabled int
	if err := tx.QueryRowContext(r.Context(), `SELECT disabled,password_hash FROM users WHERE id=?`, userID).Scan(&disabled, &passwordHash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "owner user not found")
		} else {
			respondError(w, http.StatusInternalServerError, "failed to load owner user")
		}
		return
	}
	if intBool(disabled) {
		badRequest(w, errors.New("owner user is disabled"))
		return
	}
	// Administrators may deliberately exceed a user's mailbox quota, so no limit
	// is enforced here. The creation is still counted against the user's total.
	// Existing owners keep their password and role; new mailboxes inherit the hash.
	mailboxID, err := a.createMailboxWithPasswordHashTx(r.Context(), tx, userID, req.DomainID, local, displayName, passwordHash, quotaMB, "active", nil)
	if err != nil {
		badRequest(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create mailbox")
		return
	}
	m, err := a.mailboxByID(r.Context(), mailboxID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox")
		return
	}
	respondJSON(w, http.StatusCreated, m)
}

func (a *App) handleUpdateMailbox(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	// 部分更新：只改请求里出现的字段。以前省略 quotaMb/status 会被写回 1024/active，
	// 省略 userId 直接 400——「只改显示名」会把停用邮箱重新启用、把配额重置。
	var req struct {
		DisplayName *string `json:"displayName"`
		QuotaMB     *int    `json:"quotaMb"`
		Status      *string `json:"status"`
		UserID      *string `json:"userId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	// 请求体解码放在锁外：慢客户端不能一边发 body 一边占着全局集合锁。
	a.collectionMu.Lock()
	collectionLocked := true
	defer func() {
		if collectionLocked {
			a.collectionMu.Unlock()
		}
	}()
	existingMailbox, checkErr := a.mailboxByID(r.Context(), id)
	if checkErr != nil {
		respondError(w, 404, "mailbox not found")
		return
	}
	displayName := existingMailbox.DisplayName
	if req.DisplayName != nil {
		displayName = strings.TrimSpace(*req.DisplayName)
		if displayName == "" {
			badRequest(w, errors.New("displayName is required"))
			return
		}
		if err := validateDisplayText(displayName, 80, false); err != nil {
			badRequest(w, fmt.Errorf("displayName: %w", err))
			return
		}
	}
	quotaMB := existingMailbox.QuotaMB
	if req.QuotaMB != nil {
		// 0 = 不限（配额校验与 Dovecot 的 0M 都按「不限额」解释）。以前只接受
		// >0，管理员把配额改成 0 时接口 200、库里没变，界面却显示已保存。
		if *req.QuotaMB < 0 {
			badRequest(w, errors.New("quotaMb must not be negative"))
			return
		}
		quotaMB = *req.QuotaMB
	}
	status := existingMailbox.Status
	if req.Status != nil {
		status = strings.TrimSpace(*req.Status)
		if status != "active" && status != "disabled" {
			badRequest(w, errors.New("invalid status"))
			return
		}
	}
	userID := existingMailbox.UserID
	if req.UserID != nil {
		userID = strings.TrimSpace(*req.UserID)
		if userID == "" {
			badRequest(w, errors.New("userId is required"))
			return
		}
	}
	// 只有换归属时才要求新主人处于启用状态。主人被停用后，超管仍要能改这个
	// 邮箱的显示名/配额/状态；以前无条件拒绝，连改名都返回 400。
	if userID != existingMailbox.UserID {
		var disabled int
		if err := a.db.QueryRowContext(r.Context(), `SELECT disabled FROM users WHERE id=?`, userID).Scan(&disabled); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				respondError(w, http.StatusNotFound, "owner user not found")
			} else {
				respondError(w, http.StatusInternalServerError, "failed to load owner user")
			}
			return
		}
		if intBool(disabled) {
			badRequest(w, errors.New("owner user is disabled"))
			return
		}
	}
	if !a.adminTargetGuard(w, r, existingMailbox.UserID) {
		return
	}
	if userID != existingMailbox.UserID && !a.canAdministerTarget(r, userID) {
		respondError(w, http.StatusForbidden, "cannot manage an account with permissions you do not hold")
		return
	}
	if userID != existingMailbox.UserID && !a.mailboxReassignAllowed(r, existingMailbox.UserID, userID) {
		respondError(w, http.StatusForbidden, "cannot reassign this mailbox")
		return
	}
	if status != "active" || userID != existingMailbox.UserID {
		if err := a.collectionTargetInUse(r.Context(), "mailbox", id); err != nil {
			respondCollectionGuardError(w, err)
			return
		}
	}
	// 换了主人就把邮箱密码换掉：mailboxes.password_hash 是 SMTP/IMAP 认证用的，
	// 不换的话前主人还能用这个地址继续发信、读信。
	stamp := queueTimestamp(a.now())
	query := `UPDATE mailboxes SET user_id=?,display_name=?,quota_mb=?,status=?,updated_at=? WHERE id=?`
	args := []any{userID, displayName, quotaMB, status, stamp, id}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox")
		return
	}
	defer tx.Rollback()
	if userID != existingMailbox.UserID {
		// 新主人要能立刻用这个地址认证：mailboxes.password_hash 必须和
		// 新主人的登录口令一致。以前写 randomToken() 会把新旧主人都锁在门外。
		var ownerHash string
		if err := tx.QueryRowContext(r.Context(), `SELECT password_hash FROM users WHERE id=?`, userID).Scan(&ownerHash); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load mailbox owner")
			return
		}
		query = `UPDATE mailboxes SET user_id=?,display_name=?,quota_mb=?,status=?,password_hash=?,updated_at=? WHERE id=?`
		args = []any{userID, displayName, quotaMB, status, ownerHash, stamp, id}
	}
	res, err := tx.ExecContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox")
		return
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	var detached detachedMailboxFiles
	if userID != existingMailbox.UserID {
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
	m, err := a.mailboxByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox")
		return
	}
	a.collectionMu.Unlock()
	collectionLocked = false
	a.removeDetachedMailboxFiles(detached)
	respondJSON(w, http.StatusOK, m)
}

func (a *App) handleDeleteMailbox(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := a.collectionTargetInUse(r.Context(), "mailbox", id); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	// 解码 DELETE body 与 bcrypt 校验放在集合锁之外；锁只保护归属校验、
	// 行删除与 maildir 隔离，慢客户端不能借此阻塞全部集合变更。
	if !a.adminDeleteReauth(w, r) {
		return
	}
	a.collectionMu.Lock()
	collectionLocked := true
	defer func() {
		if collectionLocked {
			a.collectionMu.Unlock()
		}
	}()
	current := currentUser(r)
	var owner string
	if err := a.db.QueryRowContext(r.Context(), `SELECT user_id FROM mailboxes WHERE id=?`, id).Scan(&owner); err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	if !a.adminTargetGuard(w, r, owner) {
		return
	}
	var count int
	if current != nil && owner == current.ID {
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
	removeFiles, err := a.deleteMailboxRecord(r.Context(), id, "")
	if err != nil {
		if errors.Is(err, errNotFound) {
			respondError(w, http.StatusNotFound, "mailbox not found")
			return
		}
		a.log.Warn("failed to delete mailbox", "mailbox", id, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to delete mailbox")
		return
	}
	a.collectionMu.Unlock()
	collectionLocked = false
	removeFiles()
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleListAliases(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,domain_id,source,destination,enabled,created_at FROM aliases ORDER BY source`)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list aliases")
		return
	}
	defer rows.Close()
	items := []Alias{}
	for rows.Next() {
		var item Alias
		var enabled int
		var created string
		if err := rows.Scan(&item.ID, &item.DomainID, &item.Source, &item.Destination, &enabled, &created); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan aliases")
			return
		}
		item.Enabled = intBool(enabled)
		item.CreatedAt = parseTime(created)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list aliases")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

const adminMessagesPageSize = 50

// adminFolderSelectionMatches 判断某文件夹行是否属于管理端「全部邮件」里选中的
// 文件夹。系统文件夹（Inbox/Sent/Archive/Spam/Trash…）还要覆盖外部 IMAP 的
// 镜像文件夹：「外部 · Gmail · 收件箱」这类名字永远不等于「收件箱」，只按名字
// 比较会让管理员筛「收件箱」时看不到所有外部导入的邮件，也不报错。
func adminFolderSelectionMatches(folderName, selection string) bool {
	folderName = strings.TrimSpace(folderName)
	selection = strings.TrimSpace(selection)
	if folderName == "" || selection == "" {
		return false
	}
	if strings.EqualFold(folderName, selection) {
		return true
	}
	// 只把本产品命名的镜像文件夹（「外部 · 账号 · 名字」）按角色归类；用户
	// 自建的「账单 · 已删除邮件」不在这里被误当成回收站。
	if !strings.HasPrefix(folderName, "外部 · ") {
		return false
	}
	leaf, ok := externalIMAPMirrorFolderLeaf(folderName)
	if !ok {
		return false
	}
	role := normalizeExternalIMAPFolderName(leaf)
	switch strings.ToLower(selection) {
	case "inbox", "sent", "drafts", "archive", "spam", "trash":
		return strings.EqualFold(role, selection)
	}
	return false
}

// adminMessageFolderIDs 把管理端消息列表的文件夹筛选解析成 folder_id 列表。
// mailboxID 为空/全部时不限邮箱；系统角色名会展开到该邮箱的全部镜像文件夹。
func (a *App) adminMessageFolderIDs(ctx context.Context, mailboxID, folder string) ([]string, error) {
	query := `SELECT id,name FROM folders`
	args := []any{}
	if mailboxID != "" && mailboxID != "all" && mailboxID != "unregistered" {
		query += ` WHERE mailbox_id=?`
		args = append(args, mailboxID)
	}
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		if adminFolderSelectionMatches(name, folder) {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func (a *App) handleAdminMessages(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	mailboxID := strings.TrimSpace(r.URL.Query().Get("mailboxId"))
	folder := strings.TrimSpace(r.URL.Query().Get("folder"))
	cursorReceivedAt, cursorID, offset, err := parseMessageListCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		badRequest(w, err)
		return
	}
	limit := adminMessagesPageSize

	where := []string{"1=1"}
	args := []any{}
	if mailboxID == "unregistered" {
		where = append(where, "m.mailbox_id IS NULL")
	} else if mailboxID != "" && mailboxID != "all" {
		where = append(where, "m.mailbox_id=?")
		args = append(args, mailboxID)
	}
	if folder != "" && folder != "all" {
		if strings.EqualFold(folder, "Unregistered") {
			where = append(where, "m.mailbox_id IS NULL")
		} else {
			// 外部 IMAP 的镜像文件夹叫「外部 · Gmail · 收件箱」，按名字直接比较
			// 选「收件箱」永远 0 行。这里先把目标文件夹解析成 id 列表（系统
			// 文件夹 + 对应角色的镜像文件夹），再按 folder_id 过滤。
			folderIDs, err := a.adminMessageFolderIDs(r.Context(), mailboxID, folder)
			if err != nil {
				respondError(w, http.StatusInternalServerError, "failed to resolve folder filter")
				return
			}
			if len(folderIDs) == 0 {
				where = append(where, "1=0")
			} else {
				placeholders := strings.TrimSuffix(strings.Repeat("?,", len(folderIDs)), ",")
				where = append(where, "m.folder_id IN ("+placeholders+")")
				for _, id := range folderIDs {
					args = append(args, id)
				}
			}
		}
	}
	if q != "" {
		if err := validateMessageSearchQuery(q); err != nil {
			badRequest(w, err)
			return
		}
		if a.canUseMessageFTS(q) {
			where = append(where, "(m.id IN (SELECT id FROM messages WHERE rowid IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?) UNION SELECT sa.message_id FROM attachments sa WHERE LOWER(sa.filename) LIKE LOWER(?) ESCAPE '\\') OR LOWER(mb.address) LIKE LOWER(?) ESCAPE '\\' OR LOWER(u.email) LIKE LOWER(?) ESCAPE '\\')")
			like := "%" + escapeLike(q) + "%"
			args = append(args, messageFTSLiteralQuery(q, adminSearchColumns), like, like, like)
		} else {
			where = append(where, "(LOWER(m.subject) LIKE LOWER(?) ESCAPE '\\' OR LOWER(m.from_addr) LIKE LOWER(?) ESCAPE '\\' OR LOWER(m.from_name) LIKE LOWER(?) ESCAPE '\\' OR LOWER(m.to_addrs) LIKE LOWER(?) ESCAPE '\\' OR LOWER(m.cc_addrs) LIKE LOWER(?) ESCAPE '\\' OR LOWER(m.bcc_addrs) LIKE LOWER(?) ESCAPE '\\' OR LOWER(m.recipient_addr) LIKE LOWER(?) ESCAPE '\\' OR LOWER(m.snippet) LIKE LOWER(?) ESCAPE '\\' OR LOWER(m.body_text) LIKE LOWER(?) ESCAPE '\\' OR EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND LOWER(sa.filename) LIKE LOWER(?) ESCAPE '\\') OR LOWER(mb.address) LIKE LOWER(?) ESCAPE '\\' OR LOWER(u.email) LIKE LOWER(?) ESCAPE '\\')")
			like := "%" + escapeLike(q) + "%"
			args = append(args, like, like, like, like, like, like, like, like, like, like, like, like)
		}
	}
	if cursorReceivedAt != "" {
		where = append(where, "(m.received_at,m.id) < (?,?)")
		args = append(args, cursorReceivedAt, cursorID)
	}
	args = append(args, limit+1)

	query := `SELECT m.id,COALESCE(m.mailbox_id,''),COALESCE(mb.address,''),COALESCE(u.email,''),COALESCE(m.recipient_addr,''),COALESCE(m.folder_id,''),COALESCE(f.name,'Unregistered'),m.message_uid,m.imap_uid,m.imap_modseq,m.message_id,m.subject,m.from_addr,COALESCE(m.from_name,''),m.to_addrs,m.cc_addrs,m.bcc_addrs,m.sent_at,m.received_at,m.snippet,m.is_read,m.is_starred,m.has_attachments,m.size_bytes
		FROM messages m
		LEFT JOIN folders f ON f.id=m.folder_id
		LEFT JOIN mailboxes mb ON mb.id=m.mailbox_id
		LEFT JOIN users u ON u.id=mb.user_id
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY m.received_at DESC,m.id DESC LIMIT ?`
	if offset > 0 {
		query += ` OFFSET ?`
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
		msg, err := scanAdminMessageSummary(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan messages")
			return
		}
		items = append(items, msg)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load messages")
		return
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next = encodeMessageListCursor(last.ReceivedAt, last.ID)
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
}

func (a *App) handleAdminMessage(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	msg, err := a.messageByID(r.Context(), id, true)
	if err != nil {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	if err := a.db.QueryRowContext(r.Context(), `SELECT COALESCE(mb.address,''),COALESCE(u.email,''),COALESCE(m.recipient_addr,'')
		FROM messages m
		LEFT JOIN mailboxes mb ON mb.id=m.mailbox_id
		LEFT JOIN users u ON u.id=mb.user_id
		WHERE m.id=?`, id).Scan(&msg.MailboxAddress, &msg.OwnerEmail, &msg.RecipientAddr); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load message owner")
		return
	}
	respondJSON(w, http.StatusOK, msg)
}

const adminSendAuditPageSize = 50

func (a *App) handleAdminSendAudit(w http.ResponseWriter, r *http.Request) {
	mailboxID := strings.TrimSpace(r.URL.Query().Get("mailboxId"))
	messageID := strings.TrimSpace(r.URL.Query().Get("messageId"))
	event := strings.TrimSpace(r.URL.Query().Get("event"))
	from, err := adminAuditTimeParam(r.URL.Query().Get("from"), false)
	if err != nil {
		badRequest(w, err)
		return
	}
	to, err := adminAuditTimeParam(r.URL.Query().Get("to"), true)
	if err != nil {
		badRequest(w, err)
		return
	}
	cursorCreatedAt, cursorID, offset, err := parseSendQueueCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		badRequest(w, err)
		return
	}
	limit := adminSendAuditPageSize

	where := []string{"1=1"}
	args := []any{}
	if mailboxID != "" && mailboxID != "all" {
		where = append(where, "sae.mailbox_id=?")
		args = append(args, mailboxID)
	}
	if messageID != "" {
		where = append(where, "(sq.message_id=? OR m.message_id=? OR sae.sent_message_id=?)")
		args = append(args, messageID, messageID, messageID)
	}
	if event != "" && event != "all" {
		if !isSendAuditEvent(event) {
			badRequest(w, errors.New("invalid event"))
			return
		}
		where = append(where, "sae.event=?")
		args = append(args, event)
	}
	if from != "" {
		where = append(where, "sae.created_at>=?")
		args = append(args, from)
	}
	if to != "" {
		where = append(where, "sae.created_at<=?")
		args = append(args, to)
	}
	if cursorCreatedAt != "" {
		where = append(where, "(sae.created_at,sae.id) < (?,?)")
		args = append(args, cursorCreatedAt, cursorID)
	}
	args = append(args, limit+1)

	query := `SELECT sae.id,sae.queue_id,sae.mailbox_id,COALESCE(mb.address,''),sae.sent_message_id,COALESCE(sq.message_id,m.message_id,''),sae.source,sae.event,sae.status,sae.mail_from,sae.header_from,sae.recipients_json,sae.error,sae.created_at
		FROM send_audit_events sae
		LEFT JOIN mailboxes mb ON mb.id=sae.mailbox_id
		LEFT JOIN send_queue sq ON sq.id=sae.queue_id
		LEFT JOIN messages m ON m.id=sae.sent_message_id
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY sae.created_at DESC,sae.id DESC LIMIT ?`
	if offset > 0 {
		query += ` OFFSET ?`
		args = append(args, offset)
	}
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send audit")
		return
	}
	defer rows.Close()
	items := []SendAuditEvent{}
	for rows.Next() {
		var item SendAuditEvent
		var recipientsJSON, createdAt string
		if err := rows.Scan(&item.ID, &item.QueueID, &item.MailboxID, &item.MailboxAddress, &item.SentMessageID, &item.MessageID, &item.Source, &item.Event, &item.Status, &item.MailFrom, &item.HeaderFrom, &recipientsJSON, &item.Error, &createdAt); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan send audit")
			return
		}
		item.Recipients = jsonDecodeSlice(recipientsJSON)
		item.CreatedAt = parseTime(createdAt)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send audit")
		return
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next = encodeSendQueueCursor(last.CreatedAt, last.ID)
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
}

func adminAuditTimeParam(value string, endOfDay bool) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return t.UTC().Format(time.RFC3339Nano), nil
	}
	if t, err := time.Parse("2006-01-02", value); err == nil {
		if endOfDay {
			t = t.Add(24*time.Hour - time.Nanosecond)
		}
		return t.UTC().Format(time.RFC3339Nano), nil
	}
	return "", errors.New("invalid time filter")
}

func isSendAuditEvent(event string) bool {
	switch event {
	case sendAuditAccepted, sendAuditQueued, sendAuditRetry, sendAuditDelivered, sendAuditFailed, sendAuditCanceled:
		return true
	default:
		return false
	}
}

var errAliasSourceIsMailbox = errors.New("该地址已经是现有邮箱，不能作为别名来源")

// 别名来源不能与现有邮箱地址重合：入站 localRecipientTargets 命中邮箱后仍会
// 展开同名别名，一封信会投两份；出站 authorizedSender 还允许「来源别名 ->
// 我的邮箱」的主人用该来源作为 From，等于可冒用任意现有邮箱地址发信。
func (a *App) validateAliasSource(ctx context.Context, source string) error {
	var count int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mailboxes WHERE LOWER(address)=?`, normalizeEmail(source)).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return errAliasSourceIsMailbox
	}
	return nil
}

func (a *App) handleCreateAlias(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DomainID    string `json:"domainId"`
		Source      string `json:"source"`
		Destination string `json:"destination"`
		Enabled     *bool  `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	domain, err := a.domainByID(r.Context(), req.DomainID)
	if err != nil {
		respondError(w, http.StatusNotFound, "domain not found")
		return
	}
	source, sourceErr := normalizeEmailStrict(req.Source)
	if sourceErr != nil {
		badRequest(w, errors.New("invalid alias"))
		return
	}
	if !strings.Contains(source, "@") {
		local := normalizeLocalPart(source)
		if local != source {
			badRequest(w, errors.New("invalid alias"))
			return
		}
		source = local + "@" + domain.Name
	}
	destination := normalizeEmail(req.Destination)
	if source == "" || !strings.HasSuffix(source, "@"+domain.Name) || destination == "" || !strings.Contains(destination, "@") {
		badRequest(w, errors.New("invalid alias"))
		return
	}
	// 空 local part 会拼出 "@domain" 这种永不匹配任何收件地址的别名。
	if localPart, _, found := strings.Cut(source, "@"); !found || strings.TrimSpace(localPart) == "" {
		badRequest(w, errors.New("invalid alias"))
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if err := a.collectionAliasAllowed(r.Context(), source, destination, enabled); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	if err := a.validateAliasSource(r.Context(), source); err != nil {
		if errors.Is(err, errAliasSourceIsMailbox) {
			respondError(w, http.StatusConflict, err.Error())
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to validate alias")
		return
	}
	id := newID("als")
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err = a.db.ExecContext(r.Context(), `INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
		id, req.DomainID, source, destination, boolInt(enabled), now, now)
	if err != nil {
		badRequest(w, err)
		return
	}
	respondJSON(w, http.StatusCreated, Alias{ID: id, DomainID: req.DomainID, Source: source, Destination: destination, Enabled: enabled, CreatedAt: parseTime(now)})
}

func (a *App) handleUpdateAlias(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Source      *string `json:"source"`
		Destination *string `json:"destination"`
		Enabled     *bool   `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	// 局部更新（例如只带 enabled）必须沿用库里现有值，否则会把别名改写成
	// "@domain.tld"——那种别名永不匹配收件地址，邮件静默退信。
	var domainID, existingSource, existingDestination, existingCreated string
	var existingEnabled int
	if err := a.db.QueryRowContext(r.Context(), `SELECT domain_id,source,destination,enabled,created_at FROM aliases WHERE id=?`, id).
		Scan(&domainID, &existingSource, &existingDestination, &existingEnabled, &existingCreated); err != nil {
		respondError(w, http.StatusNotFound, "alias not found")
		return
	}
	domain, err := a.domainByID(r.Context(), domainID)
	if err != nil {
		respondError(w, http.StatusNotFound, "domain not found")
		return
	}
	source := existingSource
	if req.Source != nil {
		source = normalizeEmail(*req.Source)
		if !strings.Contains(source, "@") {
			source = normalizeLocalPart(source) + "@" + domain.Name
		}
	}
	destination := existingDestination
	if req.Destination != nil {
		destination = normalizeEmail(*req.Destination)
	}
	if source == "" || !strings.HasSuffix(source, "@"+domain.Name) || destination == "" || !strings.Contains(destination, "@") {
		badRequest(w, errors.New("invalid alias"))
		return
	}
	if localPart, _, found := strings.Cut(source, "@"); !found || strings.TrimSpace(localPart) == "" {
		badRequest(w, errors.New("invalid alias"))
		return
	}
	enabled := intBool(existingEnabled)
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if err := a.collectionAliasAllowed(r.Context(), source, destination, enabled); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	if err := a.validateAliasSource(r.Context(), source); err != nil {
		if errors.Is(err, errAliasSourceIsMailbox) {
			respondError(w, http.StatusConflict, err.Error())
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to validate alias")
		return
	}
	_, err = a.db.ExecContext(r.Context(), `UPDATE aliases SET source=?,destination=?,enabled=?,updated_at=? WHERE id=?`,
		source, destination, boolInt(enabled), a.now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		badRequest(w, err)
		return
	}
	respondJSON(w, http.StatusOK, Alias{ID: id, DomainID: domainID, Source: source, Destination: destination, Enabled: enabled, CreatedAt: parseTime(existingCreated)})
}

func (a *App) handleDeleteAlias(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	res, err := a.db.ExecContext(r.Context(), `DELETE FROM aliases WHERE id=?`, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete alias")
		return
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		respondError(w, http.StatusNotFound, "alias not found")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) domainByID(ctx context.Context, id string) (*Domain, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,name,status,dkim_selector,dkim_public_key,dns_status,dns_checked_at,created_at FROM domains WHERE id=?`, id)
	var d Domain
	var checked sql.NullString
	var created string
	if err := row.Scan(&d.ID, &d.Name, &d.Status, &d.DKIMSelector, &d.DKIMPublicKey, &d.DNSStatus, &checked, &created); err != nil {
		return nil, err
	}
	d.DNSCheckedAt = nullableTime(checked)
	d.CreatedAt = parseTime(created)
	return &d, nil
}

func (a *App) adminUserByID(ctx context.Context, id string) (*AdminUser, error) {
	row := a.db.QueryRowContext(ctx, `SELECT u.id,u.email,u.display_name,u.role,u.disabled,u.two_factor_enabled,u.created_at,COUNT(mb.id),COALESCE(GROUP_CONCAT(mb.address), '')
		FROM users u LEFT JOIN mailboxes mb ON mb.user_id=u.id
		WHERE u.id=?
		GROUP BY u.id,u.email,u.display_name,u.role,u.disabled,u.two_factor_enabled,u.created_at`, id)
	var item AdminUser
	var disabled, twoFactorEnabled int
	var created, mailboxCSV string
	if err := row.Scan(&item.ID, &item.Email, &item.DisplayName, &item.Role, &disabled, &twoFactorEnabled, &created, &item.MailboxCount, &mailboxCSV); err != nil {
		return nil, err
	}
	item.Disabled = intBool(disabled)
	item.TwoFactorEnabled = intBool(twoFactorEnabled)
	item.CreatedAt = parseTime(created)
	item.Mailboxes = splitCSV(mailboxCSV)
	if err := a.attachUserAuthorization(ctx, &item.User); err != nil {
		return nil, err
	}
	return &item, nil
}

// dbRowsQueryer 是 *sql.DB 与 *sql.Tx 的公共子集：检查必须在同一个事务里
// 看到自己刚写的那一行，否则两个管理员同时互降级时都会通过。
type dbRowsQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (a *App) ensureAdminRemains(ctx context.Context, targetID, nextRole string, nextDisabled bool) error {
	return a.ensureAdminRemainsWith(ctx, a.db, targetID, nextRole, nextDisabled)
}

func (a *App) ensureAdminRemainsWith(ctx context.Context, db dbRowsQueryer, targetID, nextRole string, nextDisabled bool) error {
	rows, err := db.QueryContext(ctx, `SELECT id,role,disabled FROM users`)
	if err != nil {
		return err
	}
	defer rows.Close()
	admins := 0
	for rows.Next() {
		var id, role string
		var disabled int
		if err := rows.Scan(&id, &role, &disabled); err != nil {
			return err
		}
		if id == targetID {
			role = nextRole
			disabled = boolInt(nextDisabled)
		}
		if role == "admin" && disabled == 0 {
			admins++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if admins == 0 {
		return errors.New("at least one active admin is required")
	}
	return nil
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func (a *App) mailboxByID(ctx context.Context, id string) (*Mailbox, error) {
	row := a.db.QueryRowContext(ctx, `SELECT mb.id,mb.user_id,u.email,mb.domain_id,mb.local_part,mb.address,mb.display_name,mb.quota_mb,mb.status,mb.created_at
		FROM mailboxes mb JOIN users u ON u.id=mb.user_id WHERE mb.id=?`, id)
	var m Mailbox
	var created string
	if err := row.Scan(&m.ID, &m.UserID, &m.UserEmail, &m.DomainID, &m.LocalPart, &m.Address, &m.DisplayName, &m.QuotaMB, &m.Status, &created); err != nil {
		return nil, err
	}
	m.CreatedAt = parseTime(created)
	return &m, nil
}

func (a *App) mailboxForUser(ctx context.Context, userID string) (*Mailbox, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,domain_id,local_part,address,display_name,quota_mb,status,created_at FROM mailboxes WHERE user_id=? AND status='active' AND EXISTS (SELECT 1 FROM domains d WHERE d.id=mailboxes.domain_id AND d.status='active') ORDER BY created_at LIMIT 1`, userID)
	var m Mailbox
	var created string
	if err := row.Scan(&m.ID, &m.UserID, &m.DomainID, &m.LocalPart, &m.Address, &m.DisplayName, &m.QuotaMB, &m.Status, &created); err != nil {
		return nil, err
	}
	m.CreatedAt = parseTime(created)
	return &m, nil
}

func (a *App) ensureFolder(ctx context.Context, mailboxID, folder string) (string, error) {
	var id string
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM folders WHERE mailbox_id=? AND lower(name)=lower(?)`, mailboxID, folder).Scan(&id); err == nil {
		return id, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	role := strings.ToLower(folder)
	id = newID("fld")
	sortOrder := 0
	if !isSystemFolderName(folder) {
		var err error
		sortOrder, err = a.nextCustomFolderSortOrder(ctx, mailboxID)
		if err != nil {
			return "", err
		}
	}
	uidValidity, err := a.newUIDValidity(ctx, a.db)
	if err != nil {
		return "", err
	}
	_, err = a.db.ExecContext(ctx, `INSERT INTO folders(id,mailbox_id,name,role,sort_order,uid_validity,uid_next,highest_modseq,created_at) VALUES(?,?,?,?,?,?,?,?,?)`, id, mailboxID, folder, role, sortOrder, uidValidity, 1, 1, a.now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		// 并发下两个请求都查不到、都插入，其中一个必然撞 UNIQUE(mailbox_id,name)。
		// 这不是错误，另一个请求已经建好了，回查一次即可（GET /mail/messages?folder=x
		// 以前会在这种竞态下直接 500）。
		if stringOnlyRow := a.db.QueryRowContext(ctx, `SELECT id FROM folders WHERE mailbox_id=? AND lower(name)=lower(?)`, mailboxID, folder).Scan(&id); stringOnlyRow == nil {
			return id, nil
		}
	}
	return id, err
}

// detachedMailboxFiles lists on-disk files that belonged to the previous owner of a
// mailbox. Rows are removed inside the ownership-change transaction, but the MIME
// files must be removed after it commits: otherwise the next maildir scan finds
// them again and re-imports the old owner's external mail into the new owner's
// mailbox (the folder rows survive while the account rows are gone).
type detachedMailboxFiles struct {
	maildir     []string
	attachments []string
}

// 邮箱换主人时，围绕旧主人建立的东西必须一起收回：
//   - external_imap_accounts 里是旧主人的第三方邮箱凭据，留着等于把别人的邮箱
//     接到新主人名下；
//   - mailbox_shares 是旧主人签发的授权，易主后不应继续生效；
//   - 旧主人外部导入的邮件文件和附件行都要清掉，否则下一轮 maildir 扫描会把
//     文件重新导入给新主人。
//
// 管理端与 OpenAPI 两条改归属的路径都要调用它，少一处就是一个权限残留。
// handleMailboxTransferImpact 汇报「把邮箱改归属给另一个用户」会不可逆地丢掉什么。
// 前端保存前拿这份数字做确认，别只给一句「邮箱已更新」就把旧主人的导入件、
// 待发邮件和共享全删了。
func (a *App) handleMailboxTransferImpact(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	mailbox, err := a.mailboxByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	if !a.adminTargetGuard(w, r, mailbox.UserID) {
		return
	}
	impact := struct {
		ImportedMessages int `json:"importedMessages"`
		ExternalAccounts int `json:"externalAccounts"`
		ScheduledSends   int `json:"scheduledSends"`
		ActiveShares     int `json:"activeShares"`
	}{}
	queries := []struct {
		target *int
		query  string
	}{
		{&impact.ImportedMessages, `SELECT COUNT(DISTINCT em.local_message_id) FROM external_imap_messages em
			JOIN external_imap_accounts ea ON ea.id=em.account_id
			WHERE ea.mailbox_id=? AND em.local_message_id<>''`},
		{&impact.ExternalAccounts, `SELECT COUNT(*) FROM external_imap_accounts WHERE mailbox_id=?`},
		{&impact.ScheduledSends, `SELECT COUNT(*) FROM scheduled_sends WHERE mailbox_id=? AND status IN ('pending','failed')`},
		{&impact.ActiveShares, `SELECT COUNT(*) FROM mailbox_shares WHERE mailbox_id=? AND revoked_at IS NULL`},
	}
	for _, item := range queries {
		var n int
		if err := a.db.QueryRowContext(r.Context(), item.query, id).Scan(&n); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to inspect mailbox")
			return
		}
		*item.target = n
	}
	respondJSON(w, http.StatusOK, impact)
}

func (a *App) detachMailboxOwnerArtifactsTx(ctx context.Context, tx *sql.Tx, mailboxID, stamp string) (detachedMailboxFiles, error) {
	var files detachedMailboxFiles
	// 先把旧主人通过外部 IMAP 导入的本地邮件删掉。external_imap_accounts 的
	// 级联只清 marker，不清 messages；marker 一没，新主人就能在收件箱里读到
	// 旧主人的 Gmail/Outlook 邮件。
	//
	// raw_path 必须在 DELETE 之前收集：行删掉后就没有地方能查到文件在哪了。
	rows, err := tx.QueryContext(ctx, `SELECT em.local_message_id, COALESCE(m.raw_path,'') FROM external_imap_messages em
		JOIN external_imap_accounts ea ON ea.id=em.account_id
		LEFT JOIN messages m ON m.id=em.local_message_id
		WHERE ea.mailbox_id=? AND em.local_message_id<>''`, mailboxID)
	if err != nil {
		return files, err
	}
	externalMessageIDs := []string{}
	seenIDs := map[string]bool{}
	for rows.Next() {
		var id, rawPath string
		if err := rows.Scan(&id, &rawPath); err == nil && id != "" {
			if !seenIDs[id] {
				seenIDs[id] = true
				externalMessageIDs = append(externalMessageIDs, id)
			}
			if strings.TrimSpace(rawPath) != "" {
				files.maildir = append(files.maildir, rawPath)
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return files, err
	}
	rows.Close()
	// 附件文件同样在行删除前按 mailbox 归属收集；attachment 行级联删除后
	// storage_path 不可再查。
	attachmentRows, err := tx.QueryContext(ctx, `SELECT at.storage_path FROM attachments at
		JOIN messages m ON m.id=at.message_id
		JOIN external_imap_messages em ON em.local_message_id=m.id
		JOIN external_imap_accounts ea ON ea.id=em.account_id
		WHERE ea.mailbox_id=? AND at.storage_path<>''`, mailboxID)
	if err != nil {
		return files, err
	}
	for attachmentRows.Next() {
		var path string
		if err := attachmentRows.Scan(&path); err == nil && strings.TrimSpace(path) != "" {
			files.attachments = append(files.attachments, path)
		}
	}
	if err := attachmentRows.Err(); err != nil {
		attachmentRows.Close()
		return files, err
	}
	attachmentRows.Close()
	// 镜像文件夹行没有账号外键：external_imap_accounts 级联只会删 folder_states，
	// 文件夹本身留在邮箱里，换主人后新主人侧栏会出现空的「外部 · 旧账号 · X」。
	// 在账号删除前收集本地文件夹 id，等邮件行删完后再删空文件夹。
	folderRows, err := tx.QueryContext(ctx, `SELECT fs.local_folder_id FROM external_imap_folder_states fs
		JOIN external_imap_accounts ea ON ea.id=fs.account_id
		WHERE ea.mailbox_id=? AND fs.local_folder_id<>''`, mailboxID)
	if err != nil {
		return files, err
	}
	mirrorFolderIDs := []string{}
	for folderRows.Next() {
		var id string
		if err := folderRows.Scan(&id); err == nil && id != "" {
			mirrorFolderIDs = append(mirrorFolderIDs, id)
		}
	}
	if err := folderRows.Err(); err != nil {
		folderRows.Close()
		return files, err
	}
	folderRows.Close()
	for _, id := range externalMessageIDs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE id=?`, id); err != nil {
			return files, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE scheduled_sends SET status='canceled',payload_json='',error='mailbox ownership changed',updated_at=? WHERE mailbox_id=? AND status IN ('pending','failed')`, stamp, mailboxID); err != nil {
		return files, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM external_imap_pending_fetches WHERE account_id IN (SELECT id FROM external_imap_accounts WHERE mailbox_id=?)`, mailboxID); err != nil {
		return files, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM external_imap_accounts WHERE mailbox_id=?`, mailboxID); err != nil {
		return files, err
	}
	for _, id := range mirrorFolderIDs {
		// 只删空文件夹：用户自己拖进去的邮件还在时保留，避免换主人顺带删信。
		if _, err := tx.ExecContext(ctx, `DELETE FROM folders WHERE id=? AND mailbox_id=? AND NOT EXISTS (SELECT 1 FROM messages WHERE folder_id=?)`, id, mailboxID, id); err != nil {
			return files, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mailbox_shares SET revoked_at=?,updated_at=? WHERE mailbox_id=? AND revoked_at IS NULL`, stamp, stamp, mailboxID); err != nil {
		return files, err
	}
	return files, nil
}

// removeDetachedMailboxFiles deletes the files collected before an ownership
// change. Every path is re-validated against its root: the path came from the
// database, and a corrupt row must not turn this into an arbitrary unlink.
func (a *App) removeDetachedMailboxFiles(files detachedMailboxFiles) {
	maildirRoot := a.config().MaildirRoot
	attachmentsRoot := filepath.Join(a.config().DataDir, "attachments")
	removePath := func(root, path, kind string) {
		ok, err := pathIsUnderRoot(root, path)
		if err != nil || !ok {
			if a.log != nil {
				a.log.Warn("refusing to delete detached mailbox file outside root", "kind", kind, "path", path)
			}
			return
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			if a.log != nil {
				a.log.Warn("failed to delete detached mailbox file", "kind", kind, "path", path, "error", err)
			}
		}
	}
	for _, path := range files.maildir {
		removePath(maildirRoot, path, "maildir")
	}
	for _, path := range files.attachments {
		removePath(attachmentsRoot, path, "attachment")
	}
}

// adminTargetGuard 拦住「有管理员权限但不是超级管理员」的人去操作管理员账号。
// 能重置管理员口令 / 清掉管理员两步验证，等于直接接管对方账号。
// adminPlanePermissionsForUser 返回目标用户持有的「管理面」权限（admin.*）。
// 邮件权限不参与比较：客服没有 mail.* 也应该能重置普通用户的口令。
func (a *App) adminPlanePermissionsForUser(ctx context.Context, userID string) ([]string, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT group_id FROM user_permission_groups WHERE user_id=?`, userID)
	if err != nil {
		return nil, err
	}
	groupIDs := []string{}
	for rows.Next() {
		var groupID string
		if err := rows.Scan(&groupID); err != nil {
			rows.Close()
			return nil, err
		}
		groupIDs = append(groupIDs, groupID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(groupIDs) == 0 {
		return nil, nil
	}
	permissions, err := a.permissionsForGroupIDs(ctx, nil, groupIDs)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(permissions))
	for _, permission := range permissions {
		if strings.HasPrefix(permission, "admin.") {
			out = append(out, permission)
		}
	}
	return out, nil
}

// canAdministerTarget 判断当前操作者是否有权管理目标账号：超级管理员随意，
// 其余人必须已经持有目标身上的全部管理面权限。只看 role 不够——一个只有
// admin.users.reset_password 的客服可以把比自己权限更高的账号直接接管。
func (a *App) canAdministerTarget(r *http.Request, targetUserID string) bool {
	current := currentUser(r)
	if current == nil {
		return false
	}
	if current.Role == "admin" {
		return true
	}
	// 超级管理员 role=admin 没有 user_permission_groups，adminPlanePermissionsForUser
	// 会返回空列表，actorCanGrantPermissions 对空列表恒真 —— 客服用
	// admin.users.reset_password 就能重置超管口令。必须单独挡住。
	target, err := a.userByID(r.Context(), targetUserID)
	if err != nil {
		return false
	}
	if target.Role == "admin" {
		return false
	}
	permissions, err := a.adminPlanePermissionsForUser(r.Context(), targetUserID)
	if err != nil {
		return false
	}
	return actorCanGrantPermissions(current, permissions)
}

func (a *App) adminTargetGuard(w http.ResponseWriter, r *http.Request, targetUserID string) bool {
	if _, err := a.userByID(r.Context(), targetUserID); err != nil {
		respondError(w, http.StatusNotFound, "user not found")
		return false
	}
	if !a.canAdministerTarget(r, targetUserID) {
		respondError(w, http.StatusForbidden, "cannot manage an account with permissions you do not hold")
		return false
	}
	return true
}

// mailboxReassignAllowed 拦住「委派管理员把别人的邮箱改到自己名下」这条路。
// 拿到 admin.mailboxes.update 并不等于有读信权限（admin.messages.read 是另一条），
// 但把邮箱归属改成自己之后，就能用普通邮件接口把内容全部读走。
func (a *App) mailboxReassignAllowed(r *http.Request, existingOwnerID, newOwnerID string) bool {
	if existingOwnerID == newOwnerID {
		return true
	}
	current := currentUser(r)
	if current == nil {
		return false
	}
	if current.Role == "admin" {
		return true
	}
	// 非管理员一律不能改归属。只挡「改到自己名下」不够：随便注册第二个账号，
	// 把受害者邮箱挪过去，照样能用普通邮件接口读光全部内容。
	return false
}
