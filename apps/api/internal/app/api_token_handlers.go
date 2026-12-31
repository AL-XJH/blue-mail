package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const defaultAPITokenTTL = 90 * 24 * time.Hour
const apiTokenExpiryWarning = 7 * 24 * time.Hour

var validAPITokenScopes = map[string]bool{
	"*":                    true,
	"domains:read":         true,
	"domains:write":        true,
	"mailboxes:read":       true,
	"mailboxes:write":      true,
	"messages:read":        true,
	"messages:send":        true,
	"messages:manage":      true,
	"users:reset-password": true,
	"aliases:read":         true,
	"aliases:write":        true,
	"dns:read":             true,
	"dns:check":            true,
}

// 保留名称和使用记录，永久销毁旧凭据。普通禁用只改 disabled，仍可再认证后启用。
func (a *App) revokeUserAPITokensTx(ctx context.Context, tx *sql.Tx, now, userID string) error {
	_, err := a.revokeAPITokensTx(ctx, tx, now, userID, nil)
	return err
}

// Only nil means account-wide revocation. Never re-stamp
// already revoked rows on retry, including after a password change.
func (a *App) revokeAPITokensTx(ctx context.Context, tx *sql.Tx, now, userID string, ids []string) (int64, error) {
	marker := "'revoked:'||id"
	if a.config().DBDriver == databaseDriverMySQL {
		marker = "CONCAT('revoked:',id)"
	}
	scope := "user_id=?"
	args := []any{now, userID}
	if ids != nil {
		if len(ids) == 0 {
			return 0, sql.ErrNoRows
		}
		scope += " AND id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	query := "UPDATE api_tokens SET disabled=1,token_hash=" + marker + ",updated_at=? WHERE " + scope + " AND (disabled<>1 OR token_hash NOT LIKE 'revoked:%')"
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	// RowsAffected excludes valid retries. Check the final state as well as
	// ownership so a suppressed write cannot look like a successful retry,
	// including during account-wide password resets.
	var found, revoked int64
	check := "SELECT COUNT(*),COUNT(CASE WHEN disabled=1 AND token_hash LIKE 'revoked:%' THEN 1 END) FROM api_tokens WHERE " + scope
	if err := tx.QueryRowContext(ctx, check, args[1:]...).Scan(&found, &revoked); err != nil {
		return 0, err
	}
	if ids != nil && found != int64(len(ids)) {
		return 0, sql.ErrNoRows
	}
	if found != revoked {
		return 0, errors.New("incomplete api token revocation")
	}
	return n, nil
}

// Recheck selected inventory cutoffs under the revocation locks. A token ID
// survives both rotation and renewal. Unreadable dates never match a cutoff.
func (a *App) checkAPITokenCutoffsTx(ctx context.Context, tx *sql.Tx, userID string, ids []string, inactiveBefore, expiresBefore time.Time) (bool, error) {
	if len(ids) == 0 {
		return false, sql.ErrNoRows
	}
	args := []any{userID}
	for _, id := range ids {
		args = append(args, id)
	}
	params := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	query := "SELECT " + apiTokenViewColumns + " FROM api_tokens WHERE user_id=? AND id IN (" + params + ") ORDER BY id"
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found, matches := 0, true
	for rows.Next() {
		item, err := scanAPIToken(rows)
		if err != nil {
			return false, err
		}
		found++
		// Already revoked rows are idempotent retries even if revocation
		// itself bumped updated_at past the cutoff.
		if item.Revoked {
			continue
		}
		if !inactiveBefore.IsZero() && !item.inactiveBefore(inactiveBefore) || !expiresBefore.IsZero() && !item.expiresBefore(expiresBefore) {
			matches = false
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if found != len(ids) {
		return false, sql.ErrNoRows
	}
	return matches, nil
}

func (a *App) handleRevokeAPITokens(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		TokenID         json.RawMessage `json:"tokenId"`
		TokenIDs        json.RawMessage `json:"tokenIds"`
		InactiveBefore  json.RawMessage `json:"inactiveBefore"`
		ExpiresBefore   json.RawMessage `json:"expiresBefore"`
		All             bool            `json:"all"`
		CurrentPassword string          `json:"currentPassword"`
		TwoFactorCode   string          `json:"twoFactorCode"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	var ids []string
	switch {
	case req.TokenIDs != nil:
		if req.All || req.TokenID != nil || json.Unmarshal(req.TokenIDs, &ids) != nil || len(ids) < 1 || len(ids) > 100 {
			respondError(w, http.StatusBadRequest, "请单独选择 1 到 100 个 API Token")
			return
		}
	case (req.TokenID != nil) == req.All:
		respondError(w, http.StatusBadRequest, "请选择要撤销的 API Token 或全部撤销")
		return
	case !req.All:
		var id string
		if json.Unmarshal(req.TokenID, &id) != nil {
			respondError(w, http.StatusBadRequest, "请选择有效的 API Token")
			return
		}
		ids = []string{id}
	}
	var before time.Time
	if req.InactiveBefore != nil && (req.All || json.Unmarshal(req.InactiveBefore, &before) != nil || before.IsZero() || before.After(a.now())) {
		respondError(w, http.StatusBadRequest, "inactiveBefore 仅适用于指定的 API Token，须为不晚于当前时间的 RFC3339 时间")
		return
	}
	var expiresBefore time.Time
	if req.ExpiresBefore != nil && (req.All || json.Unmarshal(req.ExpiresBefore, &expiresBefore) != nil || expiresBefore.IsZero()) {
		respondError(w, http.StatusBadRequest, "expiresBefore 仅适用于指定的 API Token，须为 RFC3339 时间")
		return
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || len(id) > 64 || strings.TrimSpace(id) != id || strings.ContainsRune(id, 0) || seen[id] {
			respondError(w, http.StatusBadRequest, "请选择有效且不重复的 API Token")
			return
		}
		seen[id] = true
	}
	user := currentUser(r)
	var revoked int64
	write := func(tx *sql.Tx) bool {
		var err error
		if !before.IsZero() || !expiresBefore.IsZero() {
			var matches bool
			matches, err = a.checkAPITokenCutoffsTx(r.Context(), tx, user.ID, ids, before, expiresBefore)
			if err == nil && !matches {
				respondError(w, http.StatusConflict, "所选 API Token 不再符合时间筛选条件或时间不明，未撤销任何 Token，请刷新后重试")
				return false
			}
		}
		if err == nil {
			revoked, err = a.revokeAPITokensTx(r.Context(), tx, a.now().UTC().Format(time.RFC3339Nano), user.ID, ids)
		}
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "api token not found")
			return false
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to revoke api tokens")
			return false
		}
		return true
	}
	if a.writeWithSessionReauth(w, r, user, req.CurrentPassword, req.TwoFactorCode, nil, write) {
		a.auditTokenRevocation(r, ids, revoked)
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": revoked})
	}
}

const apiTokenViewColumns = "id,name,last_used_at,expires_at,disabled,scopes_json,created_at,updated_at,CASE WHEN token_hash LIKE 'revoked:%' THEN 1 ELSE 0 END"

type apiTokenListFilter struct {
	status, scope, usage, query          string
	sortBy, sortOrder                    string
	expires, created, lastUsed, activity accountTimeRange
	limit, offset                        int
}

func parseAPITokenListFilter(r *http.Request) (apiTokenListFilter, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return apiTokenListFilter{}, errors.New("invalid api token query")
	}
	f := apiTokenListFilter{
		status:    strings.TrimSpace(q.Get("status")),
		scope:     strings.ToLower(strings.TrimSpace(q.Get("scope"))),
		usage:     strings.TrimSpace(q.Get("usage")),
		query:     strings.ToLower(strings.TrimSpace(q.Get("q"))),
		sortBy:    strings.TrimSpace(q.Get("sortBy")),
		sortOrder: strings.ToLower(strings.TrimSpace(q.Get("sortOrder"))),
	}
	if f.sortBy == "" {
		f.sortBy = "createdAt"
	}
	if f.sortOrder == "" {
		f.sortOrder = "desc"
	}
	switch f.sortBy {
	case "createdAt", "name", "lastUsedAt", "lastActivityAt", "expiresAt":
	default:
		return f, errors.New("sortBy must be createdAt, name, lastUsedAt, lastActivityAt or expiresAt")
	}
	if f.sortOrder != "asc" && f.sortOrder != "desc" {
		return f, errors.New("sortOrder must be asc or desc")
	}
	switch f.status {
	case "", "active", "soon", "disabled", "expired", "revoked":
	default:
		return f, errors.New("status must be active, soon, disabled, expired or revoked")
	}
	if f.scope != "" && !validAPITokenScopes[f.scope] {
		return f, errors.New("invalid api token scope")
	}
	if f.usage != "" && f.usage != "used" && f.usage != "unused" && f.usage != "invalid" {
		return f, errors.New("usage must be used, unused or invalid")
	}
	if len([]rune(f.query)) > 80 {
		return f, errors.New("query cannot exceed 80 characters")
	}
	// Older clients send an empty expiry cutoff when the filter is cleared.
	if len(q["expiresBefore"]) == 1 && strings.TrimSpace(q.Get("expiresBefore")) == "" {
		q.Del("expiresBefore")
	}
	for _, bounds := range []struct {
		from, before string
		dst          *accountTimeRange
	}{
		{"createdFrom", "createdBefore", &f.created},
		{"expiresFrom", "expiresBefore", &f.expires},
		{"lastUsedFrom", "lastUsedBefore", &f.lastUsed},
		{"lastActivityFrom", "inactiveBefore", &f.activity},
	} {
		for _, key := range []string{bounds.from, bounds.before} {
			if len(q[key]) == 1 {
				q.Set(key, strings.TrimSpace(q.Get(key)))
			}
		}
		*bounds.dst, err = parseAccountTimeRange(q, bounds.from, bounds.before)
		if err != nil {
			return f, err
		}
	}
	if raw := q.Get("limit"); raw != "" {
		f.limit, err = strconv.Atoi(raw)
		if err != nil || f.limit < 1 || f.limit > 500 {
			return f, errors.New("limit must be between 1 and 500")
		}
	}
	if raw := q.Get("offset"); raw != "" {
		f.offset, err = strconv.Atoi(raw)
		if err != nil || f.offset < 0 {
			return f, errors.New("offset must be a non-negative integer")
		}
	}
	return f, nil
}

func (item apiTokenSnapshot) usage() string {
	switch {
	case item.invalidLastUsed:
		return "invalid"
	case item.LastUsedAt != nil:
		return "used"
	default:
		return "unused"
	}
}

// Rotation clears last_used_at but retains the original creation date. Count
// metadata changes as activity too, so a fresh credential cannot look idle.
// A malformed stored timestamp leaves activity unknown, even for an old token.
func (item apiTokenSnapshot) lastActivityAt() time.Time {
	if item.CreatedAt.IsZero() || item.UpdatedAt.IsZero() || item.invalidLastUsed {
		return time.Time{}
	}
	latest := item.CreatedAt
	if item.UpdatedAt.After(latest) {
		latest = item.UpdatedAt
	}
	if item.LastUsedAt != nil && item.LastUsedAt.After(latest) {
		return *item.LastUsedAt
	}
	return latest
}

func (item apiTokenSnapshot) inactiveBefore(before time.Time) bool {
	activity := item.lastActivityAt()
	return !activity.IsZero() && activity.Before(before)
}

func (item apiTokenSnapshot) expiresBefore(before time.Time) bool {
	return item.ExpiresAt != nil && item.ExpiresAt.Before(before)
}

func (bounds accountTimeRange) containsOptional(stamp *time.Time) bool {
	if stamp == nil {
		return bounds == (accountTimeRange{})
	}
	return bounds.contains(*stamp)
}

func (f apiTokenListFilter) matchesExceptStatus(item apiTokenSnapshot) bool {
	// Never-used tokens have no last-use date. Use usage=unused with createdBefore for those.
	if !f.created.contains(item.CreatedAt) || !f.lastUsed.containsOptional(item.LastUsedAt) || !f.expires.containsOptional(item.ExpiresAt) {
		return false
	}
	if f.usage != "" && f.usage != item.usage() {
		return false
	}
	if f.scope != "" && !slices.Contains(item.Scopes, "*") && !slices.Contains(item.Scopes, f.scope) {
		return false
	}
	return f.query == "" || strings.Contains(strings.ToLower(item.Name), f.query)
}

func (a *App) handleListAPITokens(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	filter, err := parseAPITokenListFilter(r)
	if err != nil {
		badRequest(w, err)
		return
	}
	user := currentUser(r)
	now := a.now()
	query := "SELECT " + apiTokenViewColumns + " FROM api_tokens WHERE user_id=?"
	// Only NULL and empty timestamps mean never used. Leave parsing of
	// nonempty legacy values (including invalid dates) to the Go filter.
	switch {
	case filter.usage == "unused":
		query += " AND (last_used_at IS NULL OR last_used_at='')"
	case filter.usage == "used" || filter.lastUsed != (accountTimeRange{}):
		query += " AND last_used_at<>''"
	}
	rows, err := a.db.QueryContext(r.Context(), query, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list api tokens")
		return
	}
	defer rows.Close()
	type tokenView struct {
		APIToken
		Usage               string     `json:"usage"`
		Status              string     `json:"status"`
		LastActivityAt      *time.Time `json:"lastActivityAt,omitempty"`
		ExpiringSoon        bool       `json:"expiringSoon"`
		LastUsedUnknown     bool       `json:"lastUsedUnknown,omitempty"`
		rawScopes, sortName string
	}
	// Compare parsed times to preserve ordering across offsets and precision.
	// Keep absent timestamps last in either direction.
	descending := filter.sortOrder == "desc"
	compare := func(a, b tokenView) int {
		var c int
		switch filter.sortBy {
		case "name":
			c = strings.Compare(a.sortName, b.sortName)
		case "lastUsedAt", "lastActivityAt", "expiresAt":
			left, right := a.LastUsedAt, b.LastUsedAt
			if filter.sortBy == "expiresAt" {
				left, right = a.ExpiresAt, b.ExpiresAt
			} else if filter.sortBy == "lastActivityAt" {
				left, right = a.LastActivityAt, b.LastActivityAt
			}
			switch {
			case left == nil && right != nil:
				return 1
			case left != nil && right == nil:
				return -1
			case left != nil:
				c = left.Compare(*right)
			}
		default:
			c = a.CreatedAt.Compare(b.CreatedAt)
		}
		if c == 0 {
			c = strings.Compare(a.ID, b.ID)
		}
		if descending {
			return -c
		}
		return c
	}

	// Every match contributes to the counts. For a bounded page, periodically
	// discard candidates ranked past its end. Later rows can only push them
	// further down. Never allocate based on a caller-supplied offset.
	keep := math.MaxInt
	if filter.limit > 0 && filter.offset <= math.MaxInt-filter.limit {
		keep = filter.offset + filter.limit
	}
	items := []tokenView{}
	total := 0
	// Counts for switching status tabs use all other filters, before pagination.
	statusCounts := map[string]int{"active": 0, "disabled": 0, "expired": 0, "revoked": 0}
	// Soon is a subset of active, so keep the four status counts disjoint.
	expiringSoonCount := 0
	warningUntil := now.Add(apiTokenExpiryWarning)
	var nextChangeAt time.Time
	// Neighboring tokens often share the same scope list. Keep only the
	// last decoded value, local to this request and read-only throughout.
	var lastScopes string
	var scopes []string
	var fields apiTokenFields
	for rows.Next() {
		snapshot, err := fields.scan(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan api tokens")
			return
		}
		// The same strict expiry boundary as authenticateAPIToken, including
		// historical timestamps with offsets or variable fractional precision.
		status := "active"
		switch {
		case snapshot.Revoked:
			status = "revoked"
		case snapshot.Disabled:
			status = "disabled"
		case snapshot.ExpiresAt == nil || !snapshot.ExpiresAt.After(now):
			status = "expired"
		}
		// Decode scopes only for the returned page unless needed for filtering.
		if filter.scope != "" {
			if snapshot.rawScopes != lastScopes {
				lastScopes = snapshot.rawScopes
				scopes = jsonDecodeSlice(lastScopes)
			}
			snapshot.Scopes = scopes
		}
		if !filter.matchesExceptStatus(snapshot) {
			continue
		}
		var activity *time.Time
		if filter.activity != (accountTimeRange{}) || filter.sortBy == "lastActivityAt" {
			if t := snapshot.lastActivityAt(); !t.IsZero() {
				activity = &t
			}
			if !filter.activity.containsOptional(activity) {
				continue
			}
		}
		statusCounts[status]++
		soon := status == "active" && !snapshot.ExpiresAt.After(warningUntil)
		if soon {
			expiringSoonCount++
		}
		// A token outside the visible page can enter the warning window,
		// expire, or become ineligible for re-enabling while the list is open.
		if expiry := snapshot.ExpiresAt; !snapshot.Revoked && expiry != nil && expiry.After(now) {
			change := *expiry
			if status == "active" && !soon {
				change = change.Add(-apiTokenExpiryWarning)
			}
			if nextChangeAt.IsZero() || change.Before(nextChangeAt) {
				nextChangeAt = change
			}
		}
		if filter.status == "soon" {
			if !soon {
				continue
			}
		} else if filter.status != "" && filter.status != status {
			continue
		}
		total++
		view := tokenView{APIToken: snapshot.APIToken, Status: status, Usage: snapshot.usage(), ExpiringSoon: soon, LastActivityAt: activity, LastUsedUnknown: snapshot.invalidLastUsed, rawScopes: snapshot.rawScopes}
		if filter.sortBy == "name" {
			view.sortName = strings.ToLower(view.Name)
		}
		// Once sorted, the retained prefix is an upper bound on the rank
		// of later candidates. Counts above still cover every matching row.
		if len(items) >= keep && compare(view, items[keep-1]) >= 0 {
			continue
		}
		items = append(items, view)
		if len(items) == keep || len(items)/2 >= keep {
			slices.SortFunc(items, compare)
			items = items[:keep]
		}
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list api tokens")
		return
	}
	slices.SortFunc(items, compare)
	items = items[min(filter.offset, len(items)):]
	hasMore := filter.limit > 0 && total-filter.offset > filter.limit
	if hasMore {
		items = items[:filter.limit]
	}
	// Keep metadata stable across sort modes. Defer work that did not affect
	// sorting or filtering until the result has been paginated.
	for i := range items {
		if filter.scope == "" {
			items[i].Scopes = jsonDecodeSlice(items[i].rawScopes)
		}
		if items[i].LastActivityAt == nil && !items[i].LastUsedUnknown {
			if t := (apiTokenSnapshot{APIToken: items[i].APIToken}).lastActivityAt(); !t.IsZero() {
				items[i].LastActivityAt = &t
			}
		}
	}
	out := map[string]any{"items": items, "total": total, "hasMore": hasMore, "statusCounts": statusCounts, "expiringSoonCount": expiringSoonCount}
	if !nextChangeAt.IsZero() {
		out["nextChangeAt"] = nextChangeAt.UTC()
	}
	respondJSON(w, http.StatusOK, out)
}

// writeAPITokenWithReauth 是签发/加强 API token 前的统一再认证：密码 + 开了
// 两步验证时的动态码，共用改密/2FA 的失败计数与锁定。只验密码等于给 2FA 用户
// 留一条 90 天的替代路径——持有他人会话的人可以签一枚 token 然后彻底不需要 2FA。
func (a *App) writeAPITokenWithReauth(w http.ResponseWriter, r *http.Request, user *User, password, code string, scopes []string, write func(*sql.Tx) bool) bool {
	authorize := func(tx *sql.Tx, role string) bool {
		auth, err := authorizationForUserWith(r.Context(), tx, user.ID, role)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load permissions")
			return false
		}
		if err := authorizeAPITokenScopes(&User{Role: role, Permissions: auth.Permissions}, scopes); err != nil {
			respondError(w, http.StatusForbidden, err.Error())
			return false
		}
		return true
	}
	return a.writeWithSessionReauth(w, r, user, password, code, authorize, write)
}

func (a *App) handleCreateAPIToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user := currentUser(r)
	var req struct {
		Name            string          `json:"name"`
		ExpiresAt       string          `json:"expiresAt"`
		Scopes          json.RawMessage `json:"scopes"`
		CurrentPassword string          `json:"currentPassword"`
		TwoFactorCode   string          `json:"twoFactorCode"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		badRequest(w, errors.New("name is required"))
		return
	}
	if len([]rune(name)) > 80 {
		badRequest(w, errors.New("name cannot exceed 80 characters"))
		return
	}
	expiresAt, err := parseOptionalFutureTime(req.ExpiresAt, a.now().UTC())
	if err != nil {
		badRequest(w, err)
		return
	}
	if expiresAt == nil {
		defaultExpiry := a.now().UTC().Add(defaultAPITokenTTL)
		expiresAt = &defaultExpiry
	}
	var requestedScopes []string
	if len(req.Scopes) > 0 {
		if string(req.Scopes) == "null" || json.Unmarshal(req.Scopes, &requestedScopes) != nil {
			badRequest(w, errors.New("scopes must be an array of strings"))
			return
		}
	} else {
		requestedScopes = nil
	}
	scopes, err := normalizeAPITokenScopes(requestedScopes)
	if err != nil {
		badRequest(w, err)
		return
	}
	if err := authorizeAPITokenScopes(user, scopes); err != nil {
		respondError(w, http.StatusForbidden, err.Error())
		return
	}
	id := newID("apt")
	token := "lq_" + randomToken()
	tokenHash := hashToken(token)
	var item APIToken
	create := func(tx *sql.Tx) bool {
		// Password verification and waiting for the user lock can outlast a
		// short validity window. Reject inside the transaction to roll back TOTP.
		nowTime := a.now().UTC()
		if !expiresAt.After(nowTime) {
			badRequest(w, errors.New("expiresAt must be in the future"))
			return false
		}
		now := nowTime.Format(time.RFC3339Nano)
		expiresValue := expiresAt.UTC().Format(time.RFC3339Nano)
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO api_tokens(id,user_id,name,token_hash,expires_at,disabled,scopes_json,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, id, user.ID, name, tokenHash, expiresValue, 0, jsonEncode(scopes), now, now); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to create api token")
			return false
		}
		saved, err := verifyIssuedAPIToken(r.Context(), tx, user.ID, id, tokenHash)
		if err != nil || saved.Name != name || !saved.ExpiresAt.Equal(*expiresAt) || !slices.Equal(saved.Scopes, scopes) {
			respondError(w, http.StatusInternalServerError, "failed to verify new api token")
			return false
		}
		if !saved.ExpiresAt.After(a.now()) {
			badRequest(w, errors.New("expiresAt must be in the future"))
			return false
		}
		item = saved
		return true
	}
	if !a.writeAPITokenWithReauth(w, r, user, req.CurrentPassword, req.TwoFactorCode, scopes, create) {
		return
	}
	a.auditAdmin(r, "api_token.create", id)
	respondJSON(w, http.StatusCreated, map[string]any{"token": token, "item": item})
}

func (a *App) handleUpdateAPIToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		respondError(w, http.StatusNotFound, "api token not found")
		return
	}
	var req struct {
		Name            *string   `json:"name"`
		ExpiresAt       *string   `json:"expiresAt"`
		Disabled        *bool     `json:"disabled"`
		Scopes          *[]string `json:"scopes"`
		CurrentPassword string    `json:"currentPassword"`
		TwoFactorCode   string    `json:"twoFactorCode"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	current, err := a.apiTokenSnapshotByID(r.Context(), user.ID, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "api token not found")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to load api token")
		return
	}
	if current.Revoked && req.Disabled != nil && !*req.Disabled {
		respondError(w, http.StatusConflict, "该 API Token 已永久撤销，请创建新 Token")
		return
	}
	name := current.Name
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
		if name == "" {
			badRequest(w, errors.New("name is required"))
			return
		}
		if len([]rune(name)) > 80 {
			badRequest(w, errors.New("name cannot exceed 80 characters"))
			return
		}
	}
	var nextExpiresAt *time.Time
	if req.ExpiresAt != nil {
		nextExpiresAt, err = parseOptionalFutureTime(*req.ExpiresAt, a.now().UTC())
		if err != nil {
			badRequest(w, err)
			return
		}
		if nextExpiresAt == nil {
			badRequest(w, errors.New("expiresAt must be an RFC3339 timestamp"))
			return
		}
	}
	disabled := current.Disabled
	if req.Disabled != nil {
		disabled = *req.Disabled
	}
	scopes := current.Scopes
	if req.Scopes != nil {
		scopes, err = normalizeAPITokenScopes(*req.Scopes)
		if err != nil {
			badRequest(w, err)
			return
		}
		if err := authorizeAPITokenScopes(user, scopes); err != nil {
			respondError(w, http.StatusForbidden, err.Error())
			return
		}
	}
	// 改权限、延长有效期、重新启用都是把一枚已存在的 token 变得更强；
	// 只凭会话就能做等于跳过 .171 给创建路径加的再认证：他人持有的会话可以把
	// 一枚已暴露的低权 token 升成 "*" 或让已撤销的 token 复活。降权、
	// 改名、禁用是纯收敛操作，不要求密码。
	// 无法解析的旧到期时间在鉴权时按过期处理，修复成未来时间也会恢复访问。
	needsReauth := nextExpiresAt != nil && (current.ExpiresAt == nil || nextExpiresAt.After(*current.ExpiresAt))
	// #27：只有扩权（出现当前没有的 scope）才要求再认证；收窄是收敛操作。
	if req.Scopes != nil && !apiTokenScopesSubset(scopes, current.Scopes) {
		needsReauth = true
	}
	if req.Disabled != nil && current.Disabled && !disabled {
		needsReauth = true
	}
	// 只写请求里真的带来的列。以前按 current 快照全列重写，别人刚禁用的 token
	// 会被这次「改个名字」顺带复活，并发更新之间也会互相覆盖。
	sets := make([]string, 0, 5)
	args := make([]any, 0, 6)
	if req.Name != nil {
		sets = append(sets, "name=?")
		args = append(args, name)
	}
	if req.ExpiresAt != nil {
		sets = append(sets, "expires_at=?")
		args = append(args, nextExpiresAt.Format(time.RFC3339Nano))
	}
	if req.Disabled != nil {
		sets = append(sets, "disabled=?")
		args = append(args, boolInt(disabled))
	}
	if req.Scopes != nil {
		sets = append(sets, "scopes_json=?")
		args = append(args, jsonEncode(scopes))
	}
	if len(sets) == 0 {
		item, err := a.apiTokenByID(r.Context(), user.ID, id)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load api token")
			return
		}
		respondJSON(w, http.StatusOK, item)
		return
	}
	sets = append(sets, "updated_at=?")
	updatedAtArg := len(args)
	args = append(args, nil)
	// 再认证只对读到的快照成立；把决定所依赖的前置状态一并写进 WHERE，
	// 否则并发禁用/降权后，本请求会按旧快照复活 token 或覆盖降权结果。
	where := "id=? AND user_id=?"
	whereArgs := []any{id, user.ID}
	guarded := false
	if req.Disabled != nil && !disabled {
		where += " AND disabled=? AND token_hash NOT LIKE 'revoked:%'"
		whereArgs = append(whereArgs, boolInt(current.Disabled))
		guarded = true
	}
	if req.Scopes != nil {
		where += " AND scopes_json=?"
		whereArgs = append(whereArgs, current.rawScopes)
		guarded = true
	}
	if req.ExpiresAt != nil {
		if !current.rawExpires.Valid {
			where += " AND expires_at IS NULL"
		} else {
			where += " AND expires_at=?"
			whereArgs = append(whereArgs, current.rawExpires.String)
		}
		guarded = true
	}
	args = append(args, whereArgs...)
	var item APIToken
	update := func(db *sql.Tx) bool {
		now := a.now().UTC()
		if nextExpiresAt != nil && !nextExpiresAt.After(now) {
			badRequest(w, errors.New("expiresAt must be in the future"))
			return false
		}
		args[updatedAtArg] = now.Format(time.RFC3339Nano)
		res, err := db.ExecContext(r.Context(), `UPDATE api_tokens SET `+strings.Join(sets, ",")+` WHERE `+where, args...)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update api token")
			return false
		}
		if affected, err := res.RowsAffected(); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update api token")
			return false
		} else if affected == 0 {
			if guarded {
				respondError(w, http.StatusConflict, "api token changed concurrently; refresh and try again")
				return false
			}
			respondError(w, http.StatusNotFound, "api token not found")
			return false
		}
		// Read our own write while the token is still locked. A post-commit
		// read could return a later edit or fail after a concurrent deletion.
		saved, err := scanAPIToken(db.QueryRowContext(r.Context(), "SELECT "+apiTokenViewColumns+" FROM api_tokens WHERE id=? AND user_id=?", id, user.ID))
		if err != nil || req.Name != nil && saved.Name != name ||
			req.Disabled != nil && saved.Disabled != disabled ||
			req.Scopes != nil && !slices.Equal(saved.Scopes, scopes) ||
			nextExpiresAt != nil && (saved.ExpiresAt == nil || !saved.ExpiresAt.Equal(*nextExpiresAt)) {
			respondError(w, http.StatusInternalServerError, "failed to verify api token update")
			return false
		}
		item = saved.APIToken
		return true
	}
	if needsReauth {
		if !a.writeAPITokenWithReauth(w, r, user, req.CurrentPassword, req.TwoFactorCode, scopes, update) {
			return
		}
	} else {
		tx, session := a.beginAccountSessionWrite(w, r)
		if tx == nil {
			return
		}
		defer tx.Rollback()
		if !update(tx) || !a.commitSessionWrite(w, tx, session, "failed to update api token") {
			return
		}
	}
	a.auditAdminUpdate(r, "api_token.update", id, map[string]bool{"name": item.Name != current.Name, "disabled": item.Disabled != current.Disabled, "scopes": !sameAPITokenScopeSet(item.Scopes, current.Scopes), "expiresAt": nextExpiresAt != nil && (current.ExpiresAt == nil || !nextExpiresAt.Equal(*current.ExpiresAt))})
	respondJSON(w, http.StatusOK, item)
}

func (a *App) handleRotateAPIToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		TwoFactorCode   string `json:"twoFactorCode"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	ctx := r.Context()
	user := currentUser(r)
	id := chi.URLParam(r, "id")
	var item APIToken
	var token string
	loadAndAuthorize := func(tx *sql.Tx, role string) bool {
		query := "SELECT " + apiTokenViewColumns + " FROM api_tokens WHERE id=? AND user_id=?"
		switch a.config().DBDriver {
		case databaseDriverMySQL, databaseDriverPostgres:
			query += " FOR UPDATE"
		}
		snapshot, err := scanAPIToken(tx.QueryRowContext(ctx, query, id, user.ID))
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "api token not found")
			return false
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load api token")
			return false
		}
		item = snapshot.APIToken
		if item.Disabled || item.ExpiresAt == nil || !item.ExpiresAt.After(a.now()) {
			respondError(w, http.StatusConflict, "only active api tokens can be rotated")
			return false
		}
		auth, err := authorizationForUserWith(ctx, tx, user.ID, role)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load permissions")
			return false
		}
		if err := authorizeAPITokenScopes(&User{Role: role, Permissions: auth.Permissions}, item.Scopes); err != nil {
			respondError(w, http.StatusForbidden, err.Error())
			return false
		}
		return true
	}
	rotate := func(tx *sql.Tx) bool {
		item.UpdatedAt = a.now().UTC()
		if !item.ExpiresAt.After(item.UpdatedAt) {
			respondError(w, http.StatusConflict, "only active api tokens can be rotated")
			return false
		}
		token = "lq_" + randomToken()
		tokenHash := hashToken(token)
		if _, err := tx.ExecContext(ctx, "UPDATE api_tokens SET token_hash=?,last_used_at=NULL,updated_at=? WHERE id=? AND user_id=?",
			tokenHash, item.UpdatedAt.Format(time.RFC3339Nano), id, user.ID); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to rotate api token")
			return false
		}
		saved, err := verifyIssuedAPIToken(ctx, tx, user.ID, id, tokenHash)
		if err != nil || !saved.ExpiresAt.Equal(*item.ExpiresAt) || !slices.Equal(saved.Scopes, item.Scopes) {
			respondError(w, http.StatusInternalServerError, "failed to verify rotated api token")
			return false
		}
		if !saved.ExpiresAt.After(a.now()) {
			respondError(w, http.StatusConflict, "only active api tokens can be rotated")
			return false
		}
		item = saved
		return true
	}
	if a.writeWithSessionReauth(w, r, user, req.CurrentPassword, req.TwoFactorCode, loadAndAuthorize, rotate) {
		a.auditAdmin(r, "api_token.rotate", item.ID)
		respondJSON(w, http.StatusOK, map[string]any{"token": token, "item": item})
	}
}

