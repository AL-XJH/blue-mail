package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// No cascading references: deleting a user or a credential must not erase its
// history. Fields contains server-defined field names only, never their values.
const adminAuditSchema = `
CREATE TABLE IF NOT EXISTS admin_audit_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at TEXT NOT NULL,
	actor_id TEXT NOT NULL,
	actor_role TEXT NOT NULL,
	action TEXT NOT NULL,
	target_id TEXT NOT NULL,
	source TEXT NOT NULL,
	client_ref TEXT NOT NULL,
	fields TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_admin_audit_time ON admin_audit_logs(created_at,id);
CREATE INDEX IF NOT EXISTS idx_admin_audit_actor ON admin_audit_logs(actor_id,created_at,id);
CREATE INDEX IF NOT EXISTS idx_admin_audit_target ON admin_audit_logs(target_id,created_at,id);
CREATE INDEX IF NOT EXISTS idx_admin_audit_action ON admin_audit_logs(action,created_at,id);
`

// PostgreSQL and MySQL validate the exact table set at startup and on native
// backup/restore. Keep their audit journal in DataDir, outside that versioned
// schema. A persistent random installation ID separates databases even when
// reusing a data directory or changing the connection credentials.
func (a *App) externalAuditPath(ctx context.Context) (string, error) {
	cfg := a.config()
	if cfg.DataDir == "" {
		return "", errors.New("audit data directory unavailable")
	}
	const key = "adminAuditStoreId"
	column := keyColumnSQL(cfg.DBDriver)
	var id string
	read := func() error {
		return a.db.QueryRowContext(ctx, "SELECT value FROM system_settings WHERE "+column+"=?", key).Scan(&id)
	}
	err := read()
	if errors.Is(err, sql.ErrNoRows) {
		query := insertIgnoreSQL(cfg.DBDriver, "INSERT INTO system_settings("+column+",value,updated_at) VALUES(?,?,?)", "("+column+")")
		if _, err := a.db.ExecContext(ctx, query, key, newID("audit"), messageTimestamp(a.now())); err != nil {
			return "", err
		}
		err = read()
	}
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", errors.New("audit store ID unavailable")
	}
	return filepath.Join(cfg.DataDir, "admin-audit-"+hashToken(id)+".db"), nil
}

func (a *App) withAdminAuditDB(ctx context.Context, run func(*sql.DB) error) error {
	db := a.db
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		path, err := a.externalAuditPath(ctx)
		if err != nil {
			return err
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
		db, err = openDatabase(ctx, Config{DBDriver: databaseDriverSQLite, DBPath: path})
		if err != nil {
			return err
		}
		defer db.Close()
	}
	// Initialize on first use, including a first read on an upgraded site.
	if _, err := db.ExecContext(ctx, adminAuditSchema); err != nil {
		return err
	}
	return run(db)
}

// Only pass server-defined keys. Empty updates have no change to audit.
func (a *App) auditAdminUpdate(r *http.Request, action, targetID string, changes map[string]bool) {
	var fields []string
	for key, changed := range changes {
		if changed {
			fields = append(fields, key)
		}
	}
	if len(fields) > 0 {
		sort.Strings(fields)
		a.auditAdmin(r, action, targetID, fields...)
	}
}

type adminAuditEvent struct {
	action   string
	targetID string
	fields   []string
}

func (a *App) auditAdmin(r *http.Request, action, targetID string, fields ...string) {
	a.auditAdminBatch(r, adminAuditEvent{action, targetID, fields})
}

func (a *App) auditAdminBatch(r *http.Request, events ...adminAuditEvent) {
	source := "session"
	if r.Context().Value(apiTokenScopesContextKey) != nil {
		source = "api_token"
	}
	a.recordAdminEvents(r, currentUser(r), source, events...)
}

func (a *App) auditAdminLogin(r *http.Request, actor *User, source string) {
	a.recordAdminEvents(r, actor, source, adminAuditEvent{action: "auth.login"})
}

// Call only after commit, before optional readback. A disconnected client
// cannot suppress a committed operation's audit entry. Do not turn a committed
// credential rotation into a retryable error if the journal is unavailable.
func (a *App) recordAdminEvents(r *http.Request, actor *User, source string, events ...adminAuditEvent) {
	if len(events) == 0 || !userHasAdminAccess(actor) || actor.ID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	stamp := messageTimestamp(a.now())
	client := loginRateLimitRefWithSecret(a.config().AuthPolicySecret, loginRateLimitIPScope, normalizeLoginClientIP(r.RemoteAddr))
	err := a.withAdminAuditDB(ctx, func(db *sql.DB) error {
		// A batch (at most 100 invites) is one atomic insert, with a single
		// timestamp and no per-target connection or schema work.
		args := make([]any, 0, len(events)*8)
		for _, event := range events {
			args = append(args, stamp, actor.ID, actor.Role, event.action, event.targetID, source, client, strings.Join(event.fields, ","))
		}
		values := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?),", len(events)), ",")
		_, err := db.ExecContext(ctx, `INSERT INTO admin_audit_logs
			(created_at,actor_id,actor_role,action,target_id,source,client_ref,fields)
			VALUES `+values, args...)
		return err
	})
	if err != nil && a.log != nil {
		// Driver errors can echo values and filesystem paths.
		a.log.Error("failed to record administrator audit event", "action", events[0].action, "count", len(events))
	}
}

// A batch can include tokens already revoked on a previous attempt. Only the
// aggregate row count is known, so do not claim every requested ID changed.
func (a *App) auditTokenRevocation(r *http.Request, ids []string, revoked int64) {
	if revoked <= 0 {
		return
	}
	switch len(ids) {
	case 0:
		a.auditAdmin(r, "api_token.revoke_all", currentUser(r).ID)
	case 1:
		a.auditAdmin(r, "api_token.revoke", ids[0])
	default:
		if revoked == int64(len(ids)) {
			a.auditAdminTargets(r, "api_token.revoke", ids)
		} else {
			a.auditAdmin(r, "api_token.revoke_batch", currentUser(r).ID)
		}
	}
}

func (a *App) auditAdminTargets(r *http.Request, action string, ids []string) {
	events := make([]adminAuditEvent, len(ids))
	for i, id := range ids {
		events[i] = adminAuditEvent{action: action, targetID: id}
	}
	a.auditAdminBatch(r, events...)
}

func (a *App) auditInviteCreation(r *http.Request, items []RegistrationInvite) {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	a.auditAdminTargets(r, "invite.create", ids)
}
