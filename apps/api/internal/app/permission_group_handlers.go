package app

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (a *App) handlePermissionCatalog(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, map[string]any{"items": permissionCatalog()})
}

func (a *App) handleDefaultPermissionLimits(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, defaultPermissionLimits())
}

func (a *App) handleListPermissionGroups(w http.ResponseWriter, r *http.Request) {
	systemColumn := permissionGroupSystemColumnSQL(a.config().DBDriver)
	// Only custom memberships remove non-admin users from the default group.
	// Subtract distinct users so that multiple memberships count only once.
	rows, err := a.db.QueryContext(r.Context(), `SELECT pg.id,pg.name,pg.description,pg.permissions_json,pg.limits_json,pg.`+systemColumn+`,pg.created_at,pg.updated_at,
		CASE pg.id
			WHEN ? THEN uc.admin_count
			WHEN ? THEN uc.non_admin_count - (
				SELECT COUNT(DISTINCT upg.user_id)
				FROM user_permission_groups upg JOIN users u ON u.id=upg.user_id
                JOIN permission_groups assigned ON assigned.id=upg.group_id
				WHERE u.role<>'admin' AND upg.group_id NOT IN (?,?)
			)
			ELSE COALESCE(gc.member_count,0)
		END
		FROM permission_groups pg
		CROSS JOIN (
			SELECT COUNT(CASE WHEN role='admin' THEN 1 END) AS admin_count,
			       COUNT(CASE WHEN role<>'admin' THEN 1 END) AS non_admin_count
			FROM users
		) uc
		LEFT JOIN (
			SELECT group_id, COUNT(*) AS member_count FROM user_permission_groups GROUP BY group_id
		) gc ON gc.group_id=pg.id
		ORDER BY pg.created_at ASC,pg.name ASC`,
		PermissionGroupSuperAdmin, PermissionGroupRegular, PermissionGroupSuperAdmin, PermissionGroupRegular)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list permission groups")
		return
	}

	items := []PermissionGroup{}
	for rows.Next() {
		var item PermissionGroup
		var rawPermissions, rawLimits, created, updated string
		var system int
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &rawPermissions, &rawLimits, &system, &created, &updated, &item.UserCount); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to scan permission groups")
			return
		}
		item.Permissions = decodeStoredPermissions(rawPermissions)
		item.Limits = decodeStoredLimits(rawLimits)
		item.System = intBool(system)
		item.CreatedAt = parseTime(created)
		item.UpdatedAt = parseTime(updated)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to list permission groups")
		return
	}
	if err := rows.Close(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list permission groups")
		return
	}
	sortPermissionGroups(items)
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "catalog": permissionCatalog()})
}

func (a *App) handleCreatePermissionGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string            `json:"name"`
		Description string            `json:"description"`
		Permissions []string          `json:"permissions"`
		Limits      *PermissionLimits `json:"limits"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		badRequest(w, errors.New("name is required"))
		return
	}
	permissions, err := normalizePermissionList(req.Permissions)
	if err != nil {
		badRequest(w, err)
		return
	}
	tx, actor, session := a.beginAdminSessionWriteWithSession(w, r, PermissionGroupsCreate)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if !actorCanGrantPermissions(actor, permissions) {
		respondError(w, http.StatusForbidden, "cannot grant permissions you do not hold")
		return
	}
	limits := defaultPermissionLimits()
	if req.Limits != nil {
		var err error
		limits, err = normalizePermissionLimits(*req.Limits)
		if err != nil {
			badRequest(w, err)
			return
		}
	}
	if !actorCanGrantLimits(actor, limits) {
		respondError(w, http.StatusForbidden, "cannot grant limits above your own")
		return
	}
	id := newID("pg")
	now := a.now().UTC().Format(time.RFC3339Nano)
	systemColumn := permissionGroupSystemColumnSQL(a.config().DBDriver)
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO permission_groups(id,name,description,permissions_json,limits_json,`+systemColumn+`,created_at,updated_at)
		VALUES(?,?,?,?,?,0,?,?)`, id, name, strings.TrimSpace(req.Description), encodePermissions(permissions), encodePermissionLimits(limits), now, now); err != nil {
		if isUniqueViolation(err) {
			respondError(w, http.StatusConflict, "同名权限组已存在")
			return
		}
		// 其它错误不回显驱动原文（里面带表名、SQL 片段），只落日志。
		a.log.Warn("failed to create permission group", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create permission group")
		return
	}
	a.commitPermissionGroupResponse(w, r, tx, session, id, http.StatusCreated, func() { a.auditAdmin(r, "permission_group.create", id) })
}