// Only publish a one-time credential after verifying that its exact hash
// and an active token row survived the write in the reauthentication transaction.
func verifyIssuedAPIToken(ctx context.Context, tx *sql.Tx, userID, id, tokenHash string) (APIToken, error) {
	snapshot, err := scanAPIToken(tx.QueryRowContext(ctx, "SELECT "+apiTokenViewColumns+" FROM api_tokens WHERE id=? AND user_id=? AND token_hash=? AND last_used_at IS NULL", id, userID, tokenHash))
	if err != nil {
		return APIToken{}, err
	}
	if snapshot.Disabled || snapshot.ExpiresAt == nil {
		return APIToken{}, errors.New("issued api token is inactive")
	}
	return snapshot.APIToken, nil
}

func (a *App) handleDeleteAPIToken(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	tx, session := a.beginAccountSessionWrite(w, r)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(r.Context(), `DELETE FROM api_tokens WHERE id=? AND user_id=?`, chi.URLParam(r, "id"), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete api token")
		return
	}
	if affected, err := res.RowsAffected(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete api token")
		return
	} else if affected == 0 {
		respondError(w, http.StatusNotFound, "api token not found")
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to delete api token") {
		return
	}
	a.auditAdmin(r, "api_token.delete", chi.URLParam(r, "id"))
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) apiTokenByID(ctx context.Context, userID, id string) (APIToken, error) {
	snapshot, err := a.apiTokenSnapshotByID(ctx, userID, id)
	return snapshot.APIToken, err
}

