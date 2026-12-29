package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	// Each derived table returns one row, so the cross joins preserve counts
	// for empty tables. All totals share one statement snapshot and one round trip.
	err := a.db.QueryRowContext(r.Context(), `SELECT u.total,u.active,
		(SELECT COUNT(*) FROM domains), mb.total,mb.active,
		(SELECT COUNT(*) FROM aliases), m.total,m.unread,m.total_bytes
		FROM (SELECT COUNT(*) AS total,COALESCE(SUM(CASE WHEN disabled=0 THEN 1 ELSE 0 END),0) AS active FROM users) u
		CROSS JOIN (SELECT COUNT(*) AS total,COALESCE(SUM(CASE WHEN status='active' THEN 1 ELSE 0 END),0) AS active FROM mailboxes) mb
		CROSS JOIN (SELECT COUNT(*) AS total,COALESCE(SUM(CASE WHEN is_read=0 THEN 1 ELSE 0 END),0) AS unread,
			COALESCE(SUM(size_bytes),0) AS total_bytes FROM messages) m`).
		Scan(&out.Users, &out.ActiveUsers, &out.Domains, &out.Mailboxes, &out.ActiveMailboxes,
			&out.Aliases, &out.Messages, &out.UnreadMessages, &out.StorageBytes)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load overview")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

func (a *App) mailboxAddressAggregate() string {
	if a.config().DBDriver == databaseDriverPostgres {
		return "STRING_AGG(mb.address, ',')"
	}
	return "GROUP_CONCAT(mb.address)"
}

// Pagination is opt-in: existing owner selectors rely on a complete list.
const adminListMaxPageSize = 500

type adminListParams struct {
	values        url.Values
	like          string
	limit, offset int
}

// Use a non-backslash escape for MySQL with either string literal mode.
var adminLikeEscape = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func parseAdminListParams(r *http.Request, filters ...string) (adminListParams, error) {
	var p adminListParams
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return p, errors.New("invalid query")
	}
	for _, name := range append(filters, "q") {
		if len(q[name]) > 1 || strings.ContainsRune(q.Get(name), 0) {
			return p, errors.New("invalid or duplicate query parameter")
		}
	}
	p.values = q
	if raw := strings.TrimSpace(q.Get("q")); raw != "" {
		if len([]rune(raw)) > 254 {
			return p, errors.New("invalid search query")
		}
		p.like = "%" + adminLikeEscape.Replace(strings.ToLower(raw)) + "%"
	}
	return p, nil
}

func parseAdminListParams(r *http.Request, filters ...string) (adminListParams, error) {
	p, err := parseAdminListFilters(r, append(filters, "limit", "offset")...)
	if err != nil {
		return p, err
	}
	q := p.values
	if q.Has("limit") {
		p.limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || p.limit < 1 || p.limit > adminListMaxPageSize {
			return p, errors.New("limit must be between 1 and 500")
		}
	}
	if q.Has("offset") {
		p.offset, err = strconv.Atoi(q.Get("offset"))
		if err != nil || p.offset < 0 || p.limit == 0 {
			return p, errors.New("offset requires a limit and must be non-negative")
		}
	}
	return p, nil
}

func (p adminListParams) pageSQL(query string, args []any) (string, []any) {
	if p.limit == 0 {
		return query, args
	}
	return query + " LIMIT ? OFFSET ?", append(args, p.limit+1, p.offset)
}

// A page and its follow-up lookups must observe the same committed state.
func (a *App) beginAdminReadSnapshot(ctx context.Context) (*sql.Tx, error) {
	var opts *sql.TxOptions
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	return a.db.BeginTx(ctx, opts)
}

func (a *App) handleListUsers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, err := parseAdminListParams(r, "role", "status", "twoFactor", "groupId", "hasMailbox", "includeSummary")
	if err != nil {
		badRequest(w, err)
		return
	}
	q := p.values
	includeSummary := q.Get("includeSummary") == "true"
	if q.Has("includeSummary") && !includeSummary && q.Get("includeSummary") != "false" {
		badRequest(w, errors.New("includeSummary must be true or false"))
		return
	}
	// A mailbox viewer can select an owner, but must not infer 2FA or group
	// membership by varying the filters and observing the result count.
	details := userHasPermission(currentUser(r), PermissionUsersView)
	if !details && (includeSummary || q.Has("twoFactor") || q.Has("groupId")) {
		respondError(w, http.StatusForbidden, "user details permission required")
		return
	}
	var args []any
	where := " WHERE 1=1"
	if p.like != "" {
		where += " AND (LOWER(u.email) LIKE ? ESCAPE '!' OR LOWER(u.display_name) LIKE ? ESCAPE '!' OR EXISTS (SELECT 1 FROM mailboxes m WHERE m.user_id=u.id AND LOWER(m.address) LIKE ? ESCAPE '!'))"
		args = append(args, p.like, p.like, p.like)
	}
	if role := q.Get("role"); role != "" {
		if role != "admin" && role != "user" {
			badRequest(w, errors.New("role must be admin or user"))
			return
		}
		where += " AND u.role=?"
		args = append(args, role)
	}
	if status := q.Get("status"); status != "" {
		if status != "active" && status != "disabled" {
			badRequest(w, errors.New("status must be active or disabled"))
			return
		}
		where += " AND u.disabled=?"
		args = append(args, boolInt(status == "disabled"))
	}
	if value := q.Get("twoFactor"); value != "" {
		if value != "true" && value != "false" {
			badRequest(w, errors.New("twoFactor must be true or false"))
			return
		}
		where += " AND u.two_factor_enabled=?"
		args = append(args, boolInt(value == "true"))
	}
	switch q.Get("hasMailbox") {
	case "":
	case "true":
		where += " AND EXISTS (SELECT 1 FROM mailboxes m WHERE m.user_id=u.id)"
	case "false":
		where += " AND NOT EXISTS (SELECT 1 FROM mailboxes m WHERE m.user_id=u.id)"
	default:
		badRequest(w, errors.New("hasMailbox must be true or false"))
		return
	}
	switch group := q.Get("groupId"); group {
	case "":
	case PermissionGroupSuperAdmin:
		where += " AND u.role='admin'"
	case PermissionGroupRegular:
		where += " AND " + regularGroupMemberPredicate
		args = append(args, PermissionGroupSuperAdmin, PermissionGroupRegular)
	default:
		if len(group) > 128 {
			badRequest(w, errors.New("invalid groupId"))
			return
		}
		where += " AND u.role<>'admin' AND EXISTS (SELECT 1 FROM user_permission_groups g JOIN permission_groups pg ON pg.id=g.group_id WHERE g.user_id=u.id AND g.group_id=?)"
		args = append(args, group)
	}
	fields := "0 AS two_factor_enabled,0 AS mailboxes_created_total,0 AS mailbox_quota_bonus"
	if details {
		fields = "u.two_factor_enabled,u.mailboxes_created_total,u.mailbox_quota_bonus"
	}
	var db dbRowsQueryer = a.db
	var tx *sql.Tx
	var summary adminUserSummary
	if includeSummary {
		// Read counters, page and effective groups from the same snapshot.
		// The ordinary owner selector still issues just one statement.
		var opts *sql.TxOptions
		if a.config().DBDriver != databaseDriverSQLite {
			opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
		}
		tx, err = a.db.BeginTx(r.Context(), opts)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load user summary")
			return
		}
		defer tx.Rollback()
		db = tx
		err = tx.QueryRowContext(r.Context(), `SELECT COUNT(*),
			COUNT(CASE WHEN u.disabled=0 THEN 1 END),
			COUNT(CASE WHEN u.disabled=0 AND u.two_factor_enabled=0 THEN 1 END),
			COUNT(CASE WHEN u.disabled=0 AND u.two_factor_enabled=0 AND u.role='admin' THEN 1 END),
			COUNT(CASE WHEN NOT EXISTS (SELECT 1 FROM mailboxes m WHERE m.user_id=u.id) THEN 1 END)
			FROM users u`+where, args...).Scan(&summary.Total, &summary.Active, &summary.ActiveWithoutTwoFactor, &summary.ActiveAdminsWithoutTwoFactor, &summary.WithoutMailbox)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load user summary")
			return
		}
		summary.Disabled = summary.Total - summary.Active
	}
	// Page users before joining mailboxes, preserving all addresses even when
	// a search matched only one of them. No password hashes in the subquery.
	selected, args := p.pageSQL("SELECT u.id,u.email,u.display_name,u.role,u.disabled,"+fields+",u.created_at FROM users u"+where+" ORDER BY u.created_at DESC,u.id DESC", args)
	query := "SELECT u.*,COALESCE(m.cnt,0),COALESCE(m.addresses,'') FROM (" + selected + ") u LEFT JOIN (SELECT mb.user_id,COUNT(*) AS cnt," + a.mailboxAddressAggregate() + " AS addresses FROM mailboxes mb GROUP BY mb.user_id) m ON m.user_id=u.id ORDER BY u.created_at DESC,u.id DESC"
	if p.limit > 0 {
		query = "SELECT u.*,(SELECT COUNT(*) FROM mailboxes mb WHERE mb.user_id=u.id),COALESCE((SELECT " + a.mailboxAddressAggregate() + " FROM mailboxes mb WHERE mb.user_id=u.id),'') FROM (" + selected + ") u ORDER BY u.created_at DESC,u.id DESC"
	}
	// A membership change between selection and grant loading could return
	// users who no longer match their own group filter. Owner selectors only
	// issue one statement and need no transaction.
	var db dbRowsQueryer = a.db
	var tx *sql.Tx
	if details {
		tx, err = a.beginAdminReadSnapshot(r.Context())
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to list users")
			return
		}
		defer tx.Rollback()
		db = tx
	}
	rows, err := db.QueryContext(r.Context(), query, args...)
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
		if err := rows.Scan(&item.ID, &item.Email, &item.DisplayName, &item.Role, &disabled, &twoFactorEnabled, &item.MailboxesCreatedTotal, &item.MailboxQuotaBonus, &created, &item.MailboxCount, &mailboxCSV); err != nil {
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
	hasMore := p.limit > 0 && len(items) > p.limit
	if hasMore {
		items = items[:p.limit]
	}
	if tx != nil {
		if err := a.attachUsersAuthorizationBatch(r.Context(), tx, items); err != nil || tx.Commit() != nil {
			respondError(w, http.StatusInternalServerError, "failed to load user permissions")
			return
		}
	}
	out := map[string]any{"items": items, "hasMore": hasMore}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load user summary")
			return
		}
		out["summary"] = summary
	}
	respondJSON(w, http.StatusOK, out)
}

func (a *App) requireAdminReauth(w http.ResponseWriter, r *http.Request, password string) bool {
	_, ok := a.adminReauthHash(w, r, password)
	return ok
}

