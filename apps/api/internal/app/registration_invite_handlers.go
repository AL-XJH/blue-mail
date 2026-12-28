package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

var errRegistrationInviteInvalid = errors.New("registration invite is invalid or exhausted")

// errRegistrationInviteGroupUnavailable means the code is valid but the permission
// group it grants no longer exists, so honouring it would silently give the user
// less than the code promised.
var errRegistrationInviteGroupUnavailable = errors.New("registration invite permission group is unavailable")

const (
	registrationInviteMaxUses         = 1_000_000
	registrationInviteDefaultPageSize = 200
	registrationInviteMaxPageSize     = 500

	// registration_invites.created_at/updated_at 是会被 ORDER BY 直接比较的文本列。
	// time.RFC3339Nano 会裁掉尾部零，纳秒恰好为 0 时整行没有小数部分，按字典序会
	// 排到同一秒内其它记录的错误一侧；因此统一使用定宽 9 位小数。
	registrationInviteTimestampLayout = "2006-01-02T15:04:05.000000000Z07:00"
)

// Bind a selection to the counters and grants seen by the administrator.
func inviteRevision(id string, maxUses, used int, rawGroups string) string {
	return hashToken(jsonEncode([]any{id, maxUses, used, rawGroups}))
}

type RegistrationInvite struct {
	Revision            string                   `json:"revision"`
	ID                  string                   `json:"id"`
	Code                string                   `json:"code"`
	MaxUses             int                      `json:"maxUses"`
	UsedCount           int                      `json:"usedCount"`
	RemainingUses       int                      `json:"remainingUses"`
	PermissionGroupIDs  []string                 `json:"permissionGroupIds"`
	PermissionGroups    []PermissionGroupSummary `json:"permissionGroups"`
	UnavailableGroupIDs []string                 `json:"unavailableGroupIds,omitempty"`
	CreatedByEmail      string                   `json:"createdByEmail,omitempty"`
	CreatedAt           time.Time                `json:"createdAt"`
}

// Keep the exact stored timestamp for the SQL comparison. Legacy rows can
// have different fractional precision even for the same instant.
type registrationInviteCursor struct {
	CreatedAt string
	ID        string
	Filter    string
}

func parseRegistrationInviteCursor(raw, filter string) (registrationInviteCursor, error) {
	var c registrationInviteCursor
	invalid := errors.New("邀请码分页游标无效或筛选条件已变更")
	if len(raw) > 512 {
		return c, invalid
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || json.Unmarshal(data, &c) != nil || c.Filter != filter || parseTime(c.CreatedAt).IsZero() ||
		c.ID == "" || len(c.ID) > 64 || strings.ContainsRune(c.ID, 0) {
		return c, invalid
	}
	return c, nil
}

// Shared by the page and its optional totals. Only these fixed predicates
// may be interpolated into the aggregate query.
var inviteUsagePredicates = map[string]string{
	"":          "1=1",
	"unused":    "i.used_count=0",
	"partial":   "i.used_count>0 AND i.used_count<i.max_uses",
	"remaining": "i.used_count<i.max_uses",
	"exhausted": "i.used_count>=i.max_uses",
}

type inviteUsageSummary struct {
	total, remainingUses int64
	statusCounts         map[string]int64
}

func (s *inviteUsageSummary) load(ctx context.Context, tx *sql.Tx, createdBy, status string) error {
	// Counts are for switching status tabs. Capacity is for the selected
	// status only, independent of pagination and permission group availability.
	query := `SELECT COUNT(CASE WHEN ` + inviteUsagePredicates["unused"] + ` THEN 1 END),
		COUNT(CASE WHEN ` + inviteUsagePredicates["partial"] + ` THEN 1 END),
		COUNT(CASE WHEN ` + inviteUsagePredicates["exhausted"] + ` THEN 1 END),
		COALESCE(SUM(CASE WHEN ` + inviteUsagePredicates[status] + ` THEN i.max_uses-i.used_count ELSE 0 END),0)
		FROM registration_invites i`
	var args []any
	if createdBy != "" {
		query += " JOIN users u ON u.id=i.created_by WHERE u.email=?"
		args = append(args, createdBy)
	}
	var unused, partial, exhausted int64
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&unused, &partial, &exhausted, &s.remainingUses); err != nil {
		return err
	}
	s.statusCounts = map[string]int64{"unused": unused, "partial": partial, "remaining": unused + partial, "exhausted": exhausted}
	s.total = unused + partial + exhausted
	if status != "" {
		s.total = s.statusCounts[status]
	}
	return nil
}