// CAS 必须比较读到的原始列值。等价的时区、尾零或 JSON 空白在重新编码后会改变。
type apiTokenSnapshot struct {
	APIToken
	invalidLastUsed bool
	rawScopes       string
	rawExpires      sql.NullString
}

func (a *App) apiTokenSnapshotByID(ctx context.Context, userID, id string) (apiTokenSnapshot, error) {
	return apiTokenSnapshotWith(ctx, a.db, userID, id)
}

func apiTokenSnapshotWith(ctx context.Context, db dbQueryer, userID, id string) (apiTokenSnapshot, error) {
	row := db.QueryRowContext(ctx, `SELECT `+apiTokenViewColumns+`
		FROM api_tokens WHERE id=? AND user_id=?`, id, userID)
	return scanAPIToken(row)
}

type apiTokenScanner interface{ Scan(dest ...any) error }

func scanAPIToken(row apiTokenScanner) (apiTokenSnapshot, error) {
	var fields apiTokenFields
	item, err := fields.scan(row)
	if err == nil {
		item.Scopes = jsonDecodeSlice(item.rawScopes)
	}
	return item, err
}

// Reuse scan destinations across a list. Each snapshot owns its parsed
// timestamps and preserves the raw values needed for compare-and-swap.
type apiTokenFields struct {
	id, name, scopes, created, updated string
	lastUsed, expires                  sql.NullString
	disabled, revoked                  int
}