func (a *App) adminReauthHash(w http.ResponseWriter, r *http.Request, password string) (string, bool) {
	user := currentUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "登录状态已失效")
		return "", false
	}
	ip := r.RemoteAddr
	if err := a.beginReauth(r.Context(), user.Email, ip); err != nil {
		if errors.Is(err, errReauthRateLimited) {
			a.respondReauthRateLimited(w, r, user.Email)
		} else {
			respondError(w, http.StatusInternalServerError, "failed to check reauthentication")
		}
		return "", false
	}
	defer a.releaseReauthAttempt(user.Email, ip)
	hash, err := a.verifiedPasswordHash(r.Context(), user.ID, password)
	if err != nil {
		a.respondReauthPasswordFailure(w, r, user, err)
		return "", false
	}
	_ = a.clearLoginAccountFailures(r.Context(), user.Email)
	return hash, true
}

// Session-only admin routes can spend time reading the body and hashing a
// password. Check the actor again in the write transaction and use the fresh
// grants for both target access and any new group assignments.
func (a *App) adminSessionActorTx(w http.ResponseWriter, r *http.Request, tx *sql.Tx, permission, verifiedHash, targetID string) (*User, lockedSession) {
	ctx := r.Context()
	actor := currentUser(r)
	role, session, ok := a.requireSessionActorTx(w, r, tx, actor.ID, verifiedHash)
	if !ok {
		return nil, lockedSession{}
	}
	if role != actor.Role {
		respondError(w, http.StatusForbidden, "administrator role changed")
		return nil, lockedSession{}
	}
	if role == "admin" {
		return actor, session
	}
	// Lock the target before the first snapshot read on MySQL. Otherwise a
	// concurrent assignment could finish while UPDATE waits for the target.
	if targetID != "" && targetID != actor.ID && a.config().DBDriver == databaseDriverMySQL {
		var found int
		err := tx.QueryRowContext(ctx, "SELECT 1 FROM users WHERE id=? FOR UPDATE", targetID).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "user not found")
			return nil, lockedSession{}
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load user")
			return nil, lockedSession{}
		}
	}
	auth, err := authorizationForUserWith(ctx, tx, actor.ID, role)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load permissions")
		return nil, lockedSession{}
	}
	fresh := &User{ID: actor.ID, Role: role, Permissions: auth.Permissions, Limits: auth.Limits, PermissionGroupIDs: auth.GroupIDs}
	if !userHasPermission(fresh, permission) {
		respondError(w, http.StatusForbidden, "permission required")
		return nil, lockedSession{}
	}
	return fresh, session
}

// Call only after decoding the request. A slow body must not hold the
// database connection or extend the lifetime of a previously checked grant.
func (a *App) beginAdminSessionWriteWithSession(w http.ResponseWriter, r *http.Request, permission string) (*sql.Tx, *User, lockedSession) {
	if currentUser(r) == nil {
		respondError(w, http.StatusUnauthorized, "authentication required")
		return nil, nil, lockedSession{}
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return nil, nil, lockedSession{}
	}
	actor, session := a.adminSessionActorTx(w, r, tx, permission, "", "")
	if actor == nil {
		tx.Rollback()
		return nil, nil, lockedSession{}
	}
	return tx, actor, session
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
	verifiedHash, ok := a.adminReauthHash(w, r, req.CurrentPassword)
	if !ok {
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
	actor, session := a.adminSessionActorTx(w, r, tx, PermissionUsersCreate, verifiedHash, "")
	if actor == nil {
		return
	}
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
	permissionGroupIDs := cleanIDList(req.PermissionGroupIDs)
	if role == "admin" {
		permissionGroupIDs = nil
	}
	if err := a.setUserPermissionGroups(r.Context(), tx, id, permissionGroupIDs, actor); err != nil {
		respondGroupAssignmentError(w, err)
		return
	}
	a.commitAdminUserResponse(w, r, tx, session, id, permissionGroupIDs, http.StatusCreated)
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
	if errors.Is(err, errNotFound) {
		respondError(w, http.StatusNotFound, "user not found")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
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
	var verifiedHash string
	if role != existing.Role {
		var ok bool
		verifiedHash, ok = a.adminReauthHash(w, r, req.CurrentPassword)
		if !ok {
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
	if shouldUpdatePermissionGroups && role == "user" {
		// An explicit empty selection (including demotion without groups)
		// requests the regular group. Nil leaves existing membership alone.
		permissionGroupIDs = []string{}
		if req.PermissionGroupIDs != nil {
			permissionGroupIDs = cleanIDList(*req.PermissionGroupIDs)
		}
	}
	if current != nil && current.ID != id && shouldUpdatePermissionGroups && !a.canAdministerTarget(r, id) {
		respondError(w, http.StatusForbidden, "cannot change permission groups of an account with permissions you do not hold")
		return
	}
	if current.ID == id && disabled {
		badRequest(w, errors.New("cannot remove your own admin access"))
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	// Check before UPDATE so a permitted change of the actor's own role
	// is not mistaken for a concurrent demotion.
	current, session := a.adminSessionActorTx(w, r, tx, PermissionUsersUpdate, verifiedHash, id)
	if current == nil {
		return
	}
	// Check the proposed grants under the same group locks as the write.
	// A group can lose its last admin permission during request validation.
	if current.ID == id && permissionGroupIDs != nil {
		permissions, err := a.effectivePermissionsForUserGroups(r.Context(), tx, permissionGroupIDs)
		if err != nil {
			respondGroupAssignmentError(w, err)
			return
		}
		if !userHasAdminAccess(&User{Role: role, Permissions: permissions}) {
			badRequest(w, errors.New("cannot remove your own admin access"))
			return
		}
	}
	// 角色和停用状态决定前面的再认证、权限组和收件检查。仅当两者仍与
	// 检查时一致才写回，省略的显示名直接沿用当前值。
	now := a.now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(r.Context(), `UPDATE users SET display_name=COALESCE(?,display_name),role=?,disabled=?,updated_at=?
		WHERE id=? AND role=? AND disabled=?`,
		displayNameOverride, role, boolInt(disabled), now, id, existing.Role, boolInt(existing.Disabled))
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update user")
		return
	}
	affected, err := result.RowsAffected()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update user")
		return
	}
	if affected == 0 {
		var found int
		err := tx.QueryRowContext(r.Context(), "SELECT 1 FROM users WHERE id=?", id).Scan(&found)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			respondError(w, http.StatusNotFound, "user not found")
		case err != nil:
			respondError(w, http.StatusInternalServerError, "failed to load user")
		default:
			respondError(w, http.StatusConflict, "user changed, reload and retry")
		}
		return
	}
	if current.Role != "admin" && current.ID != id {
		allowed, err := adminTargetAccessWith(r.Context(), tx, current, id)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load target permissions")
			return
		}
		if !allowed {
			respondError(w, http.StatusForbidden, "cannot manage an account with permissions you do not hold")
			return
		}
	}
	// 事务内再检查一次：事务外的预检查看不到并发的另一个降级请求。
	if err := a.ensureAdminRemainsWith(r.Context(), tx, id, role, disabled); err != nil {
		badRequest(w, err)
		return
	}
	// 停用是 containment 动作：不撤销现有会话的话，被停用的账号在管理员
	// 重新启用时，所有旧 Cookie 和 90 天 API token 会一起复活。
	if disabled && !existing.Disabled {
		// Collection selection also locks the owner. Recheck after the
		// UPDATE so a different instance cannot select a disabled account.
		if err := a.collectionTargetInUseWith(r.Context(), tx, "user", id); err != nil {
			respondCollectionGuardError(w, err)
			return
		}
		if err := revokeUserSessionsTx(r.Context(), tx, id, ""); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to revoke sessions")
			return
		}
		if err := a.revokeUserAPITokensTx(r.Context(), tx, now, id); err != nil {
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
			respondGroupAssignmentError(w, err)
			return
		}
	}
	a.commitAdminUserResponse(w, r, tx, session, id, permissionGroupIDs, http.StatusOK)
}

// Locking a session or API token prevents concurrent revocation, but its
// deadline can pass during a write. Retain the deadline of the credential
// actually checked, even if the request also carried a cookie.
type adminWriteTx struct {
	*sql.Tx
	now       func() time.Time
	expiresAt time.Time
	bearer    bool
}

func (tx *adminWriteTx) Commit() error {
	if !tx.expiresAt.After(tx.now()) {
		return errAuthenticationFailed
	}
	return tx.Tx.Commit()
}

func (tx *adminWriteTx) respondExpired(w http.ResponseWriter) {
	if tx.bearer {
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	respondExpiredSession(w)
}

func (tx *adminWriteTx) commitOrRespond(w http.ResponseWriter, failure string) bool {
	err := tx.Commit()
	if errors.Is(err, errAuthenticationFailed) {
		tx.respondExpired(w)
		return false
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, failure)
		return false
	}
	return true
}

func (a *App) guardAdminResetTx(w http.ResponseWriter, r *http.Request, tx *sql.Tx, targetID, checkedEmail string) *adminWriteTx {
	return a.guardAdminTargetTx(w, r, tx, targetID, checkedEmail, PermissionUsersResetPassword, "users:reset-password")
}

// guardAdminResetReauthTx binds the password checked before transaction start
// to the locked actor row used for the sensitive write. A concurrent password
// change must invalidate the stale reauthentication result.
func (a *App) guardAdminResetReauthTx(w http.ResponseWriter, r *http.Request, tx *sql.Tx, targetID, checkedEmail, verifiedHash string) *adminWriteTx {
	write := a.guardAdminResetTx(w, r, tx, targetID, checkedEmail)
	if write == nil {
		return nil
	}
	var currentHash string
	if err := tx.QueryRowContext(r.Context(), "SELECT password_hash FROM users WHERE id=?", currentUser(r).ID).Scan(&currentHash); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to verify administrator")
		return nil
	}
	if currentHash != verifiedHash {
		respondError(w, http.StatusConflict, "account changed concurrently, refresh and try again")
		return nil
	}
	return write
}

// Lock the actor and the credential selected by the route. A bearer
// request must never fall back to a cookie. Callers also check live grants.
func (a *App) guardAdminCredentialTx(w http.ResponseWriter, r *http.Request, tx *sql.Tx, scope string) *adminWriteTx {
	ctx := r.Context()
	actor := currentUser(r)
	_, api := ctx.Value(apiTokenScopesContextKey).(map[string]bool)
	unauthorized := func() *adminWriteTx {
		if !api {
			respondExpiredSession(w)
		} else {
			respondError(w, http.StatusUnauthorized, "authentication required")
		}
		return nil
	}
	if actor == nil {
		return unauthorized()
	}
	lock := ""
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		lock = " FOR UPDATE"
	}
	query := "SELECT u.role,s.expires_at,'' FROM users u JOIN sessions s ON s.user_id=u.id WHERE u.id=? AND u.disabled=0 AND s.token_hash=?"
	var token string
	if api {
		query = "SELECT u.role,t.expires_at,t.scopes_json FROM users u JOIN api_tokens t ON t.user_id=u.id WHERE u.id=? AND u.disabled=0 AND t.disabled=0 AND t.token_hash=?"
		token = bearerToken(r)
		if token == "" {
			return unauthorized()
		}
	} else {
		cookie, err := a.sessionCookieValue(r)
		if err != nil {
			return unauthorized()
		}
		token = cookie.Value
	}
	var role, expires, scopes string
	err := tx.QueryRowContext(ctx, query+lock, actor.ID, hashToken(token)).Scan(&role, &expires, &scopes)
	expiry := parseTime(expires)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !expiry.After(a.now()) {
		return unauthorized()
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to verify administrator")
		return nil
	}
	// A demoted administrator may still have delegated update privileges,
	// which do not permit transferring a mailbox to another owner.
	if role != actor.Role {
		respondError(w, http.StatusForbidden, "administrator role changed")
		return nil
	}
	if api {
		granted := jsonDecodeSlice(scopes)
		if !slices.Contains(granted, "*") && !slices.Contains(granted, scope) {
			respondError(w, http.StatusForbidden, "api token scope required: "+scope)
			return nil
		}
	}
	return &adminWriteTx{Tx: tx, now: a.now, expiresAt: expiry, bearer: api}
}

