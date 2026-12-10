package app

import (
	"database/sql"
	"errors"
	"net/http"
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
	systemColumn := permissionGroupSystemColumnSQL(databaseDriverSQLite)
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,name,description,permissions_json,limits_json,`+systemColumn+`,created_at,updated_at
		FROM permission_groups
		ORDER BY created_at ASC,name ASC`)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list permission groups")
		return
	}

	items := []PermissionGroup{}
	for rows.Next() {
		var item PermissionGroup
		var rawPermissions, rawLimits, created, updated string
		var system int
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &rawPermissions, &rawLimits, &system, &created, &updated); err != nil {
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
	var adminCount, regularCount int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM users WHERE role='admin'`).Scan(&adminCount); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to count users")
		return
	}
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM users u
		WHERE u.role<>'admin'
		  AND NOT EXISTS (
			SELECT 1 FROM user_permission_groups upg
			WHERE upg.user_id=u.id AND upg.group_id NOT IN (?,?)
		  )`, PermissionGroupSuperAdmin, PermissionGroupRegular,
	).Scan(&regularCount); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to count users")
		return
	}
	customCounts := map[string]int{}
	rows, err = a.db.QueryContext(r.Context(), `SELECT group_id, COUNT(*) FROM user_permission_groups GROUP BY group_id`)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to count users")
		return
	}
	for rows.Next() {
		var groupID string
		var count int
		if err := rows.Scan(&groupID, &count); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to count users")
			return
		}
		customCounts[groupID] = count
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to count users")
		return
	}
	if err := rows.Close(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to count users")
		return
	}
	for i := range items {
		switch items[i].ID {
		case PermissionGroupSuperAdmin:
			items[i].UserCount = adminCount
		case PermissionGroupRegular:
			items[i].UserCount = regularCount
		default:
			items[i].UserCount = customCounts[items[i].ID]
		}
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
	if !actorCanGrantPermissions(currentUser(r), permissions) {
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
	if !actorCanGrantLimits(currentUser(r), limits) {
		respondError(w, http.StatusForbidden, "cannot grant limits above your own")
		return
	}
	id := newID("pg")
	now := a.now().UTC().Format(time.RFC3339Nano)
	systemColumn := permissionGroupSystemColumnSQL(databaseDriverSQLite)
	if _, err := a.db.ExecContext(r.Context(), `INSERT INTO permission_groups(id,name,description,permissions_json,limits_json,`+systemColumn+`,created_at,updated_at)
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
	group, err := a.permissionGroupByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load permission group")
		return
	}
	respondJSON(w, http.StatusCreated, group)
}

func (a *App) handleUpdatePermissionGroup(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var existingSystem int
	var existingPermissionsRaw, existingLimitsRaw string
	systemColumn := permissionGroupSystemColumnSQL(databaseDriverSQLite)
	if err := a.db.QueryRowContext(r.Context(), `SELECT `+systemColumn+`,permissions_json,limits_json FROM permission_groups WHERE id=?`, id).Scan(&existingSystem, &existingPermissionsRaw, &existingLimitsRaw); err != nil {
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
	actor := currentUser(r)
	if intBool(existingSystem) && (actor == nil || actor.Role != "admin") {
		respondError(w, http.StatusForbidden, "system permission groups can only be edited by an administrator")
		return
	}
	// 非管理员只能改自己所在的分组，不能顺手把别的团队清空。
	existingPermissions := decodeStoredPermissions(existingPermissionsRaw)
	if actor != nil && actor.Role != "admin" {
		var member int
		if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM user_permission_groups WHERE group_id=? AND user_id=?`, id, actor.ID).Scan(&member); err != nil || member == 0 {
			respondError(w, http.StatusForbidden, "cannot edit a permission group you do not belong to")
			return
		}
		if !actorCanGrantPermissions(actor, existingPermissions) {
			respondError(w, http.StatusForbidden, "cannot edit a group with permissions you do not hold")
			return
		}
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
	if !actorCanGrantPermissions(currentUser(r), permissions) {
		respondError(w, http.StatusForbidden, "cannot grant permissions you do not hold")
		return
	}
	// 成员资格让上面那条「持有本组权限」检查恒为真，所以清空队友这条路要单独挡：
	// 从组里删掉一个权限，要求操作者在别的分组里也持有它。否则任何
	// 「组内成员 + admin.permission_groups.update」都能一条请求把整组权限
	// （包括别人的 mail.access）抹掉，被清空的成员不会回落到普通用户组，而是被锁死。
	if actor != nil && actor.Role != "admin" {
		outside, err := a.permissionsHeldOutsideGroup(r.Context(), actor.ID, id)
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
		limits = decodeStoredLimits(existingLimitsRaw)
	}
	if !actorCanGrantLimits(currentUser(r), limits) {
		respondError(w, http.StatusForbidden, "cannot grant limits above your own")
		return
	}
	// 上面的「操作者是否在别处也持有」是按旧快照判断的，写回时必须以同一份
	// permissions_json 作为条件，否则并发更新会用旧集合覆盖对方刚加的权限。
	// limits_json 同理：未显式传入 limits 时会把旧值写回，必须一并做 CAS。
	res, err := a.db.ExecContext(r.Context(), `UPDATE permission_groups SET name=?,description=?,permissions_json=?,limits_json=?,updated_at=? WHERE id=? AND permissions_json=? AND limits_json=?`,
		name, strings.TrimSpace(req.Description), encodePermissions(permissions), encodePermissionLimits(limits), a.now().UTC().Format(time.RFC3339Nano), id, existingPermissionsRaw, existingLimitsRaw)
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
		var currentPermissions, currentLimits string
		err := a.db.QueryRowContext(r.Context(), `SELECT permissions_json,limits_json FROM permission_groups WHERE id=?`, id).Scan(&currentPermissions, &currentLimits)
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "permission group not found")
			return
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update permission group")
			return
		}
		if currentPermissions != existingPermissionsRaw || currentLimits != existingLimitsRaw {
			respondError(w, http.StatusConflict, "permission group was modified by another request; reload and retry")
			return
		}
	}
	group, err := a.permissionGroupByID(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load permission group")
		return
	}
	respondJSON(w, http.StatusOK, group)
}

func (a *App) handleDeletePermissionGroup(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var system int
	var permissionsRaw string
	systemColumn := permissionGroupSystemColumnSQL(databaseDriverSQLite)
	if err := a.db.QueryRowContext(r.Context(), `SELECT `+systemColumn+`,permissions_json FROM permission_groups WHERE id=?`, id).Scan(&system, &permissionsRaw); err != nil {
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
	if actor := currentUser(r); actor == nil || (actor.Role != "admin" && !actorCanGrantPermissions(actor, decodeStoredPermissions(permissionsRaw))) {
		respondError(w, http.StatusForbidden, "cannot delete a permission group with permissions you do not hold")
		return
	}
	// 数与删必须是同一条语句：分成 SELECT COUNT 再 DELETE，中间被并发分配
	// 进来的成员会被 ON DELETE CASCADE 一起删掉，用户失去唯一分组后回落到
	// 普通用户组（静默恢复 mail.send/mail.read 等权限）。
	res, err := a.db.ExecContext(r.Context(), `DELETE FROM permission_groups WHERE id=? AND NOT EXISTS (SELECT 1 FROM user_permission_groups WHERE group_id=?)`, id, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete permission group")
		return
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		var stillExists int
		if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM permission_groups WHERE id=?`, id).Scan(&stillExists); err != nil {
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
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}