func (f *apiTokenFields) scan(row apiTokenScanner) (apiTokenSnapshot, error) {
	if err := row.Scan(&f.id, &f.name, &f.lastUsed, &f.expires, &f.disabled, &f.scopes, &f.created, &f.updated, &f.revoked); err != nil {
		return apiTokenSnapshot{}, err
	}
	item := apiTokenSnapshot{rawScopes: f.scopes, rawExpires: f.expires}
	item.ID, item.Name = f.id, f.name
	item.LastUsedAt = nullableTime(f.lastUsed)
	item.invalidLastUsed = f.lastUsed.Valid && f.lastUsed.String != "" && item.LastUsedAt == nil
	item.ExpiresAt = nullableTime(f.expires)
	item.Revoked = intBool(f.revoked)
	item.Disabled = item.Revoked || intBool(f.disabled)
	item.CreatedAt = parseTime(f.created)
	item.UpdatedAt = parseTime(f.updated)
	return item, nil
}

func normalizeAPITokenScopes(scopes []string) ([]string, error) {
	if scopes == nil {
		// 以前省略 scopes 会静默签发全权限 token：客户端丢个字段就拿到 "*"。
		// 要全权限必须显式写 ["*"]。
		return nil, errors.New(`scopes is required (use ["*"] for full access)`)
	}
	if len(scopes) == 0 {
		return nil, errors.New("at least one api token scope is required")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scope = strings.ToLower(strings.TrimSpace(scope))
		if !validAPITokenScopes[scope] {
			return nil, fmt.Errorf("invalid api token scope: %s", scope)
		}
		if !seen[scope] {
			seen[scope] = true
			out = append(out, scope)
		}
	}
	if seen["*"] && len(out) != 1 {
		return nil, errors.New("wildcard scope cannot be combined with other scopes")
	}
	return out, nil
}