func (a *App) guardAdminTargetTx(w http.ResponseWriter, r *http.Request, tx *sql.Tx, targetID, checkedEmail, permission, scope string) *adminWriteTx {
	write := a.guardAdminCredentialTx(w, r, tx, scope)
	if write == nil {
		return nil
	}
	ctx := r.Context()
	actor := currentUser(r)
	role := actor.Role
	lock := ""
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		lock = " FOR UPDATE"
	}
	var email string
	err := tx.QueryRowContext(ctx, "SELECT email FROM users WHERE id=?"+lock, targetID).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "user not found")
		return nil
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return nil
	}
	if checkedEmail != "" && email != checkedEmail {
		respondError(w, http.StatusConflict, "user changed, reload and retry")
		return nil
	}
	if role == "admin" {
		return write
	}
	auth, err := authorizationForUserWith(ctx, tx, actor.ID, role)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load permissions")
		return nil
	}
	current := &User{ID: actor.ID, Role: role, Permissions: auth.Permissions}
	allowed, err := adminTargetAccessWith(ctx, tx, current, targetID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load target permissions")
		return nil
	}
	if !userHasPermission(current, permission) || !allowed {
		respondError(w, http.StatusForbidden, "cannot manage this account")
		return nil
	}
	return write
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
	verifiedHash, ok := a.adminReauthHash(w, r, req.CurrentPassword)
	if !ok {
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
	write := a.guardAdminResetReauthTx(w, r, tx, id, targetEmail, verifiedHash)
	if write == nil {
		return
	}
	res, err := tx.ExecContext(r.Context(), `UPDATE users SET password_hash=?, updated_at=? WHERE id=?`, string(hash), now, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reset password")
		return
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		respondError(w, http.StatusInternalServerError, "failed to reset password")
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
	if _, err := verifyPasswordChangeTx(r.Context(), tx, id, string(hash)); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to verify password update")
		return
	}
	if !write.commitOrRespond(w, "failed to save password") {
		return
	}
	a.auditAdmin(r, "user.password.reset", id)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// adminDeleteReauth 读 DELETE 请求体里的 currentPassword 并要求再认证。
// 删除用户/邮箱是不可逆操作，与创建用户、重置密码同等级：仅凭一个未锁屏的
// 管理员会话就能清空账号和全部邮件，不能只靠 CSRF 兜底。
func (a *App) adminDeleteReauth(w http.ResponseWriter, r *http.Request) (string, bool) {
	var req struct {
		CurrentPassword string `json:"currentPassword"`
	}
	// 兼容空 body 的旧客户端。其他解码错误可能已填入密码，不能继续删除。
	if err := decodeAuthJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			badRequest(w, err)
		}
		return "", false
	}
	return a.adminReauthHash(w, r, req.CurrentPassword)
}

// Lock the actor and target before reading the delivery paths. The caller
// owns the transaction and must roll it back on every early return.
func (a *App) beginAdminDelete(w http.ResponseWriter, r *http.Request, permission, verifiedHash, targetID string) *adminWriteTx {
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return nil
	}
	actor, session := a.adminSessionActorTx(w, r, tx, permission, verifiedHash, targetID)
	if actor == nil {
		tx.Rollback()
		return nil
	}
	query := "SELECT email FROM users WHERE id=?"
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	var email string
	err = tx.QueryRowContext(ctx, query, targetID).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		tx.Rollback()
		respondError(w, http.StatusNotFound, "user not found")
		return nil
	}
	if err != nil {
		tx.Rollback()
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return nil
	}
	if permission == PermissionUsersDelete && a.isDefaultAdminUser(&User{Email: email}) {
		tx.Rollback()
		badRequest(w, errors.New("default administrator cannot be deleted"))
		return nil
	}
	if actor.Role != "admin" {
		allowed, err := adminTargetAccessWith(ctx, tx, actor, targetID)
		if err != nil {
			tx.Rollback()
			respondError(w, http.StatusInternalServerError, "failed to load target permissions")
			return nil
		}
		if !allowed {
			tx.Rollback()
			respondError(w, http.StatusForbidden, "cannot manage this account")
			return nil
		}
	}
	return &adminWriteTx{Tx: tx, now: a.now, expiresAt: session.expiresAt}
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
	verifiedHash, ok := a.adminDeleteReauth(w, r)
	if !ok {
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
	// 删用户不能只靠外键级联：messages/attachments 行会消失，但磁盘上的
	// 邮件原文和附件目录没有任何行再指向它们，永远留在服务器上。先把每个
	// 邮箱的邮件文件和 maildir 树清掉，再删用户。
	tx := a.beginAdminDelete(w, r, PermissionUsersDelete, verifiedHash, id)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if err := a.ensureAdminRemainsWith(r.Context(), tx, id, "user", true); err != nil {
		badRequest(w, err)
		return
	}
	if err := a.collectionTargetInUseWith(r.Context(), tx, "user", id); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	removeFiles, err := a.purgeUserMailDataTx(r.Context(), tx, id)
	if errors.Is(err, errAuthenticationFailed) {
		tx.respondExpired(w)
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete user mail data")
		return
	}
	a.collectionMu.Unlock()
	collectionLocked = false
	a.auditAdmin(r, "user.delete", id)
	removeFiles()
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// errMailboxOwnerChanged 表示归属检查通过后邮箱被改派给了别人。
var errMailboxOwnerChanged = errors.New("mailbox owner changed concurrently")

type mailboxPath struct {
	id, domain, localPart string
}

type quarantinedMaildir struct {
	base, quarantine string
}

// Keep one root open until rollback or deferred cleanup. Failure to move an
// existing delivery directory must prevent reuse of the address.
type maildirQuarantine struct {
	root  *os.Root
	items []quarantinedMaildir
}

func (a *App) quarantineMaildirs(mailboxes []mailboxPath) (*maildirQuarantine, error) {
	q := &maildirQuarantine{}
	root := strings.TrimSpace(a.config().MaildirRoot)
	if root == "" || len(mailboxes) == 0 {
		return q, nil
	}
	dir, err := os.OpenRoot(root)
	if os.IsNotExist(err) {
		return q, nil
	}
	if err != nil {
		return nil, err
	}
	q.root = dir
	complete := false
	defer func() {
		if !complete {
			a.finishMaildirQuarantine(q, false)
		}
	}()
	for _, mb := range mailboxes {
		for _, part := range []string{mb.domain, mb.localPart} {
			if !filepath.IsLocal(part) || part == "." || filepath.Base(part) != part {
				return nil, errors.New("invalid mailbox directory")
			}
		}
		base := filepath.Join(mb.domain, mb.localPart)
		info, err := dir.Lstat(base)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, errors.New("mailbox path is not a directory")
		}
		if len(q.items) == 0 {
			if err := dir.Mkdir(".purged", 0700); err != nil && !os.IsExist(err) {
				return nil, err
			}
			info, err := dir.Lstat(".purged")
			if err != nil {
				return nil, err
			}
			if !info.IsDir() {
				return nil, errors.New("maildir quarantine is not a directory")
			}
		}
		target := filepath.Join(".purged", newID("purge"))
		if err := dir.Rename(base, target); err != nil {
			return nil, err
		}
		q.items = append(q.items, quarantinedMaildir{base: base, quarantine: target})
	}
	complete = true
	return q, nil
}

func (a *App) finishMaildirQuarantine(q *maildirQuarantine, committed bool) {
	if q.root == nil {
		return
	}
	defer q.root.Close()
	for _, item := range q.items {
		if committed {
			if err := q.root.RemoveAll(item.quarantine); err != nil {
				a.log.Warn("failed to remove quarantined mailbox directory", "path", item.quarantine, "error", err)
			}
			continue
		}
		if _, err := q.root.Lstat(item.base); !os.IsNotExist(err) {
			a.log.Warn("maildir restore target unavailable; keeping quarantined copy", "path", item.base, "quarantine", item.quarantine, "error", err)
			continue
		}
		if err := q.root.Rename(item.quarantine, item.base); err != nil {
			a.log.Warn("failed to restore quarantined maildir", "path", item.base, "quarantine", item.quarantine, "error", err)
		}
	}
}

// After the transaction commits, the address can be reused immediately.
// Only the quarantined directory and message-specific attachments still
// belong to this deletion. Never resolve an old raw_path under the live tree.
func (a *App) removePurgedAttachments(root string, ids []string) {
	for _, id := range ids {
		if id == "" || filepath.Base(id) != id || !filepath.IsLocal(id) || id == "." {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, id)); err != nil {
			a.log.Warn("failed to remove purged attachments", "message", id, "error", err)
		}
	}
}