func (a *App) handleListRegistrationInvites(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(params["cursor"]) > 1 || len(params["includeSummary"]) > 1 {
		badRequest(w, errors.New("邀请码查询参数无效"))
		return
	}
	limit, offset := registrationInvitePage(params)
	includeSummary := params.Get("includeSummary") == "true"
	if params.Has("includeSummary") && !includeSummary && params.Get("includeSummary") != "false" {
		badRequest(w, errors.New("includeSummary 必须是 true 或 false"))
		return
	}
	status := strings.TrimSpace(params.Get("status"))
	var createdBy string
	var conditions []string
	var args []any
	// status 只表示用量。绑定组是否仍可用由批量加载的组信息单独标出。
	predicate, ok := inviteUsagePredicates[status]
	if !ok {
		badRequest(w, errors.New("邀请码用量状态必须是 unused、partial、remaining 或 exhausted"))
		return
	}
	if status != "" {
		conditions = append(conditions, predicate)
	}
	if raw := strings.TrimSpace(params.Get("createdBy")); raw != "" {
		email, err := normalizeEmailStrict(raw)
		if err != nil || !strings.Contains(email, "@") {
			badRequest(w, errors.New("创建人邮箱无效"))
			return
		}
		conditions = append(conditions, "u.email=?")
		createdBy = email
		args = append(args, email)
	}
	filter := hashToken(jsonEncode([]string{status, createdBy}))
	if raw := params.Get("cursor"); raw != "" {
		if len(params["offset"]) > 1 || (params.Get("offset") != "" && params.Get("offset") != "0") {
			badRequest(w, errors.New("使用邀请码分页游标时请省略 offset"))
			return
		}
		cursor, err := parseRegistrationInviteCursor(raw, filter)
		if err != nil {
			badRequest(w, err)
			return
		}
		conditions = append(conditions, "(i.created_at,i.id) < (?,?)")
		args = append(args, cursor.CreatedAt, cursor.ID)
	}
	query := `SELECT i.id,i.code,i.max_uses,i.used_count,i.permission_group_ids_json,COALESCE(u.email,''),i.created_at
		FROM registration_invites i LEFT JOIN users u ON u.id=i.created_by`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY i.created_at DESC, i.id DESC LIMIT ? OFFSET ?"
	// Counters, revisions and group availability must describe one snapshot,
	// even if the caller did not request usage totals.
	var opts *sql.TxOptions
	if a.config().DBDriver != databaseDriverSQLite {
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	tx, err := a.db.BeginTx(r.Context(), opts)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "无法加载邀请码")
		return
	}
	defer tx.Rollback()
	var summary inviteUsageSummary
	if includeSummary {
		if err := summary.load(r.Context(), tx, createdBy, status); err != nil {
			respondError(w, http.StatusInternalServerError, "无法加载邀请码统计")
			return
		}
	}
	rows, err := tx.QueryContext(r.Context(), query, append(args, limit+1, offset)...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "无法加载邀请码")
		return
	}
	defer rows.Close()
	items := []RegistrationInvite{}
	hasMore := false
	var lastCreatedAt string
	for rows.Next() {
		if len(items) == limit {
			hasMore = true
			break
		}
		var item RegistrationInvite
		var createdAt, groupIDsJSON string
		if err := rows.Scan(&item.ID, &item.Code, &item.MaxUses, &item.UsedCount, &groupIDsJSON, &item.CreatedByEmail, &createdAt); err != nil {
			respondError(w, http.StatusInternalServerError, "无法加载邀请码")
			return
		}
		item.Revision = inviteRevision(item.ID, item.MaxUses, item.UsedCount, groupIDsJSON)
		item.RemainingUses = item.MaxUses - item.UsedCount
		groupIDs, err := decodeRegistrationInviteGroupIDs(groupIDsJSON)
		if err != nil {
			a.log.Error("failed to decode registration invite permission groups", "inviteId", item.ID, "error", err)
			respondError(w, http.StatusInternalServerError, "无法加载邀请码")
			return
		}
		item.PermissionGroupIDs = groupIDs
		item.CreatedAt = parseTime(createdAt)
		lastCreatedAt = createdAt
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "无法加载邀请码")
		return
	}
	if err := rows.Close(); err != nil {
		respondError(w, http.StatusInternalServerError, "无法加载邀请码")
		return
	}
	referenced := make([]string, 0)
	seen := map[string]bool{}
	for i := range items {
		for _, id := range items[i].PermissionGroupIDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			referenced = append(referenced, id)
		}
	}
	names, err := permissionGroupNamesByID(r.Context(), tx, referenced, "")
	if err != nil {
		a.log.Error("failed to load permission group names for registration invites", "error", err)
		respondError(w, http.StatusInternalServerError, "无法加载邀请码")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "无法加载邀请码")
		return
	}
	for i := range items {
		item := &items[i]
		item.PermissionGroups = registrationInviteGroupSummaries(item.PermissionGroupIDs, names)
		for _, id := range item.PermissionGroupIDs {
			if _, ok := names[id]; !ok || !isAssignablePermissionGroupID(id) {
				item.UnavailableGroupIDs = append(item.UnavailableGroupIDs, id)
			}
		}
	}
	page := map[string]any{"items": items, "hasMore": hasMore}
	if includeSummary {
		page["total"] = summary.total
		page["remainingUses"] = summary.remainingUses
		page["statusCounts"] = summary.statusCounts
	}
	if hasMore {
		cursor := registrationInviteCursor{CreatedAt: lastCreatedAt, ID: items[len(items)-1].ID, Filter: filter}
		page["nextCursor"] = base64.RawURLEncoding.EncodeToString([]byte(jsonEncode(cursor)))
	}
	respondJSON(w, http.StatusOK, page)
}