// authorizeAPITokenScopes 确认用户自己具备 token scope 对应的权限，避免普通用户预先签发
// 管理类 token、日后被授权时自动生效（BUG-023）。
func authorizeAPITokenScopes(user *User, scopes []string) error {
	adminVerified := false
	for _, scope := range scopes {
		switch {
		case scope == "users:reset-password":
			if !userHasPermission(user, PermissionUsersResetPassword) {
				return fmt.Errorf("insufficient permission for scope: %s", scope)
			}
		case strings.HasPrefix(scope, "messages:"):
		default:
			// Wildcard and management scopes share the same administrator check.
			if !adminVerified {
				if !userHasAdminAccess(user) {
					return fmt.Errorf("insufficient permission for scope: %s", scope)
				}
				adminVerified = true
			}
		}
	}
	return nil
}

// apiTokenScopesSubset 判断 next 是否不超出 current 的权限范围。current 含 "*" 时
// 任意集合都是子集；next 含 "*" 而 current 没有即为扩权。
func apiTokenScopesSubset(next, current []string) bool {
	have := make(map[string]bool, len(current))
	for _, scope := range current {
		have[scope] = true
	}
	if have["*"] {
		return true
	}
	for _, scope := range next {
		if !have[scope] {
			return false
		}
	}
	return true
}

func sameAPITokenScopeSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, scope := range a {
		counts[scope]++
	}
	for _, scope := range b {
		counts[scope]--
		if counts[scope] < 0 {
			return false
		}
	}
	for _, n := range counts {
		if n != 0 {
			return false
		}
	}
	return true
}

func parseOptionalFutureTime(value string, now time.Time) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return nil, errors.New("expiresAt must be an RFC3339 timestamp")
	}
	t = t.UTC()
	// An offset can push year 9999 into a five-digit UTC year that neither
	// RFC3339 storage nor the JSON response can round-trip.
	if t.Year() > 9999 {
		return nil, errors.New("expiresAt is outside the RFC3339 range")
	}
	if !t.After(now) {
		return nil, errors.New("expiresAt must be in the future")
	}
	return &t, nil
}