// Collect only the mailboxes locked for quarantine. Bound SQL parameters even
// for accounts that have acquired many mailboxes through admin transfers.
func mailboxMessageIDs(ctx context.Context, db dbRowsQueryer, mailboxes []mailboxPath) ([]string, error) {
	var ids []string
	for batch := range slices.Chunk(mailboxes, 500) {
		args := make([]any, len(batch))
		for i, mb := range batch {
			args[i] = mb.id
		}
		params := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := db.QueryContext(ctx, "SELECT id FROM messages WHERE mailbox_id IN ("+params+")", args...)
		if err != nil {
			return nil, err
		}
		var id string
		for rows.Next() {
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// Both internal cleanup and authenticated deletes commit only after the
// maildir has been isolated. An expired write follows the same restore path
// as a database failure.
type mailPurgeTx interface {
	dbQueryer
	dbRowsQueryer
	dbExecutor
	Commit() error
}

// deleteMailboxRecord 先收集文件路径，再删邮箱行（级联清库），最后返回删磁盘的回调。
// 反过来的话 DELETE 失败时邮箱还在、邮件已经没了。调用方可在释放集合锁后再执行回调。
func (a *App) deleteMailboxRecord(ctx context.Context, mailboxID, expectedUserID string) (func(), error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return a.deleteMailboxTx(ctx, tx, mailboxID, expectedUserID)
}

func (a *App) deleteMailboxTx(ctx context.Context, tx mailPurgeTx, mailboxID, expectedUserID string) (func(), error) {
	var domain, localPart, ownerID string
	query := "SELECT d.name,m.local_part,m.user_id FROM mailboxes m JOIN domains d ON d.id=m.domain_id WHERE m.id=?"
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	if err := tx.QueryRowContext(ctx, query, mailboxID).Scan(&domain, &localPart, &ownerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errNotFound
		}
		return nil, err
	}
	// 守卫在事务外通过后邮箱可能被改派给别的用户：把归属写进 DELETE 条件。
	if expectedUserID != "" && ownerID != expectedUserID {
		return nil, errMailboxOwnerChanged
	}
	if err := a.collectionTargetInUseWith(ctx, tx, "mailbox", mailboxID); err != nil {
		return nil, err
	}
	attachmentRoot := filepath.Join(strings.TrimSpace(a.config().DataDir), "attachments")
	mailboxes := []mailboxPath{{id: mailboxID, domain: domain, localPart: localPart}}
	ids, err := mailboxMessageIDs(ctx, tx, mailboxes)
	if err != nil {
		return nil, err
	}
	// 删行前先把目录挪走：此时旧邮箱行还在，同地址不可能已经建出新邮箱；
	// 事务失败再把目录放回，避免出现「邮箱还在、邮件却不见了」。
	quarantined, err := a.quarantineMaildirs(mailboxes)
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			a.finishMaildirQuarantine(quarantined, false)
		}
	}()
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
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n != 1 {
		return nil, errors.New("mailbox deletion did not remove exactly one mailbox")
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	committed = true
	return func() {
		a.removePurgedAttachments(attachmentRoot, ids)
		a.finishMaildirQuarantine(quarantined, true)
	}, nil
}

// purgeUserMailDataRecord 删除用户及其邮件库记录，返回释放集合锁后再执行的文件清理回调。
func (a *App) purgeUserMailDataRecord(ctx context.Context, userID string) (func(), error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return a.purgeUserMailDataTx(ctx, tx, userID)
}

func (a *App) purgeUserMailDataTx(ctx context.Context, tx mailPurgeTx, userID string) (func(), error) {
	query := "SELECT m.id,d.name,m.local_part FROM mailboxes m JOIN domains d ON d.id=m.domain_id WHERE m.user_id=? ORDER BY m.id"
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	rows, err := tx.QueryContext(ctx, query, userID)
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
	// Recheck after locking the mailboxes and before moving any maildirs.
	if err := a.collectionTargetInUseWith(ctx, tx, "user", userID); err != nil {
		return nil, err
	}
	attachmentRoot := filepath.Join(strings.TrimSpace(a.config().DataDir), "attachments")
	ids, err := mailboxMessageIDs(ctx, tx, mailboxes)
	if err != nil {
		return nil, err
	}
	// 删用户前先把每个 mailbox 目录挪到唯一隔离路径：此时这些邮箱行还在，
	// 同地址的新邮箱无法提前占住旧目录；事务失败时再整体放回。
	quarantined, err := a.quarantineMaildirs(mailboxes)
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			a.finishMaildirQuarantine(quarantined, false)
		}
	}()
	// 先删用户（外键级联清库），成功后再删磁盘。反过来一旦 DELETE 失败，
	// 账号还在但邮件已被清空，用户看到的是一个空邮箱。
	if _, err := tx.ExecContext(ctx, `DELETE FROM external_imap_pending_fetches WHERE account_id IN (SELECT id FROM external_imap_accounts WHERE user_id=?)`, userID); err != nil {
		return nil, err
	}
	// A skipped delete leaves the account live. Never discard its maildir,
	// attachments, avatar or settings unless the locked row was removed.
	result, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id=?`, userID)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return nil, err
	} else if n != 1 {
		return nil, errors.New("user deletion did not remove exactly one account")
	}
	// IDs are case-sensitive and can contain underscores. Use the same
	// literal prefix bounds as the forwarding address lookup.
	driver := a.config().DBDriver
	key := keyColumnSQL(driver)
	if driver == databaseDriverPostgres {
		key += ` COLLATE "C"`
	}
	inRange := "(" + key + ">=? AND " + key + "<?)"
	preferences := "userPreference:" + userID
	lo, hi := forwardAddressKeyRange(userID)
	if _, err := tx.ExecContext(ctx, "DELETE FROM system_settings WHERE "+inRange+" OR "+inRange, preferences+":", preferences+";", lo, hi); err != nil {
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
		a.removePurgedAttachments(attachmentRoot, ids)
		a.finishMaildirQuarantine(quarantined, true)
	}, nil
}

func respondAdminPage[T any](w http.ResponseWriter, items []T, limit int) {
	more := limit > 0 && len(items) > limit
	if more {
		items = items[:limit]
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "hasMore": more})
}

func domainsListQuery(p adminListParams) (string, []any, error) {
	query := `SELECT id,name,status,dkim_selector,dkim_public_key,dns_status,dns_checked_at,created_at FROM domains WHERE 1=1`
	var args []any
	if p.like != "" {
		query += " AND (LOWER(name) LIKE ? ESCAPE '!')"
		args = append(args, p.like)
	}
	if value := p.values.Get("status"); value != "" {
		if value != "active" && value != "disabled" {
			return "", nil, errors.New("invalid status")
		}
		query += " AND status=?"
		args = append(args, value)
	}
	if p.values.Has("dnsDueBefore") {
		cutoff, err := time.Parse(time.RFC3339Nano, p.values.Get("dnsDueBefore"))
		if err != nil || cutoff.IsZero() || cutoff.UTC().Year() < 1 || cutoff.UTC().Year() > 9999 {
			return "", nil, errors.New("dnsDueBefore must be an RFC3339 timestamp")
		}
		// DNS checks are written as UTC RFC3339Nano. Strip the Z so a whole
		// second sorts before its fractions, including prefix pairs .1 and .12.
		// Never-checked domains are always due for their first check.
		query += " AND (dns_checked_at IS NULL OR REPLACE(dns_checked_at,'Z','') < ?)"
		args = append(args, strings.TrimSuffix(cutoff.UTC().Format(time.RFC3339Nano), "Z"))
	}
	if value := p.values.Get("dnsStatus"); value != "" {
		if value != "ok" && value != "unchecked" && value != "unknown" && value != "error" {
			return "", nil, errors.New("invalid DNS status")
		}
		query += " AND dns_status=?"
		args = append(args, value)
	}
	return query, args, nil
}

func (a *App) handleListDomains(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, err := parseAdminListParams(r, "status", "dnsStatus", "dnsDueBefore")
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args, err := domainsListQuery(p)
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args = p.pageSQL(query+" ORDER BY name,id", args)
	rows, err := a.db.QueryContext(r.Context(), query, args...)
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
	respondAdminPage(w, items, p.limit)
}

func (a *App) handleCreateDomain(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	prepared, err := prepareDomainInsert(req.Name)
	if errors.Is(err, errInvalidDomain) {
		badRequest(w, err)
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to prepare domain")
		return
	}
	tx := a.beginAdminMutation(w, r, PermissionDomainsCreate, "domains:write")
	if tx == nil {
		return
	}
	defer tx.Rollback()
	id, err := a.insertDomain(r.Context(), tx, prepared)
	if err != nil {
		if isUniqueViolation(err) {
			respondError(w, http.StatusBadRequest, "domain already exists")
		} else {
			a.log.Warn("failed to create domain", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to create domain")
		}
		return
	}
	commitDomainResponse(w, r, tx, id, http.StatusCreated)
}

func commitDomainResponse(w http.ResponseWriter, r *http.Request, tx *adminWriteTx, id string, status int) {
	d, err := domainByIDWith(r.Context(), tx, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load domain")
		return
	}
	if !tx.commitOrRespond(w, "failed to save domain") {
		return
	}
	respondJSON(w, status, d)
}

// Serialize with mailbox creation and collection target selection. On MySQL
// the grant query can predate the domain lock, so use current reads below.
func (a *App) beginDomainChange(w http.ResponseWriter, r *http.Request, id, permission string, checkTarget bool) *adminWriteTx {
	tx := a.beginAdminMutation(w, r, permission, "domains:write")
	if tx == nil {
		return nil
	}
	if _, err := a.lockAddressDomainTx(r.Context(), tx.Tx, id, false); err != nil {
		tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "domain not found")
		} else {
			respondError(w, http.StatusInternalServerError, "failed to load domain")
		}
		return nil
	}
	if checkTarget {
		if err := a.collectionTargetInUseWith(r.Context(), tx, "domain", id); err != nil {
			tx.Rollback()
			respondCollectionGuardError(w, err)
			return nil
		}
	}
	return tx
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
	tx := a.beginDomainChange(w, r, id, PermissionDomainsUpdate, status != "active")
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), "UPDATE domains SET status=?,updated_at=? WHERE id=?", status, a.now().UTC().Format(time.RFC3339Nano), id); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update domain")
		return
	}
	commitDomainResponse(w, r, tx, id, http.StatusOK)
}

func (a *App) handleDeleteDomain(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	tx := a.beginDomainChange(w, r, id, PermissionDomainsDelete, true)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	query := "SELECT 1 FROM mailboxes WHERE domain_id=? LIMIT 1"
	if a.config().DBDriver == databaseDriverMySQL {
		query += " FOR UPDATE"
	}
	var found int
	err := tx.QueryRowContext(r.Context(), query, id).Scan(&found)
	if err == nil {
		badRequest(w, errors.New("domain still has mailboxes"))
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusInternalServerError, "failed to check domain")
		return
	}
	res, err := tx.ExecContext(r.Context(), "DELETE FROM domains WHERE id=?", id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete domain")
		return
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		respondError(w, http.StatusInternalServerError, "failed to delete domain")
		return
	}
	if !tx.commitOrRespond(w, "failed to delete domain") {
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func mailboxesListQuery(p adminListParams) (string, []any, error) {
	query := `SELECT mb.id,mb.user_id,u.email,mb.domain_id,mb.local_part,mb.address,mb.display_name,mb.quota_mb,mb.status,mb.created_at
		FROM mailboxes mb JOIN users u ON u.id=mb.user_id WHERE 1=1`
	var args []any
	if p.like != "" {
		query += " AND (LOWER(mb.address) LIKE ? ESCAPE '!' OR LOWER(mb.display_name) LIKE ? ESCAPE '!' OR LOWER(u.email) LIKE ? ESCAPE '!')"
		args = append(args, p.like, p.like, p.like)
	}
	if value := p.values.Get("status"); value != "" {
		if value != "active" && value != "disabled" {
			return "", nil, errors.New("invalid status")
		}
		query += " AND mb.status=?"
		args = append(args, value)
	}
	if value := p.values.Get("domainId"); value != "" {
		query += " AND mb.domain_id=?"
		args = append(args, value)
	}
	if value := p.values.Get("userId"); value != "" {
		query += " AND mb.user_id=?"
		args = append(args, value)
	}
	return query, args, nil
}

func (a *App) handleListMailboxes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, err := parseAdminListParams(r, "status", "domainId", "userId")
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args, err := mailboxesListQuery(p)
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args = p.pageSQL(query+" ORDER BY mb.address,mb.id", args)
	rows, err := a.db.QueryContext(r.Context(), query, args...)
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
	respondAdminPage(w, items, p.limit)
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
	a.collectionMu.Lock()
	defer a.collectionMu.Unlock()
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
	write := a.guardAdminTargetTx(w, r, tx, userID, "", PermissionMailboxesCreate, "mailboxes:write")
	if write == nil {
		return
	}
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
	if errors.Is(err, errMailboxAddressIsAlias) {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		badRequest(w, err)
		return
	}
	mailbox, err := createdMailboxTx(r.Context(), tx, Mailbox{ID: mailboxID, UserID: userID, DomainID: req.DomainID, LocalPart: local, DisplayName: displayName, QuotaMB: quotaMB})
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox")
		return
	}
	if !write.commitOrRespond(w, "failed to create mailbox") {
		return
	}
	respondJSON(w, http.StatusCreated, mailbox)
}

func (a *App) handleUpdateMailbox(w http.ResponseWriter, r *http.Request) {
	a.updateMailbox(w, r, false)
}

func (a *App) updateMailbox(w http.ResponseWriter, r *http.Request, openAPI bool) {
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
	// OpenAPI accepts blank strings as omitted fields.
	if openAPI {
		if req.DisplayName != nil && strings.TrimSpace(*req.DisplayName) == "" {
			req.DisplayName = nil
		}
		if req.Status != nil && strings.TrimSpace(*req.Status) == "" {
			req.Status = nil
		}
		if req.UserID != nil && strings.TrimSpace(*req.UserID) == "" {
			req.UserID = nil
		}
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
		if errors.Is(checkErr, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "mailbox not found")
		} else {
			respondError(w, http.StatusInternalServerError, "failed to load mailbox")
		}
		return
	}
	var displayName *string
	if req.DisplayName != nil {
		name := strings.TrimSpace(*req.DisplayName)
		displayName = &name
		if name == "" {
			badRequest(w, errors.New("displayName is required"))
			return
		}
		if err := validateDisplayText(name, 80, false); err != nil {
			badRequest(w, fmt.Errorf("displayName: %w", err))
			return
		}
	}
	if req.QuotaMB != nil {
		// 0 = 不限（配额校验与 Dovecot 的 0M 都按「不限额」解释）。以前只接受
		// >0，管理员把配额改成 0 时接口 200、库里没变，界面却显示已保存。
		if *req.QuotaMB < 0 {
			badRequest(w, errors.New("quotaMb must not be negative"))
			return
		}
	}
	var status *string
	if req.Status != nil {
		value := strings.TrimSpace(*req.Status)
		status = &value
		if value != "active" && value != "disabled" {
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
	checkCollection := (status != nil && *status != "active") || userID != existingMailbox.UserID
	if checkCollection {
		if err := a.collectionTargetInUse(r.Context(), "mailbox", id); err != nil {
			respondCollectionGuardError(w, err)
			return
		}
	}
	// 换了主人就把邮箱密码换掉：mailboxes.password_hash 是 SMTP/IMAP 认证用的，
	// 不换的话前主人还能用这个地址继续发信、读信。
	stamp := queueTimestamp(a.now())
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox")
		return
	}
	defer tx.Rollback()
	write := a.guardAdminTargetTx(w, r, tx, existingMailbox.UserID, "", PermissionMailboxesUpdate, "mailboxes:write")
	if write == nil {
		return
	}
	// Omitted values may have changed since validation on another instance.
	query := `UPDATE mailboxes SET display_name=COALESCE(?,display_name),quota_mb=COALESCE(?,quota_mb),status=COALESCE(?,status),updated_at=?`
	args := []any{displayName, req.QuotaMB, status, stamp}
	if userID != existingMailbox.UserID {
		// 新主人要能立刻用这个地址认证：mailboxes.password_hash 必须和
		// 新主人的登录口令一致。以前写 randomToken() 会把新旧主人都锁在门外。
		var ownerHash string
		var disabled int
		ownerQuery := "SELECT password_hash,disabled FROM users WHERE id=?"
		switch a.config().DBDriver {
		case databaseDriverMySQL, databaseDriverPostgres:
			ownerQuery += " FOR UPDATE"
		}
		err := tx.QueryRowContext(r.Context(), ownerQuery, userID).Scan(&ownerHash, &disabled)
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "owner user not found")
			return
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load mailbox owner")
			return
		}
		if intBool(disabled) {
			badRequest(w, errors.New("owner user is disabled"))
			return
		}
		query += ",user_id=?,password_hash=?"
		args = append(args, userID, ownerHash)
	}
	query += " WHERE id=? AND user_id=?"
	args = append(args, id, existingMailbox.UserID)
	res, err := tx.ExecContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox")
		return
	}
	aff, err := res.RowsAffected()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update mailbox")
		return
	}
	if aff == 0 {
		var found int
		err := tx.QueryRowContext(r.Context(), "SELECT 1 FROM mailboxes WHERE id=?", id).Scan(&found)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			respondError(w, http.StatusNotFound, "mailbox not found")
		case err != nil:
			respondError(w, http.StatusInternalServerError, "failed to load mailbox")
		default:
			respondError(w, http.StatusConflict, "mailbox owner changed, reload and retry")
		}
		return
	}
	// The mailbox row is now locked. Reject a newly selected target
	// before detaching any data from the previous owner.
	if checkCollection {
		if err := a.collectionTargetInUseWith(r.Context(), tx, "mailbox", id); err != nil {
			respondCollectionGuardError(w, err)
			return
		}
	}
	// Build the response while the mailbox is still locked. A transfer
	// cannot expose imports or active grants belonging to the former owner.
	readback := "SELECT " + mailboxResponseColumns + " FROM mailboxes mb JOIN users u ON u.id=mb.user_id WHERE mb.id=? AND mb.user_id=?"
	var detached detachedMailboxFiles
	if userID != existingMailbox.UserID {
		detached, err = a.detachMailboxOwnerArtifactsTx(r.Context(), tx, id, stamp)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to detach mailbox owner artifacts")
			return
		}
		readback += ` AND mb.password_hash=u.password_hash AND u.disabled=0
    AND NOT EXISTS (SELECT 1 FROM external_imap_accounts ea WHERE ea.mailbox_id=mb.id)
    AND NOT EXISTS (SELECT 1 FROM mailbox_shares ms WHERE ms.mailbox_id=mb.id AND ms.revoked_at IS NULL)
    AND NOT EXISTS (SELECT 1 FROM scheduled_sends ss WHERE ss.mailbox_id=mb.id AND ss.status IN ('pending','failed'))`
	}
	m, err := scanMailbox(tx.QueryRowContext(r.Context(), readback, id, userID))
	if err != nil || displayName != nil && m.DisplayName != *displayName || req.QuotaMB != nil && m.QuotaMB != *req.QuotaMB || status != nil && m.Status != *status {
		respondError(w, http.StatusInternalServerError, "failed to verify mailbox update")
		return
	}
	if !write.commitOrRespond(w, "failed to update mailbox") {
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
	verifiedHash, ok := a.adminDeleteReauth(w, r)
	if !ok {
		return
	}
	a.deleteAuthorizedMailbox(w, r, id, func(owner string) *adminWriteTx {
		return a.beginAdminDelete(w, r, PermissionMailboxesDelete, verifiedHash, owner)
	})
}

// Both routes must delete the owner they authorized, with the route-specific
// credential checked in the same transaction as the destructive write.
func (a *App) deleteAuthorizedMailbox(w http.ResponseWriter, r *http.Request, id string, begin func(owner string) *adminWriteTx) {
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
	tx := begin(owner)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if owner == current.ID {
		var count int
		if err := tx.QueryRowContext(r.Context(), "SELECT COUNT(*) FROM mailboxes WHERE user_id=?", owner).Scan(&count); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to check mailbox")
			return
		}
		if count <= 1 {
			badRequest(w, errors.New("cannot delete your last mailbox"))
			return
		}
	}
	removeFiles, err := a.deleteMailboxTx(r.Context(), tx, id, owner)
	if errors.Is(err, errAuthenticationFailed) {
		tx.respondExpired(w)
		return
	}
	if err != nil {
		if errors.Is(err, errCollectionTargetInUse) {
			respondCollectionGuardError(w, err)
			return
		}
		if errors.Is(err, errMailboxOwnerChanged) {
			respondError(w, http.StatusConflict, "mailbox was re-assigned by another request; reload and retry")
			return
		}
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

func aliasesListQuery(p adminListParams) (string, []any, error) {
	query := `SELECT id,domain_id,source,destination,enabled,created_at FROM aliases WHERE 1=1`
	var args []any
	if p.like != "" {
		query += " AND (LOWER(source) LIKE ? ESCAPE '!' OR LOWER(destination) LIKE ? ESCAPE '!')"
		args = append(args, p.like, p.like)
	}
	if value := p.values.Get("domainId"); value != "" {
		query += " AND domain_id=?"
		args = append(args, value)
	}
	if value := p.values.Get("enabled"); value != "" {
		if value != "true" && value != "false" {
			return "", nil, errors.New("enabled must be true or false")
		}
		query += " AND enabled=?"
		args = append(args, boolInt(value == "true"))
	}
	return query, args, nil
}

func (a *App) handleListAliases(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, err := parseAdminListParams(r, "enabled", "domainId")
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args, err := aliasesListQuery(p)
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args = p.pageSQL(query+" ORDER BY source,id", args)
	rows, err := a.db.QueryContext(r.Context(), query, args...)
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
	respondAdminPage(w, items, p.limit)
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
func adminMessageFolderIDs(ctx context.Context, tx *sql.Tx, mailboxID, folder string) ([]string, error) {
	query := `SELECT id,name FROM folders`
	args := []any{}
	if mailboxID != "" && mailboxID != "all" && mailboxID != "unregistered" {
		query += ` WHERE mailbox_id=?`
		args = append(args, mailboxID)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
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

// apiMessageSearchLike also checks SQLite's pattern limit after escaping with '!'.
// validateMessageSearchQuery checks the webmail pattern, which escapes backslashes.
func apiMessageSearchLike(q string) (string, error) {
	if err := validateMessageSearchQuery(q); err != nil {
		return "", err
	}
	return apiMessageSearchLikePattern(q)
}

func apiMessageSearchLikePattern(literal string) (string, error) {
	const maxPatternBytes = 50000 // SQLite LIKE pattern limit, including wildcards.
	pattern := "%" + adminLikeEscape.Replace(literal) + "%"
	if len(pattern) > maxPatternBytes {
		return "", errSearchPatternTooLong
	}
	return pattern, nil
}

// The recipient lists are JSON. Apply JSON escaping only to those columns,
// so an encoded address in an attachment name or message body cannot match.
func apiMessageSearchLikeFilter(q, like string) (string, []any, error) {
	address, err := apiMessageSearchLikePattern(recipientSearchLiteral(q))
	if err != nil {
		return "", nil, err
	}
	const filter = `LOWER(m.subject) LIKE LOWER(?) ESCAPE '!'
		OR LOWER(m.from_addr) LIKE LOWER(?) ESCAPE '!'
		OR LOWER(m.from_name) LIKE LOWER(?) ESCAPE '!'
		OR (m.to_addrs NOT IN ('[]','null') AND LOWER(m.to_addrs) LIKE LOWER(?) ESCAPE '!')
		OR (m.cc_addrs NOT IN ('[]','null') AND LOWER(m.cc_addrs) LIKE LOWER(?) ESCAPE '!')
		OR (m.bcc_addrs NOT IN ('[]','null') AND LOWER(m.bcc_addrs) LIKE LOWER(?) ESCAPE '!')
		OR LOWER(m.recipient_addr) LIKE LOWER(?) ESCAPE '!'
		OR LOWER(m.snippet) LIKE LOWER(?) ESCAPE '!'
		OR LOWER(m.body_text) LIKE LOWER(?) ESCAPE '!'
		OR EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND LOWER(sa.filename) LIKE LOWER(?) ESCAPE '!')`
	return filter, []any{like, like, like, address, address, address, like, like, like, like}, nil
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
	var db dbRowsQueryer = a.db
	var tx *sql.Tx
	if folder != "" && folder != "all" {
		if strings.EqualFold(folder, "Unregistered") {
			where = append(where, "m.mailbox_id IS NULL")
		} else {
			// 外部 IMAP 的镜像文件夹叫「外部 · Gmail · 收件箱」，按名字直接比较
			// 选「收件箱」永远 0 行。这里先把目标文件夹解析成 id 列表（系统
			// 文件夹 + 对应角色的镜像文件夹），再按 folder_id 过滤。
			// A rename between ID resolution and message selection must not
			// return a page whose folder names contradict the active filter.
			tx, err = a.beginAdminReadSnapshot(r.Context())
			if err != nil {
				respondError(w, http.StatusInternalServerError, "failed to resolve folder filter")
				return
			}
			defer tx.Rollback()
			db = tx
			folderIDs, err := adminMessageFolderIDs(r.Context(), tx, mailboxID, folder)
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
		like, err := apiMessageSearchLike(q)
		if err != nil {
			badRequest(w, err)
			return
		}
		if a.canUseMessageFTS(q) {
			where = append(where, "(m.id IN (SELECT id FROM messages WHERE rowid IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?) UNION SELECT sa.message_id FROM attachments sa WHERE LOWER(sa.filename) LIKE LOWER(?) ESCAPE '!') OR LOWER(mb.address) LIKE LOWER(?) ESCAPE '!' OR LOWER(u.email) LIKE LOWER(?) ESCAPE '!')")
			args = append(args, messageFTSLiteralQuery(q, adminSearchColumns), like, like, like)
		} else {
			filter, filterArgs, err := apiMessageSearchLikeFilter(q, like)
			if err != nil {
				badRequest(w, err)
				return
			}
			where = append(where, "("+filter+" OR LOWER(mb.address) LIKE LOWER(?) ESCAPE '!' OR LOWER(u.email) LIKE LOWER(?) ESCAPE '!')")
			args = append(args, filterArgs...)
			args = append(args, like, like)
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
	rows, err := db.QueryContext(r.Context(), query, args...)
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
	if err := rows.Err(); err != nil || (tx != nil && tx.Commit() != nil) {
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
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load message")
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

// Resolve queue IDs once via the message_id index. Check the sent copy by
// primary key even if the queue row was pruned or has a different Message-ID.
// This keeps the display joins out of the filter for unrelated events.
const adminAuditMessageFilter = `(sae.sent_message_id=?
    OR sae.queue_id IN (SELECT id FROM send_queue WHERE message_id=?)
    OR EXISTS (SELECT 1 FROM messages copy_msg WHERE copy_msg.id=sae.sent_message_id AND copy_msg.message_id=?))`

func (a *App) handleAdminSendAudit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		badRequest(w, errors.New("invalid audit query"))
		return
	}
	for _, key := range []string{"mailboxId", "messageId", "queueId", "event", "source", "status", "sender", "recipient", "senderDomain", "recipientDomain", "hasError", "errorContains", "from", "to", "cursor", "limit", "includeSummary"} {
		if len(q[key]) > 1 || strings.ContainsRune(q.Get(key), 0) {
			badRequest(w, fmt.Errorf("invalid or duplicate %s", key))
			return
		}
	}
	includeSummary := q.Get("includeSummary") == "true"
	if q.Has("includeSummary") && !includeSummary && q.Get("includeSummary") != "false" {
		badRequest(w, errors.New("includeSummary must be true or false"))
		return
	}
	mailboxID := strings.TrimSpace(q.Get("mailboxId"))
	messageID := strings.TrimSpace(q.Get("messageId"))
	event := strings.TrimSpace(q.Get("event"))
	from, err := adminAuditTimeParam(q.Get("from"), false)
	if err != nil {
		badRequest(w, err)
		return
	}
	to, err := adminAuditTimeParam(q.Get("to"), true)
	if err != nil {
		badRequest(w, err)
		return
	}
	if from != "" && to != "" && parseTime(from).After(parseTime(to)) {
		badRequest(w, errors.New("from must not be later than to"))
		return
	}
	cursorCreatedAt, cursorID, offset, err := parseSendCursorWithLayout(q.Get("cursor"), messageTimestampLayout)
	// A UTC offset at a year boundary can produce a signed or five-digit
	// year. Such cursors cannot be compared to fixed-width audit times.
	if err != nil || cursorCreatedAt != "" && len(cursorCreatedAt) != len(messageTimestampLayout) {
		badRequest(w, errors.New("invalid cursor"))
		return
	}
	limit := adminSendAuditPageSize
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			badRequest(w, errors.New("limit must be between 1 and 100"))
			return
		}
	}

	where := []string{"1=1"}
	args := []any{}
	queueID := strings.TrimSpace(q.Get("queueId"))
	if queueID != "" {
		if len(queueID) > 64 || validateDisplayText(queueID, 64, false) != nil {
			badRequest(w, errors.New("invalid queueId"))
			return
		}
		where = append(where, "sae.queue_id=?")
		args = append(args, queueID)
	}
	switch source := strings.TrimSpace(q.Get("source")); source {
	case "", "all":
	case sendSourceRuleForward:
		// Both legacy sources and per-rule deduplication keys belong to this source.
		where = append(where, "(sae.source=? OR SUBSTR(sae.source,1,?)=?)")
		args = append(args, source, len(source)+1, source+":")
	case sendSourceOpenAPI, sendSourceWebmail, sendSourceSubmission, sendSourceForwardVerification, "unknown":
		where = append(where, "sae.source=?")
		args = append(args, source)
	default:
		badRequest(w, errors.New("invalid source"))
		return
	}
	switch status := strings.TrimSpace(q.Get("status")); status {
	case "", "all":
	case sendQueueStatusQueued, sendQueueStatusSending, sendQueueStatusDelivered, sendQueueStatusFailed, sendQueueStatusCanceled:
		where = append(where, "sae.status=?")
		args = append(args, status)
	default:
		badRequest(w, errors.New("invalid status"))
		return
	}
	switch q.Get("hasError") {
	case "":
	case "true":
		where = append(where, "sae.error<>''")
	case "false":
		where = append(where, "sae.error=''")
	default:
		badRequest(w, errors.New("invalid hasError"))
		return
	}
	if raw := q.Get("errorContains"); raw != "" {
		term := strings.TrimSpace(raw)
		if term == "" || validateDisplayText(raw, 200, false) != nil {
			badRequest(w, errors.New("invalid errorContains"))
			return
		}
		where = append(where, "LOWER(sae.error) LIKE LOWER(?) ESCAPE '!'")
		args = append(args, "%"+adminLikeEscape.Replace(term)+"%")
	}
	// Match the domains recorded on the event, even if the mailbox or queue
	// no longer exists. The @ and closing delimiter exclude lookalike names
	// and subdomains. Valid DNS names contain no LIKE wildcards.
	for _, key := range []string{"senderDomain", "recipientDomain"} {
		raw := q.Get(key)
		if raw == "" {
			continue
		}
		domain := normalizeDomain(raw)
		if !validDomainName(domain) || validateDisplayText(raw, 0, false) != nil {
			badRequest(w, fmt.Errorf("invalid %s", key))
			return
		}
		pattern := "%@" + domain
		if key == "senderDomain" {
			where = append(where, "(LOWER(sae.mail_from) LIKE ? OR LOWER(sae.header_from) LIKE ?)")
			args = append(args, pattern, pattern)
		} else {
			where = append(where, "LOWER(sae.recipients_json) LIKE ?")
			args = append(args, pattern+"\"%")
		}
	}
	if raw := q.Get("sender"); raw != "" {
		sender, err := contactEmail(raw)
		if err != nil {
			badRequest(w, errors.New("invalid sender"))
			return
		}
		where = append(where, "(LOWER(sae.mail_from)=? OR LOWER(sae.header_from)=?)")
		args = append(args, sender, sender)
	}
	if raw := q.Get("recipient"); raw != "" {
		recipient, err := contactEmail(raw)
		if err != nil {
			badRequest(w, errors.New("invalid recipient"))
			return
		}
		// recordSendAudit stores canonical JSON. Include both string delimiters
		// so a suffix of a different address cannot match. Escape LIKE wildcards.
		token := adminLikeEscape.Replace(jsonEncode(recipient))
		where = append(where, "LOWER(sae.recipients_json) LIKE ? ESCAPE '!'")
		args = append(args, "%"+token+"%")
	}
	if mailboxID != "" && mailboxID != "all" {
		where = append(where, "sae.mailbox_id=?")
		args = append(args, mailboxID)
	}
	// Keep historical lookups independent of the current queue, which may
	// already be purged or have moved on to another status.
	if q.Has("queueId") {
		if queueID == "" || len(queueID) > 64 {
			badRequest(w, errors.New("invalid queueId"))
			return
		}
		where = append(where, "sae.queue_id=?")
		args = append(args, queueID)
	}
	switch source {
	case "", "all":
	case sendSourceRuleForward:
		// Rule forwarding queues may carry a per-rule suffix.
		where = append(where, "(sae.source=? OR SUBSTR(sae.source,1,?)=?)")
		args = append(args, source, len(source)+1, source+":")
	case sendSourceWebmail, sendSourceSubmission, sendSourceOpenAPI, sendSourceForwardVerification, "unknown":
		where = append(where, "sae.source=?")
		args = append(args, source)
	default:
		badRequest(w, errors.New("invalid audit source"))
		return
	}
	if status != "" && status != "all" {
		if !validSendQueueStatus(status) {
			badRequest(w, errors.New("invalid audit status"))
			return
		}
		where = append(where, "sae.status=?")
		args = append(args, status)
	}
	switch q.Get("hasError") {
	case "":
	case "true":
		where = append(where, "sae.error<>''")
	case "false":
		where = append(where, "sae.error=''")
	default:
		badRequest(w, errors.New("hasError must be true or false"))
		return
	}
	if messageID != "" {
		where = append(where, adminAuditMessageFilter)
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
	// UTC RFC3339Nano 可省略小数部分或尾零。筛选、分页和排序使用同一个
	// 定宽时间值，原列上的整秒范围保留索引扫描能力。
	// New events already use queueTimestamp. Only normalize legacy rows.
	const stamp = `CASE LENGTH(sae.created_at)
  WHEN 30 THEN sae.created_at
  WHEN 20 THEN CONCAT(SUBSTR(sae.created_at,1,19),'.000000000Z')
  ELSE CONCAT(SUBSTR(sae.created_at,1,19),'.',SUBSTR(CONCAT(REPLACE(SUBSTR(sae.created_at,21),'Z',''),'000000000'),1,9),'Z') END`
	if from != "" {
		bound := parseTime(from).UTC().Format(messageTimestampLayout)
		where = append(where, "sae.created_at>=?", stamp+">=?")
		args = append(args, bound[:19], bound)
	}
	if to != "" {
		bound := parseTime(to).UTC().Format(messageTimestampLayout)
		where = append(where, "sae.created_at<=?", stamp+"<=?")
		args = append(args, bound[:19]+"Z", bound)
	}
	if offset > math.MaxInt-limit {
		badRequest(w, errors.New("invalid cursor"))
		return
	}
	// Summarize the entire filter before adding pagination predicates. Both
	// reads must see the same events even during an active delivery burst.
	var db dbRowsQueryer = a.db
	var summary adminSendAuditSummary
	var tx *sql.Tx
	if includeSummary {
		tx, err = a.beginAdminReadSnapshot(r.Context())
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load send audit")
			return
		}
		defer tx.Rollback()
		db = tx
		if err := summary.load(r.Context(), tx, where, args); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to summarize send audit")
			return
		}
	}
	if cursorCreatedAt != "" {
		where = append(where, "sae.created_at<=?", "("+stamp+",sae.id) < (?,?)")
		args = append(args, cursorCreatedAt[:19]+"Z", cursorCreatedAt, cursorID)
	}
	// 跨秒顺序与原索引一致。先用索引找出本页多取一条时的最后一秒，
	// 再对包含该整秒的候选行精排，避免每页都排序全部审计记录。
	// Exact queue and message lookups typically yield only a few events.
	// Avoid a second scan for a boundary, especially for joined message IDs.
	// For unfiltered SQLite offsets the covering index also gives us the
	// first second on the page. Skip whole seconds without normalizing or
	// sorting their timestamps. The remaining offset is within that second.
	trimPrefix := offset > limit && len(where) == 1 && a.config().DBDriver == databaseDriverSQLite
	if messageID == "" && queueID == "" {
		boundary := "SELECT SUBSTR(sae.created_at,1,19) FROM send_audit_events sae WHERE " + strings.Join(where, " AND ") + " ORDER BY sae.created_at DESC,sae.id DESC LIMIT 1 OFFSET ?"
		where = append(where, "sae.created_at>=COALESCE(("+boundary+"),'')")
		args = append(args, args...)
		args = append(args, offset+limit)
	}
	if trimPrefix {
		where = append(where, "sae.created_at<=(SELECT upper_bound FROM first_second)")
	}
	args = append(args, limit+1)

	// Sort only keys, then fetch the page and its display joins. The time
	// index covers unfiltered candidates even for a large same-second burst.
	page := `SELECT sae.id,` + stamp + ` AS sort_time FROM send_audit_events sae
  WHERE ` + strings.Join(where, " AND ") + ` ORDER BY sort_time DESC,sae.id DESC LIMIT ?`
	if trimPrefix {
		page = `WITH first_second AS (
 SELECT SUBSTR(created_at,1,19)||'Z' AS upper_bound FROM send_audit_events
 ORDER BY created_at DESC,id DESC LIMIT 1 OFFSET ?
 ) ` + page + ` OFFSET (? - (SELECT COUNT(*) FROM send_audit_events
 WHERE created_at>(SELECT upper_bound FROM first_second)))`
		args = append([]any{offset}, args...)
		args = append(args, offset)
	} else if offset > 0 {
		page += " OFFSET ?"
		args = append(args, offset)
	}
	query := `SELECT sae.id,sae.queue_id,sae.mailbox_id,COALESCE(mb.address,''),sae.sent_message_id,COALESCE(sq.message_id,m.message_id,''),sae.source,sae.event,sae.status,sae.mail_from,sae.header_from,sae.recipients_json,sae.error,sae.created_at
  FROM (` + page + `) p JOIN send_audit_events sae ON sae.id=p.id
  LEFT JOIN mailboxes mb ON mb.id=sae.mailbox_id
  LEFT JOIN send_queue sq ON sq.id=sae.queue_id
  LEFT JOIN messages m ON m.id=sae.sent_message_id
  ORDER BY p.sort_time DESC,p.id DESC`
	rows, err := db.QueryContext(r.Context(), query, args...)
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
	out := map[string]any{"items": items, "nextCursor": next}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load send audit")
			return
		}
		out["summary"] = summary
	}
	respondJSON(w, http.StatusOK, out)
}

func adminAuditTimeParam(value string, endOfDay bool) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
		t = t.UTC()
		if t.Year() < 0 || t.Year() > 9999 {
			return "", errors.New("time filter is outside the RFC3339 UTC range")
		}
		return t.Format(time.RFC3339Nano), nil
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

// Admin and OpenAPI routes share domain and alias handlers. Recheck the credential
// selected by the route and the actor's current grants in the same transaction.
func (a *App) beginAdminMutation(w http.ResponseWriter, r *http.Request, permission, scope string) *adminWriteTx {
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return nil
	}
	write := a.guardAdminCredentialTx(w, r, tx, scope)
	if write == nil {
		tx.Rollback()
		return nil
	}
	actor := currentUser(r)
	fresh := &User{ID: actor.ID, Role: actor.Role}
	if err := a.attachUserGrants(r.Context(), tx, fresh); err != nil {
		tx.Rollback()
		respondError(w, http.StatusInternalServerError, "failed to load permissions")
		return nil
	}
	if !userHasPermission(fresh, permission) {
		tx.Rollback()
		respondError(w, http.StatusForbidden, "permission required")
		return nil
	}
	return write
}

func (a *App) beginAliasWrite(w http.ResponseWriter, r *http.Request, permission, domainID, source string) *adminWriteTx {
	tx := a.beginAdminMutation(w, r, permission, "aliases:write")
	if tx == nil {
		return nil
	}
	ctx := r.Context()
	_, err := a.lockAddressDomainTx(ctx, tx.Tx, domainID, false)
	if err == nil {
		var occupied bool
		occupied, err = a.addressExistsTx(ctx, tx.Tx, "SELECT 1 FROM mailboxes WHERE domain_id=? AND LOWER(address)=?", domainID, normalizeEmail(source))
		if err == nil && !occupied {
			return tx
		}
	}
	tx.Rollback()
	switch {
	case err == nil:
		respondError(w, http.StatusConflict, "该地址已经是现有邮箱，不能作为别名来源")
	case errors.Is(err, sql.ErrNoRows):
		respondError(w, http.StatusNotFound, "domain not found")
	default:
		respondError(w, http.StatusInternalServerError, "failed to validate alias")
	}
	return nil
}

// 别名保存后会参与投递。创建与更新都拒绝会被改写成另一个地址的输入。
func aliasSourceAddress(value, domain string) (string, error) {
	if !strings.Contains(value, "@") {
		value = strings.TrimSpace(value) + "@" + domain
	}
	source, err := normalizeEmailStrict(value)
	if err != nil || !validRecipientAddress(source) || !strings.HasSuffix(source, "@"+domain) {
		return "", errors.New("invalid alias")
	}
	return source, nil
}

func aliasDestinationAddresses(value string) (string, error) {
	addresses := strings.Split(value, ",")
	for i, part := range addresses {
		address, err := normalizeEmailStrict(part)
		if err != nil || !validRecipientAddress(address) {
			return "", errors.New("invalid alias")
		}
		addresses[i] = address
	}
	return strings.Join(addresses, ","), nil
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
	source, err := aliasSourceAddress(req.Source, domain.Name)
	if err != nil {
		badRequest(w, err)
		return
	}
	destination, err := aliasDestinationAddresses(req.Destination)
	if err != nil {
		badRequest(w, err)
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
	tx := a.beginAliasWrite(w, r, PermissionAliasesCreate, req.DomainID, source)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	id := newID("als")
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(r.Context(), `INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
		id, req.DomainID, source, destination, boolInt(enabled), now, now)
	if err != nil {
		badRequest(w, err)
		return
	}
	if !tx.commitOrRespond(w, "failed to save alias") {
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
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "alias not found")
		} else {
			respondError(w, http.StatusInternalServerError, "failed to load alias")
		}
		return
	}
	domain, err := a.domainByID(r.Context(), domainID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "domain not found")
		} else {
			respondError(w, http.StatusInternalServerError, "failed to load domain")
		}
		return
	}
	enabled := intBool(existingEnabled)
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	// 允许只停用旧的无效别名，重新启用前必须核对完整地址。
	source := existingSource
	if req.Source != nil {
		source = *req.Source
	}
	if enabled || req.Source != nil {
		normalized, err := aliasSourceAddress(source, domain.Name)
		if err != nil || req.Source == nil && normalized != source {
			badRequest(w, errors.New("invalid alias"))
			return
		}
		source = normalized
	}
	destination := existingDestination
	if req.Destination != nil {
		destination = *req.Destination
	}
	if enabled || req.Destination != nil {
		normalized, err := aliasDestinationAddresses(destination)
		if err != nil {
			badRequest(w, err)
			return
		}
		if req.Destination != nil {
			destination = normalized
		}
	}
	if err := a.collectionAliasAllowed(r.Context(), source, destination, enabled); err != nil {
		respondCollectionGuardError(w, err)
		return
	}
	tx := a.beginAliasWrite(w, r, PermissionAliasesUpdate, domainID, source)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	// 只提交校验时读到的版本，避免局部更新覆盖并发修改的转发地址。
	res, err := tx.ExecContext(r.Context(), `UPDATE aliases SET source=?,destination=?,enabled=?,updated_at=?
		WHERE id=? AND domain_id=? AND source=? AND destination=? AND enabled=?`,
		source, destination, boolInt(enabled), a.now().UTC().Format(time.RFC3339Nano),
		id, domainID, existingSource, existingDestination, existingEnabled)
	if isUniqueViolation(err) {
		badRequest(w, errors.New("alias already exists"))
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update alias")
		return
	}
	affected, err := res.RowsAffected()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update alias")
		return
	}
	if affected == 0 {
		respondError(w, http.StatusConflict, "alias changed, reload and retry")
		return
	}
	if !tx.commitOrRespond(w, "failed to save alias") {
		return
	}
	respondJSON(w, http.StatusOK, Alias{ID: id, DomainID: domainID, Source: source, Destination: destination, Enabled: enabled, CreatedAt: parseTime(existingCreated)})
}