func registrationInvitePage(params url.Values) (limit, offset int) {
	limit = registrationInviteDefaultPageSize
	if raw := strings.TrimSpace(params.Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > registrationInviteMaxPageSize {
		limit = registrationInviteMaxPageSize
	}
	if raw := strings.TrimSpace(params.Get("offset")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			offset = parsed
		}
	}
	return limit, offset
}

func decodeRegistrationInviteGroupIDs(raw string) ([]string, error) {
	if raw == "" {
		return []string{}, nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, err
	}
	if ids == nil {
		ids = []string{}
	}
	return ids, nil
}

func registrationInviteGroupSummaries(ids []string, names map[string]string) []PermissionGroupSummary {
	out := make([]PermissionGroupSummary, 0, len(ids))
	for _, id := range ids {
		name := names[id]
		if name == "" {
			name = id + "（已删除）"
		}
		out = append(out, PermissionGroupSummary{ID: id, Name: name})
	}
	return out
}

func permissionGroupNamesByID(ctx context.Context, tx *sql.Tx, ids []string, lock string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	// A full page can reference more groups than one SQL statement can bind.
	// Writers must acquire locks in a stable order even across chunk boundaries.
	if lock != "" {
		ids = slices.Clone(ids)
		slices.Sort(ids)
	}
	for batch := range slices.Chunk(ids, 500) {
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		query := "SELECT id,name FROM permission_groups WHERE id IN (?" + strings.Repeat(",?", len(batch)-1) + ")"
		if lock != "" {
			query += " ORDER BY id" + lock
		}
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = name
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (a *App) beginRegistrationInviteWrite(w http.ResponseWriter, r *http.Request) (*sql.Tx, lockedSession) {
	if user := currentUser(r); user == nil || user.Role != "admin" {
		respondError(w, http.StatusForbidden, "super administrator required")
		return nil, lockedSession{}
	}
	tx, _, session := a.beginAdminSessionWriteWithSession(w, r, "")
	return tx, session
}

type registrationInviteOptions struct {
	MaxUses            int      `json:"maxUses"`
	PermissionGroupIDs []string `json:"permissionGroupIds"`
}

// Empty lists intentionally use the default group. Dropping invalid elements
// could silently turn an explicit group selection into that default.
func validInviteGroupSelection(ids []string) bool {
	return slices.Equal(ids, cleanIDList(ids))
}

func (opts registrationInviteOptions) validate() error {
	if !validInviteGroupSelection(opts.PermissionGroupIDs) {
		return errors.New("用户组列表无效，请检查空值或重复项")
	}
	if opts.MaxUses < 1 || opts.MaxUses > registrationInviteMaxUses {
		return errors.New("可用次数必须在 1 到 1000000 之间")
	}
	return nil
}

func (a *App) handleCreateRegistrationInvite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		registrationInviteOptions
		Code string `json:"code"`
	}
	if err := decodeJSONWithLimit(r, &req, 8<<10); err != nil {
		badRequest(w, err)
		return
	}
	if err := req.validate(); err != nil {
		badRequest(w, err)
		return
	}
	req.PermissionGroupIDs = cleanIDList(req.PermissionGroupIDs)
	code := strings.TrimSpace(req.Code)
	if code != "" {
		normalized, err := normalizeRegistrationInviteCode(code)
		if err != nil {
			badRequest(w, err)
			return
		}
		code = normalized
	}
	tx, session := a.beginRegistrationInviteWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	items := a.insertRegistrationInvites(w, r, tx, req.registrationInviteOptions, 1, code)
	if items == nil {
		return
	}
	if !a.commitSessionWrite(w, tx, session, "创建邀请码失败") {
		return
	}
	a.auditInviteCreation(r, items)
	respondJSON(w, http.StatusCreated, items[0])
}

