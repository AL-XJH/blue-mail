package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const healthCheckTimeout = 3 * time.Second

type appHealthState struct {
	schemaInitialized atomic.Bool
	workersExpected   atomic.Int64
	workersRunning    atomic.Int64
	storageCheckMu    sync.Mutex
	storageCheckCall  *storageCheckCall
}

type storageCheckCall struct {
	done chan struct{}
	err  error
}

type healthCheckResponse struct {
	OK     bool              `json:"ok"`
	Time   time.Time         `json:"time"`
	Status string            `json:"status"`
	Checks map[string]string `json:"checks,omitempty"`
}

func (a *App) handleLiveness(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusOK, healthCheckResponse{
		OK:     true,
		Time:   a.now().UTC(),
		Status: "alive",
	})
}

func (a *App) handleReadiness(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), healthCheckTimeout)
	defer cancel()

	// Storage is independent of the database connection pool. Start its probe
	// immediately so pool contention cannot prevent a check of healthy storage.
	storageResult := make(chan error, 1)
	go func() { storageResult <- a.checkStorageReady(ctx) }()

	checks := map[string]string{
		"database": "ready",
		"schema":   "ready",
		"storage":  "ready",
		"workers":  "ready",
	}
	ready := true
	errs := map[string]string{}
	// A successful schema query already establishes database connectivity.
	if err := a.checkSchemaReady(ctx); err != nil {
		checks["schema"] = "unavailable"
		errs["schema"] = err.Error()
		ready = false
		// Keep the database status independent when the schema is incomplete.
		if err := a.checkDatabaseReady(ctx); err != nil {
			checks["database"] = "unavailable"
			errs["database"] = err.Error()
		}
	}
	if err := <-storageResult; err != nil {
		checks["storage"] = "unavailable"
		errs["storage"] = err.Error()
		ready = false
	}
	if !a.workersReady() {
		checks["workers"] = "unavailable"
		ready = false
	}

	statusCode := http.StatusOK
	status := "ready"
	if !ready {
		statusCode = http.StatusServiceUnavailable
		status = "not_ready"
		a.log.Warn("readiness check failed", "checks", checks, "errors", errs, "duration", time.Since(started))
	}
	respondJSON(w, statusCode, healthCheckResponse{
		OK:     ready,
		Time:   a.now().UTC(),
		Status: status,
		Checks: checks,
	})
}

func (a *App) checkDatabaseReady(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil {
		return errors.New("app health state not initialized")
	}
	if a.db == nil {
		return errors.New("database not configured")
	}
	return a.db.PingContext(ctx)
}

func (a *App) checkSchemaReady(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil || a.health == nil {
		return errors.New("app health state not initialized")
	}
	if a.db == nil {
		return errors.New("database not configured")
	}
	if !a.health.schemaInitialized.Load() {
		return errors.New("schema not initialized")
	}
	// Resolve the columns used on the login, token and delivery paths in one
	// round trip. A zero-row projection catches partially migrated tables too,
	// without fetching account, message or credential data.
	rows, err := a.db.QueryContext(ctx, `SELECT u.id,u.email,u.display_name,u.role,u.disabled,u.created_at,u.password_hash,
        u.two_factor_enabled,u.two_factor_secret,u.two_factor_last_counter,u.mailboxes_created_total,u.mailbox_quota_bonus,
        mb.user_id,pg.id,pg.name,pg.permissions_json,pg.limits_json,upg.user_id,upg.group_id,
        s.id,s.user_id,s.token_hash,s.expires_at,s.created_at,c.id,c.user_id,c.token_hash,c.attempts,c.expires_at,c.created_at,
        t.id,t.user_id,t.token_hash,t.disabled,t.scopes_json,t.last_used_at,t.expires_at,
        l.scope,l.subject_hash,l.failure_count,l.window_started_at,l.blocked_until,l.updated_at,
        m.mailbox_id,st.updated_at,
        q.status,q.next_attempt_at,q.lease_owner,q.lease_token,q.lease_until,
        j.status,j.next_attempt_at,j.attempts,j.lease_token,j.lease_until,
        ss.status,ss.send_at,ss.draft_id,
        o.id,o.delivered_at,o.next_attempt_at,o.lease_owner,o.lease_token,o.lease_until,
        wh.delivered_at,wh.next_attempt_at,wh.lease_owner,wh.lease_token,wh.lease_until
        FROM users u CROSS JOIN sessions s CROSS JOIN login_challenges c
        CROSS JOIN mailboxes mb CROSS JOIN permission_groups pg CROSS JOIN user_permission_groups upg
        CROSS JOIN api_tokens t CROSS JOIN login_rate_limits l CROSS JOIN messages m
        CROSS JOIN send_queue q CROSS JOIN system_settings st CROSS JOIN telegram_notification_outbox o
        CROSS JOIN local_delivery_jobs j CROSS JOIN scheduled_sends ss CROSS JOIN status_webhook_outbox wh
        WHERE 1=0`)
	if err != nil {
		return err
	}
	defer rows.Close()
	// Some drivers defer execution errors until the first Next call.
	if rows.Next() {
		return errors.New("schema probe unexpectedly returned data")
	}
	return rows.Err()
}

func (a *App) checkStorageReady(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil || a.health == nil {
		return errors.New("app health state not initialized")
	}
	cfg := a.config()
	attachmentsDir := filepath.Join(cfg.DataDir, "attachments")
	maildirRoot := strings.TrimSpace(cfg.MaildirRoot)

	// 文件系统调用不可取消，放到共享的后台探测里执行；并发请求复用同一次
	// 探测，挂死的 NFS/FUSE 最多只占用一个协程，也不会无限期拖住处理协程。
	health := a.health
	health.storageCheckMu.Lock()
	call := health.storageCheckCall
	if call == nil {
		call = &storageCheckCall{done: make(chan struct{})}
		health.storageCheckCall = call
		go func() {
			err := checkStoragePaths(attachmentsDir, maildirRoot)
			health.storageCheckMu.Lock()
			call.err = err
			health.storageCheckCall = nil
			health.storageCheckMu.Unlock()
			close(call.done)
		}()
	}
	health.storageCheckMu.Unlock()

	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func checkStoragePaths(attachmentsDir, maildirRoot string) error {
	if err := checkDirectoryWritable(attachmentsDir); err != nil {
		return err
	}
	if maildirRoot == "" {
		return nil
	}
	if err := checkDirectoryWritable(maildirRoot); err != nil {
		return err
	}
	dir, err := os.Open(maildirRoot)
	if err != nil {
		return err
	}
	defer dir.Close()
	_, err = dir.Readdirnames(1)
	if err == io.EOF {
		return nil
	}
	return err
}

func checkDirectoryWritable(dir string) error {
	file, err := os.CreateTemp(dir, ".blue-mail-health-*")
	if err != nil {
		return err
	}
	name := file.Name()
	// Allocate and flush data too: creating an empty file can still succeed
	// when the filesystem cannot store content, including delayed allocation.
	_, err = file.WriteString(".")
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	removeErr := os.Remove(name)
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return removeErr
}

func (a *App) workersReady() bool {
	if a == nil || a.health == nil {
		return false
	}
	expected := a.health.workersExpected.Load()
	return expected > 0 && a.health.workersRunning.Load() == expected
}