func (a *App) handleUpdatePermissionGroup(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	type groupSnapshot struct {
		system                                 int
		name, description, permissions, limits string
	}
	systemColumn := permissionGroupSystemColumnSQL(a.config().DBDriver)
	readSnapshot := func(db dbQueryer, lock string) (groupSnapshot, error) {
		var snapshot groupSnapshot
		err := db.QueryRowContext(r.Context(), "SELECT "+systemColumn+",name,description,permissions_json,limits_json FROM permission_groups WHERE id=?"+lock, id).
			Scan(&snapshot.system, &snapshot.name, &snapshot.description, &snapshot.permissions, &snapshot.limits)
		return snapshot, err
	}
	existing, err := readSnapshot(a.db, "")
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to load permission group", "id", id, "error", err)
			respondError(w, http.StatusInternalServerError, "failed to load permission group")
			return
		}
		respondError(w, http.StatusNotFound, "permission group not found")
		return
	}
	if id == PermissionGroupSuperAdmin {
		respondError(w, http.StatusForbidden, "super administrator group cannot be edited")
		return
	}
	// 系统分组（含默认用户组）只有超级管理员能改：委派管理员改写它等于
	// 一次性给全站用户加权限，或把全站用户的权限清空。
	if actor := currentUser(r); intBool(existing.system) && (actor == nil || actor.Role != "admin") {
		respondError(w, http.StatusForbidden, "system permission groups can only be edited by an administrator")
		return
	}
	var req struct {
		Name        string            `json:"name"`
		Description string            `json:"description"`
		Permissions []string          `json:"permissions"`
		Limits      *PermissionLimits `json:"limits"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		badRequest(w, errors.New("name is required"))
		return
	}
	permissions, err := normalizePermissionList(req.Permissions)
	if err != nil {
		badRequest(w, err)
		return
	}
	tx, actor, session := a.beginAdminSessionWriteWithSession(w, r, PermissionGroupsUpdate)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	// 非管理员只能改自己所在的分组，不能顺手把别的团队清空。
	existingPermissions := decodeStoredPermissions(existing.permissions)
	if actor.Role != "admin" {
		if !slices.Contains(actor.PermissionGroupIDs, id) {
			respondError(w, http.StatusForbidden, "cannot edit a permission group you do not belong to")
			return
		}
		if !actorCanGrantPermissions(actor, existingPermissions) {
			respondError(w, http.StatusForbidden, "cannot edit a group with permissions you do not hold")
			return
		}
	}
	if !actorCanGrantPermissions(actor, permissions) {
		respondError(w, http.StatusForbidden, "cannot grant permissions you do not hold")
		return
	}
	// 成员资格让上面那条「持有本组权限」检查恒为真，所以清空队友这条路要单独挡：
	// 从组里删掉一个权限，要求操作者在别的分组里也持有它。否则任何
	// 「组内成员 + admin.permission_groups.update」都能一条请求把整组权限
	// （包括别人的 mail.access）抹掉，被清空的成员不会回落到普通用户组，而是被锁死。
	if actor.Role != "admin" {
		outside, err := permissionsHeldOutsideGroup(r.Context(), tx, actor.ID, id)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load actor permissions")
			return
		}
		kept := make(map[string]bool, len(permissions))
		for _, permission := range permissions {
			kept[permission] = true
		}
		for _, permission := range existingPermissions {
			if !kept[permission] && !outside[permission] {
				respondError(w, http.StatusForbidden, "cannot remove a permission you only hold through this group")
				return
			}
		}
	}
	limits := defaultPermissionLimits()
	if req.Limits != nil {
		var err error
		limits, err = normalizePermissionLimits(*req.Limits)
		if err != nil {
			badRequest(w, err)
			return
		}
	} else {
		limits = decodeStoredLimits(existing.limits)
	}
	if !actorCanGrantLimits(actor, limits) {
		respondError(w, http.StatusForbidden, "cannot grant limits above your own")
		return
	}
	// Match all overwritten fields and the system flag used for authorization.
	// A concurrent rename or description change can leave permissions unchanged.
	res, err := tx.ExecContext(r.Context(), "UPDATE permission_groups SET name=?,description=?,permissions_json=?,limits_json=?,updated_at=? "+
		"WHERE id=? AND "+systemColumn+"=? AND name=? AND description=? AND permissions_json=? AND limits_json=?",
		name, strings.TrimSpace(req.Description), encodePermissions(permissions), encodePermissionLimits(limits), a.now().UTC().Format(time.RFC3339Nano),
		id, existing.system, existing.name, existing.description, existing.permissions, existing.limits)
	if err != nil {
		if isUniqueViolation(err) {
			respondError(w, http.StatusConflict, "同名权限组已存在")
			return
		}
		a.log.Warn("failed to update permission group", "id", id, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to update permission group")
		return
	}
	affected, err := res.RowsAffected()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update permission group")
		return
	}
	if affected == 0 {
		current, err := readSnapshot(tx, a.permissionGroupWriteLock())
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "permission group not found")
			return
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update permission group")
			return
		}
		if current != existing {
			respondError(w, http.StatusConflict, "permission group was modified by another request; reload and retry")
			return
		}
	}
	a.commitPermissionGroupResponse(w, r, tx, session, id, http.StatusOK, func() {
		a.auditAdminUpdate(r, "permission_group.update", id, map[string]bool{
			"name":        name != existing.name,
			"description": strings.TrimSpace(req.Description) != existing.description,
			"permissions": encodePermissions(permissions) != existing.permissions,
			"limits":      encodePermissionLimits(limits) != existing.limits,
		})
	})
}

// Read the edited group before releasing its lock. A failed read must
// never leave a committed edit behind a 500 response.
func (a *App) commitPermissionGroupResponse(w http.ResponseWriter, r *http.Request, tx *sql.Tx, session lockedSession, id string, status int, audit func()) {
	group, err := a.permissionGroupByID(r.Context(), tx, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load permission group")
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to save permission group") {
		return
	}
	audit()
	respondJSON(w, status, group)
}

func (a *App) permissionGroupWriteLock() string {
	switch a.config().DBDriver {
	case databaseDriverPostgres, databaseDriverMySQL:
		return " FOR UPDATE"
	default:
		return ""
	}
}

func (a *App) handleDeletePermissionGroup(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	tx, actor, session := a.beginAdminSessionWriteWithSession(w, r, PermissionGroupsDelete)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var system int
	var permissionsRaw string
	systemColumn := permissionGroupSystemColumnSQL(a.config().DBDriver)
	if err := tx.QueryRowContext(r.Context(), `SELECT `+systemColumn+`,permissions_json FROM permission_groups WHERE id=?`+a.permissionGroupWriteLock(), id).Scan(&system, &permissionsRaw); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to load permission group", "id", id, "error", err)
			respondError(w, http.StatusInternalServerError, "failed to load permission group")
			return
		}
		respondError(w, http.StatusNotFound, "permission group not found")
		return
	}
	if intBool(system) {
		respondError(w, http.StatusForbidden, "system permission groups cannot be deleted")
		return
	}
	// 删除组会连带撤销它的全部权限，所以和编辑一样要受支配校验约束：
	// 一个只有 admin.permission_groups.delete 的委派账号不能删掉带高权权限的组。
	if !actorCanGrantPermissions(actor, decodeStoredPermissions(permissionsRaw)) {
		respondError(w, http.StatusForbidden, "cannot delete a permission group with permissions you do not hold")
		return
	}
	// 数与删必须是同一条语句：分成 SELECT COUNT 再 DELETE，中间被并发分配
	// 进来的成员会被 ON DELETE CASCADE 一起删掉，用户失去唯一分组后回落到
	// 普通用户组（静默恢复 mail.send/mail.read 等权限）。
	res, err := tx.ExecContext(r.Context(), `DELETE FROM permission_groups WHERE id=? AND NOT EXISTS (SELECT 1 FROM user_permission_groups WHERE group_id=?)`, id, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete permission group")
		return
	}
	affected, err := res.RowsAffected()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete permission group")
		return
	}
	if affected == 0 {
		var stillExists int
		if err := tx.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM permission_groups WHERE id=?`, id).Scan(&stillExists); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to delete permission group")
			return
		}
		if stillExists == 0 {
			respondError(w, http.StatusNotFound, "permission group not found")
			return
		}
		badRequest(w, errors.New("permission group is assigned to users"))
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to delete permission group") {
		return
	}
	a.auditAdmin(r, "permission_group.delete", id)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}