func (a *App) handleBatchCreateRegistrationInvites(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		registrationInviteOptions
		Count           int    `json:"count"`
		CurrentPassword string `json:"currentPassword"`
		TwoFactorCode   string `json:"twoFactorCode"`
	}
	if err := decodeJSONWithLimit(r, &req, 8<<10); err != nil {
		badRequest(w, err)
		return
	}
	if err := req.validate(); err != nil {
		badRequest(w, err)
		return
	}
	if req.Count < 1 || req.Count > 100 {
		badRequest(w, errors.New("一次可生成 1 到 100 个邀请码"))
		return
	}
	req.PermissionGroupIDs = cleanIDList(req.PermissionGroupIDs)
	var items []RegistrationInvite
	write := func(tx *sql.Tx) bool {
		items = a.insertRegistrationInvites(w, r, tx, req.registrationInviteOptions, req.Count, "")
		return items != nil
	}
	if a.writeWithSessionReauth(w, r, currentUser(r), req.CurrentPassword, req.TwoFactorCode, requireSuperAdminTx(w), write) {
		a.auditInviteCreation(r, items)
		respondJSON(w, http.StatusCreated, map[string]any{"items": items})
	}
}

// Call only for inserts and non-no-op edits. An incomplete write must
// roll back the entire operation, including any second factor consumption.
func writeInviteRows(ctx context.Context, tx *sql.Tx, want int, query string, args ...any) error {
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != int64(want) {
		return fmt.Errorf("invite write affected %d rows, expected %d", n, want)
	}
	return nil
}