func (a *App) handleDeleteAlias(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	tx := a.beginAdminMutation(w, r, PermissionAliasesDelete, "aliases:write")
	if tx == nil {
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(r.Context(), `DELETE FROM aliases WHERE id=?`, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete alias")
		return
	}
	affected, err := res.RowsAffected()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete alias")
		return
	}
	if affected == 0 {
		respondError(w, http.StatusNotFound, "alias not found")
		return
	}
	if !tx.commitOrRespond(w, "failed to delete alias") {
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) domainByID(ctx context.Context, id string) (*Domain, error) {
	return domainByIDWith(ctx, a.db, id)
}

func domainByIDWith(ctx context.Context, db dbQueryer, id string) (*Domain, error) {
	d, err := scanDomain(db.QueryRowContext(ctx, "SELECT id,name,status,dkim_selector,dkim_public_key,dns_status,dns_checked_at,created_at FROM domains WHERE id=?", id))
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// Build the response while the user row is still locked. An incomplete
// readback must also roll back membership changes and any session revocation.
func (a *App) commitAdminUserResponse(w http.ResponseWriter, r *http.Request, tx *sql.Tx, session lockedSession, id string, expectedGroups []string, status int) {
	ctx := r.Context()
	row := tx.QueryRowContext(ctx, "SELECT "+authUserColumns+",COALESCE((SELECT "+a.mailboxAddressAggregate()+" FROM mailboxes mb WHERE mb.user_id=u.id),'') FROM users u WHERE u.id=?", id)
	var addresses string
	user, err := scanAuthUser(row, &addresses)
	if err == nil {
		err = a.attachUserGrants(ctx, tx, user)
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	// A skipped DELETE can leave a former group active even when all
	// INSERT counts match. Compare the effective IDs without changing the
	// response's display order or inferring an edit from an omitted field.
	if expectedGroups != nil {
		if len(expectedGroups) == 0 {
			expectedGroups = []string{PermissionGroupRegular}
		}
		actual := slices.Clone(user.PermissionGroupIDs)
		slices.Sort(actual)
		slices.Sort(expectedGroups)
		if !slices.Equal(actual, expectedGroups) {
			respondError(w, http.StatusInternalServerError, "failed to save user permission groups")
			return
		}
	}
	if !a.commitSessionWrite(w, tx, session, "failed to save user") {
		return
	}
	respondJSON(w, status, AdminUser{User: *user, Mailboxes: splitCSV(addresses)})
}

// dbRowsQueryer 是 *sql.DB 与 *sql.Tx 的公共查询接口。
type dbRowsQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (a *App) ensureAdminRemains(ctx context.Context, targetID, nextRole string, nextDisabled bool) error {
	return a.ensureAdminRemainsWith(ctx, a.db, targetID, nextRole, nextDisabled)
}

func (a *App) ensureAdminRemainsWith(ctx context.Context, db dbQueryer, targetID, nextRole string, nextDisabled bool) error {
	// 预检时目标行仍是旧状态，事务内则已经写入新值。只需找到一名
	// 符合条件的管理员，目标不存在时不能把拟授予的角色算进去。
	query := "SELECT 1 FROM users WHERE role='admin' AND disabled=0 AND id<>? LIMIT 1"
	if nextRole == "admin" && !nextDisabled {
		query = "SELECT 1 FROM users WHERE id=? OR (role='admin' AND disabled=0) LIMIT 1"
	}
	var found int
	err := db.QueryRowContext(ctx, query, targetID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("at least one active admin is required")
	}
	return err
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

const mailboxResponseColumns = `mb.id,mb.user_id,u.email,mb.domain_id,mb.local_part,mb.address,mb.display_name,mb.quota_mb,mb.status,mb.created_at`

func (a *App) mailboxByID(ctx context.Context, id string) (*Mailbox, error) {
	m, err := scanMailbox(a.db.QueryRowContext(ctx, "SELECT "+mailboxResponseColumns+" FROM mailboxes mb JOIN users u ON u.id=mb.user_id WHERE mb.id=?", id))
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// Read the response before releasing the owner and mailbox locks. A skipped
// folder or quota event must roll back the entire creation, including any
// owner created by the Open API. Both subqueries use the new row's keys.
func createdMailboxTx(ctx context.Context, tx *sql.Tx, want Mailbox) (Mailbox, error) {
	const query = `SELECT ` + mailboxResponseColumns + `,d.name
 FROM mailboxes mb JOIN users u ON u.id=mb.user_id JOIN domains d ON d.id=mb.domain_id
 WHERE mb.id=? AND mb.password_hash=u.password_hash
 AND EXISTS (SELECT 1 FROM mailbox_creation_events e WHERE e.user_id=mb.user_id AND e.created_at=mb.created_at AND e.mailbox_id=mb.id)
 AND (SELECT COUNT(*) FROM folders f WHERE f.mailbox_id=mb.id)=?`
	var domain string
	m, err := scanMailboxWith(tx.QueryRowContext(ctx, query, want.ID, len(defaultFolderDefs())), &domain)
	if err != nil {
		return Mailbox{}, err
	}
	address := want.LocalPart + "@" + domain
	if want.DisplayName == "" {
		want.DisplayName = address
	}
	if m.UserID != want.UserID || m.DomainID != want.DomainID || m.LocalPart != want.LocalPart || m.Address != address ||
		m.DisplayName != want.DisplayName || m.QuotaMB != want.QuotaMB || m.Status != "active" {
		return Mailbox{}, errors.New("stored mailbox differs from creation request")
	}
	return m, nil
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
	uidValidity, err := a.folderUIDValidity(ctx, a.db)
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
	// Read all four counts from the same statement snapshot.
	err = a.db.QueryRowContext(r.Context(), `SELECT
		(SELECT COUNT(DISTINCT em.local_message_id) FROM external_imap_messages em
		 JOIN external_imap_accounts ea ON ea.id=em.account_id
		 WHERE ea.mailbox_id=? AND em.local_message_id<>''),
		(SELECT COUNT(*) FROM external_imap_accounts WHERE mailbox_id=?),
		(SELECT COUNT(*) FROM scheduled_sends WHERE mailbox_id=? AND status IN ('pending','failed')),
		(SELECT COUNT(*) FROM mailbox_shares WHERE mailbox_id=? AND revoked_at IS NULL)`,
		id, id, id, id).Scan(&impact.ImportedMessages, &impact.ExternalAccounts, &impact.ScheduledSends, &impact.ActiveShares)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to inspect mailbox")
		return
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
	rows, err := tx.QueryContext(ctx, `SELECT m.id,COALESCE(m.raw_path,''),COALESCE(att.storage_path,'')
        FROM messages m LEFT JOIN attachments att ON att.message_id=m.id AND att.storage_path<>''
        WHERE m.mailbox_id=? AND m.id IN (
            SELECT em.local_message_id FROM external_imap_messages em
            JOIN external_imap_accounts ea ON ea.id=em.account_id
            WHERE ea.mailbox_id=? AND em.local_message_id<>''
        )`, mailboxID, mailboxID)
	if err != nil {
		return files, err
	}
	var ids []any
	seen := make(map[string]bool)
	for rows.Next() {
		var id, rawPath, attachment string
		if err := rows.Scan(&id, &rawPath, &attachment); err != nil {
			rows.Close()
			return files, err
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
			if strings.TrimSpace(rawPath) != "" {
				files.maildir = append(files.maildir, rawPath)
			}
		}
		if strings.TrimSpace(attachment) != "" {
			files.attachments = append(files.attachments, attachment)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return files, err
	}
	// Only delete the messages whose files we collected. Bound the number of SQL parameters.
	for batch := range slices.Chunk(ids, 500) {
		params := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		result, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE mailbox_id=? AND id IN (`+params+`)`, append([]any{mailboxID}, batch...)...)
		if err != nil {
			return files, err
		}
		if n, err := result.RowsAffected(); err != nil {
			return files, err
		} else if n != int64(len(batch)) {
			return files, errors.New("incomplete imported message removal")
		}
	}
	// Use the mirror mappings before account deletion cascades to folder states.
	// A local message moved into a mirror must keep its folder alive.
	if _, err := tx.ExecContext(ctx, `DELETE FROM folders WHERE mailbox_id=? AND id IN (
        SELECT fs.local_folder_id FROM external_imap_folder_states fs
        JOIN external_imap_accounts ea ON ea.id=fs.account_id
        WHERE ea.mailbox_id=? AND fs.local_folder_id<>''
    ) AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.folder_id=folders.id)`, mailboxID, mailboxID); err != nil {
		return files, err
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
	if _, err := tx.ExecContext(ctx, `UPDATE mailbox_shares SET revoked_at=?,version=version+1,updated_at=? WHERE mailbox_id=? AND revoked_at IS NULL`, stamp, stamp, mailboxID); err != nil {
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

// adminTargetAccess checks the role and all effective admin permissions in one
// snapshot. The regular group applies only when there is no explicit membership.
// A dangling or reserved membership must never make a target easier to manage.
func (a *App) adminTargetAccess(ctx context.Context, actor *User, targetID string) (bool, error) {
	return adminTargetAccessWith(ctx, a.db, actor, targetID)
}

func adminTargetAccessWith(ctx context.Context, db interface {
	dbQueryer
	dbRowsQueryer
}, actor *User, targetID string) (bool, error) {
	if actor == nil {
		return false, nil
	}
	if actor.Role == "admin" {
		var exists int
		err := db.QueryRowContext(ctx, "SELECT 1 FROM users WHERE id=?", targetID).Scan(&exists)
		return err == nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT u.role,upg.group_id,pg.permissions_json
		FROM users u LEFT JOIN user_permission_groups upg ON upg.user_id=u.id
		LEFT JOIN permission_groups pg ON pg.id=COALESCE(upg.group_id,?)
		WHERE u.id=?`, PermissionGroupRegular, targetID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := false
	required := map[string]bool{}
	for rows.Next() {
		var role string
		var groupID, raw sql.NullString
		if err := rows.Scan(&role, &groupID, &raw); err != nil {
			return false, err
		}
		found = true
		if role != "user" || (groupID.Valid && !isAssignablePermissionGroupID(groupID.String)) || !raw.Valid {
			return false, nil
		}
		if err := addStoredPermissions(raw.String, required); err != nil {
			return false, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if !found {
		return false, sql.ErrNoRows
	}
	// A helpdesk operator only needs to dominate admin.* permissions.
	for key := range required {
		if strings.HasPrefix(key, "admin.") && !userHasPermission(actor, key) {
			return false, nil
		}
	}
	return true, nil
}

func (a *App) canAdministerTarget(r *http.Request, targetUserID string) bool {
	current := currentUser(r)
	if current != nil && current.Role == "admin" {
		return true
	}
	ok, err := a.adminTargetAccess(r.Context(), current, targetUserID)
	return err == nil && ok
}

func (a *App) adminTargetGuard(w http.ResponseWriter, r *http.Request, targetUserID string) bool {
	ok, err := a.adminTargetAccess(r.Context(), currentUser(r), targetUserID)
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "user not found")
		return false
	}
	if err != nil || !ok {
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