// All codes in a batch share the same locked group snapshot. Only the
// single-invite endpoint accepts a caller-supplied code.
func (a *App) insertRegistrationInvites(w http.ResponseWriter, r *http.Request, tx *sql.Tx, opts registrationInviteOptions, count int, customCode string) []RegistrationInvite {
	groupIDs := opts.PermissionGroupIDs
	names, err := permissionGroupNamesByID(r.Context(), tx, groupIDs, a.permissionGroupWriteLock())
	if err != nil {
		respondError(w, http.StatusInternalServerError, "无法加载邀请码用户组")
		return nil
	}
	for _, id := range groupIDs {
		if _, ok := names[id]; !ok || !isAssignablePermissionGroupID(id) {
			badRequest(w, fmt.Errorf("%w: %s", errPermissionGroupNotAssignable, id))
			return nil
		}
	}
	now := a.now().UTC()
	nowText := now.Format(registrationInviteTimestampLayout)
	groups := registrationInviteGroupSummaries(groupIDs, names)
	raw := jsonEncode(groupIDs)
	user := currentUser(r)
	items := make([]RegistrationInvite, count)
	args := make([]any, 0, 8*count)
	for i := range items {
		code := customCode
		if code == "" {
			code = "INV-" + strings.ToUpper(randomToken()[:12])
		}
		item := RegistrationInvite{
			ID: newID("inv"), Code: code, MaxUses: opts.MaxUses, RemainingUses: opts.MaxUses,
			PermissionGroupIDs: groupIDs, PermissionGroups: groups, CreatedByEmail: user.Email, CreatedAt: now,
		}
		item.Revision = inviteRevision(item.ID, item.MaxUses, 0, raw)
		items[i] = item
		args = append(args, item.ID, item.Code, item.MaxUses, 0, raw, user.ID, nowText, nowText)
	}
	values := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?),", count), ",")
	err = writeInviteRows(r.Context(), tx, count, `INSERT INTO registration_invites(id,code,max_uses,used_count,permission_group_ids_json,created_by,created_at,updated_at) VALUES `+values, args...)
	if err != nil {
		if isUniqueViolation(err) {
			respondError(w, http.StatusConflict, "该邀请码已存在")
			return nil
		}
		respondError(w, http.StatusInternalServerError, "创建邀请码失败")
		return nil
	}
	return items
}

type registrationInviteEdit struct {
	ExpectedMaxUses   int    `json:"expectedMaxUses"`
	ExpectedUsedCount *int   `json:"expectedUsedCount"`
	CurrentPassword   string `json:"currentPassword"`
	TwoFactorCode     string `json:"twoFactorCode"`
}

func (req registrationInviteEdit) validCounts() bool {
	return req.ExpectedMaxUses >= 1 && req.ExpectedMaxUses <= registrationInviteMaxUses && req.ExpectedUsedCount != nil && *req.ExpectedUsedCount >= 0 && *req.ExpectedUsedCount <= req.ExpectedMaxUses
}

// Serialize edits with redemption and recheck both counters under the same lock.
func (a *App) editRegistrationInvite(w http.ResponseWriter, r *http.Request, req registrationInviteEdit, write func(*sql.Tx, string, string) bool) bool {
	id := chi.URLParam(r, "id")
	update := func(tx *sql.Tx) bool {
		ctx := r.Context()
		query := "SELECT max_uses,used_count,permission_group_ids_json FROM registration_invites WHERE id=?" + a.permissionGroupWriteLock()
		var previous, used int
		var raw string
		err := tx.QueryRowContext(ctx, query, id).Scan(&previous, &used, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "邀请码不存在")
			return false
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "无法加载邀请码")
			return false
		}
		if previous != req.ExpectedMaxUses || used != *req.ExpectedUsedCount {
			respondError(w, http.StatusConflict, "邀请码用量已变更，请刷新后重试")
			return false
		}
		return write(tx, id, raw)
	}
	return a.writeWithSessionReauth(w, r, currentUser(r), req.CurrentPassword, req.TwoFactorCode, requireSuperAdminTx(w), update)
}

// 调额只修改使用上限，保留原码、授权组和核销历史。客户端必须回传
// 列表中看到的两个计数，避免在他人调额或新用户注册后意外重开邀请码。
func (a *App) handleUpdateRegistrationInvite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		MaxUses int `json:"maxUses"`
		registrationInviteEdit
	}
	if err := decodeJSONWithLimit(r, &req, 8<<10); err != nil {
		badRequest(w, err)
		return
	}
	if !req.validCounts() {
		badRequest(w, errors.New("请提供原使用上限和已使用次数"))
		return
	}
	if req.MaxUses < 1 || req.MaxUses > registrationInviteMaxUses || req.MaxUses < *req.ExpectedUsedCount {
		badRequest(w, errors.New("使用上限须在 1 到 1000000 之间且不得低于已使用次数"))
		return
	}
	update := func(tx *sql.Tx, id, raw string) bool {
		ctx := r.Context()
		previous := req.ExpectedMaxUses
		if previous == req.MaxUses {
			return true
		}
		if req.MaxUses > previous {
			groups, err := decodeRegistrationInviteGroupIDs(raw)
			if err != nil {
				respondError(w, http.StatusInternalServerError, "无法加载邀请码用户组")
				return false
			}
			if !validInviteGroupSelection(groups) {
				respondError(w, http.StatusConflict, "邀请码绑定的用户组已失效，无法增加使用次数")
				return false
			}
			if err := a.validateAssignableGroupIDsTx(ctx, tx, groups); err != nil {
				if errors.Is(err, errPermissionGroupNotAssignable) {
					respondError(w, http.StatusConflict, "邀请码绑定的用户组已失效，无法增加使用次数")
				} else {
					respondError(w, http.StatusInternalServerError, "无法加载邀请码用户组")
				}
				return false
			}
		}
		now := a.now().UTC().Format(registrationInviteTimestampLayout)
		if err := writeInviteRows(ctx, tx, 1, "UPDATE registration_invites SET max_uses=?,updated_at=? WHERE id=?", req.MaxUses, now, id); err != nil {
			respondError(w, http.StatusInternalServerError, "调整邀请码使用上限失败")
			return false
		}
		return true
	}
	if a.editRegistrationInvite(w, r, req.registrationInviteEdit, update) {
		if req.MaxUses != req.ExpectedMaxUses {
			a.auditAdmin(r, "invite.update", chi.URLParam(r, "id"), "maxUses")
		}
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "maxUses": req.MaxUses, "usedCount": *req.ExpectedUsedCount, "remainingUses": req.MaxUses - *req.ExpectedUsedCount})
	}
}

func (a *App) handleDeleteRegistrationInvite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tx, session := a.beginRegistrationInviteWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(r.Context(), `DELETE FROM registration_invites WHERE id=?`, chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusInternalServerError, "删除邀请码失败")
		return
	}
	affected, err := result.RowsAffected()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "删除邀请码失败")
		return
	}
	if affected != 1 {
		respondError(w, http.StatusNotFound, "邀请码不存在")
		return
	}
	if !a.commitSessionWrite(w, tx, session, "删除邀请码失败") {
		return
	}
	a.auditAdmin(r, "invite.delete", chi.URLParam(r, "id"))
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func normalizeRegistrationInviteCode(value string) (string, error) {
	code := strings.ToUpper(strings.TrimSpace(value))
	if len(code) < 4 || len(code) > 64 {
		return "", errors.New("邀请码长度必须在 4 到 64 个字符之间")
	}
	for _, char := range code {
		if (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '-' || char == '_' {
			continue
		}
		return "", errors.New("邀请码只能包含字母、数字、短横线和下划线")
	}
	return code, nil
}

func (a *App) validateRegistrationInvite(ctx context.Context, code string) error {
	normalized, err := normalizeRegistrationInviteCode(code)
	if err != nil {
		return errRegistrationInviteInvalid
	}
	var available int
	if err := a.db.QueryRowContext(ctx, `SELECT 1 FROM registration_invites WHERE code=? AND used_count<max_uses`, normalized).Scan(&available); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errRegistrationInviteInvalid
		}
		return err
	}
	return nil
}

// consumeRegistrationInviteTx atomically spends one use of the code and returns
// the permission groups it grants.
//
// The conditional UPDATE plus RowsAffected check is what prevents concurrent
// registrations from over-spending a code; the group IDs are read inside the same
// transaction so they cannot change between the two steps.
func (a *App) consumeRegistrationInviteTx(ctx context.Context, tx *sql.Tx, code string) ([]string, error) {
	normalized, err := normalizeRegistrationInviteCode(code)
	if err != nil {
		return nil, errRegistrationInviteInvalid
	}
	now := a.now().UTC().Format(registrationInviteTimestampLayout)
	result, err := tx.ExecContext(ctx, `UPDATE registration_invites SET used_count=used_count+1,updated_at=?
		WHERE code=? AND used_count<max_uses`, now, normalized)
	if err != nil {
		return nil, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected != 1 {
		return nil, errRegistrationInviteInvalid
	}
	var groupIDsJSON string
	if err := tx.QueryRowContext(ctx, `SELECT permission_group_ids_json FROM registration_invites WHERE code=?`, normalized).Scan(&groupIDsJSON); err != nil {
		return nil, err
	}
	groupIDs, err := decodeRegistrationInviteGroupIDs(groupIDsJSON)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errRegistrationInviteGroupUnavailable, err)
	}
	if !validInviteGroupSelection(groupIDs) {
		return nil, errRegistrationInviteGroupUnavailable
	}
	// Re-validate: a group bound at creation time may have been deleted since.
	// Failing loudly is deliberate — silently downgrading the user to the default
	// group would leave them believing they hold rights they do not.
	if err := a.validateAssignableGroupIDsTx(ctx, tx, groupIDs); err != nil {
		if errors.Is(err, errPermissionGroupNotAssignable) {
			return nil, fmt.Errorf("%w: %v", errRegistrationInviteGroupUnavailable, err)
		}
		return nil, err
	}
	return groupIDs, nil
}

// Only future registrations inherit the replacement. An explicit [] restores
// default membership. Omitted, null or blank entries must never do that.
func (a *App) handleUpdateRegistrationInviteGroups(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		registrationInviteEdit
		ExpectedGroupIDs []string `json:"expectedPermissionGroupIds"`
		GroupIDs         []string `json:"permissionGroupIds"`
	}
	// Allow room for both the previous and replacement lists.
	if err := decodeJSONWithLimit(r, &req, 20<<10); err != nil {
		badRequest(w, err)
		return
	}
	if !req.validCounts() || req.ExpectedGroupIDs == nil || req.GroupIDs == nil {
		badRequest(w, errors.New("请提供原用量、原用户组和新的用户组列表"))
		return
	}
	if !validInviteGroupSelection(req.GroupIDs) || len(jsonEncode(req.GroupIDs)) > 8<<10 {
		badRequest(w, errors.New("用户组列表无效，请检查空值、重复项或长度"))
		return
	}
	var groups []PermissionGroupSummary
	update := func(tx *sql.Tx, id, raw string) bool {
		previous, err := decodeRegistrationInviteGroupIDs(raw)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "无法加载邀请码用户组")
			return false
		}
		if !slices.Equal(previous, req.ExpectedGroupIDs) {
			respondError(w, http.StatusConflict, "邀请码绑定的用户组已变更，请刷新后重试")
			return false
		}
		names, err := permissionGroupNamesByID(r.Context(), tx, req.GroupIDs, a.permissionGroupWriteLock())
		if err != nil {
			respondError(w, http.StatusInternalServerError, "无法加载邀请码用户组")
			return false
		}
		for _, groupID := range req.GroupIDs {
			if _, ok := names[groupID]; !ok || !isAssignablePermissionGroupID(groupID) {
				badRequest(w, errPermissionGroupNotAssignable)
				return false
			}
		}
		groups = registrationInviteGroupSummaries(req.GroupIDs, names)
		if slices.Equal(previous, req.GroupIDs) {
			return true
		}
		now := a.now().UTC().Format(registrationInviteTimestampLayout)
		if err := writeInviteRows(r.Context(), tx, 1, "UPDATE registration_invites SET permission_group_ids_json=?,updated_at=? WHERE id=?", jsonEncode(req.GroupIDs), now, id); err != nil {
			respondError(w, http.StatusInternalServerError, "调整邀请码用户组失败")
			return false
		}
		return true
	}
	if a.editRegistrationInvite(w, r, req.registrationInviteEdit, update) {
		if !slices.Equal(req.ExpectedGroupIDs, req.GroupIDs) {
			a.auditAdmin(r, "invite.update", chi.URLParam(r, "id"), "permissionGroupIds")
		}
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "permissionGroupIds": req.GroupIDs, "permissionGroups": groups})
	}
}

// Like DELETE /{id}, revoking codes leaves previously registered users intact.
// Lock all selected codes in a consistent order and check the entire snapshot
// before deletion. A rollback also restores the administrator's TOTP counter.
func (a *App) handleRevokeRegistrationInvites(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Items []struct {
			ID       string `json:"id"`
			Revision string `json:"revision"`
		} `json:"items"`
		CurrentPassword string `json:"currentPassword"`
		TwoFactorCode   string `json:"twoFactorCode"`
	}
	if err := decodeJSONWithLimit(r, &req, 24<<10); err != nil {
		badRequest(w, err)
		return
	}
	if len(req.Items) < 1 || len(req.Items) > 100 {
		badRequest(w, errors.New("一次可撤销 1 到 100 个邀请码"))
		return
	}
	expected := make(map[string]string, len(req.Items))
	args := make([]any, 0, len(req.Items))
	for _, item := range req.Items {
		id := item.ID
		if id == "" || len(id) > 64 || strings.TrimSpace(id) != id || strings.ContainsRune(id, 0) || expected[id] != "" || len(item.Revision) != 64 {
			badRequest(w, errors.New("请选择有效且不重复的邀请码并提供版本"))
			return
		}
		args = append(args, id)
		expected[id] = item.Revision
	}
	where := " WHERE id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(args)), ",") + ")"
	write := func(tx *sql.Tx) bool {
		ctx := r.Context()
		failed := func() bool {
			respondError(w, http.StatusInternalServerError, "批量撤销邀请码失败")
			return false
		}
		conflict := func() bool {
			respondError(w, http.StatusConflict, "邀请码已变更或删除，请刷新后重试")
			return false
		}
		rows, err := tx.QueryContext(ctx, "SELECT id,max_uses,used_count,permission_group_ids_json FROM registration_invites"+where+" ORDER BY id"+a.permissionGroupWriteLock(), args...)
		if err != nil {
			return failed()
		}
		defer rows.Close()
		for rows.Next() {
			var id, raw string
			var limit, used int
			if err := rows.Scan(&id, &limit, &used, &raw); err != nil {
				return failed()
			}
			if expected[id] != inviteRevision(id, limit, used, raw) {
				return conflict()
			}
			delete(expected, id)
		}
		if rows.Err() != nil || rows.Close() != nil {
			return failed()
		}
		if len(expected) > 0 {
			return conflict()
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM registration_invites"+where, args...)
		if err != nil {
			return failed()
		}
		n, err := result.RowsAffected()
		if err != nil {
			return failed()
		}
		if n != int64(len(args)) {
			return conflict()
		}
		return true
	}
	if a.writeWithSessionReauth(w, r, currentUser(r), req.CurrentPassword, req.TwoFactorCode, requireSuperAdminTx(w), write) {
		ids := make([]string, len(req.Items))
		for i, item := range req.Items {
			ids[i] = item.ID
		}
		a.auditAdminTargets(r, "invite.revoke", ids)
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": len(args)})
	}
}
