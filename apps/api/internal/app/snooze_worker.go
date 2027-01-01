package app

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

// The HTTP server constructs Router after New. Start at route registration,
// not on first use, so a restart also delivers unattended reminders.
type snoozeService struct {
	*App
	mu    sync.Mutex
	ready bool
}

var snoozeWorkers sync.Map // *App -> *snoozeService, only while running

func (a *App) startSnoozes() *snoozeService {
	service := &snoozeService{App: a}
	if a.config().DBDriver != databaseDriverSQLite {
		return service
	}
	// Close marks the app closed under this mutex before cancelling workers
	// and waiting for them. Serialize registration with that transition.
	a.backupRestoreMu.Lock()
	defer a.backupRestoreMu.Unlock()
	if a.backupRestoreClosed || a.workerCancel == nil || a.health == nil || a.health.workersRunning.Load() == 0 {
		return service
	}
	if existing, loaded := snoozeWorkers.LoadOrStore(a, service); loaded {
		return existing.(*snoozeService)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop := a.workerCancel
	a.workerCancel = func() { cancel(); stop() }
	a.startWorker(func() {
		defer snoozeWorkers.Delete(a)
		service.run(ctx)
	})
	return service
}

// A failed migration is retryable. Requests and the startup scan share it,
// without forcing unrelated routes to wait for a database connection.
func (s *snoozeService) ensureSchema(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready {
		return nil
	}
	if err := s.migrateSnoozes(ctx); err != nil {
		return err
	}
	s.ready = true
	return nil
}

const (
	snoozeScanInterval = 5 * workerWakeInterval
	snoozeBatchSize    = 50
)

func (s *snoozeService) run(ctx context.Context) {
	ticker := time.NewTicker(snoozeScanInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		err := s.ensureSchema(ctx)
		if err == nil {
			err = s.processDueSnoozes(ctx)
		}
		if err != nil && ctx.Err() == nil {
			s.log.Warn("snooze scan failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) processDueSnoozes(ctx context.Context) error {
	started := time.Now()
	for {
		more, err := a.processDueSnoozeBatch(ctx)
		if err != nil {
			return err
		}
		// Finish each batch and publish its committed restores before yielding.
		// An unchanged batch must wait for the next scan rather than spin.
		if !more || time.Since(started) >= snoozeScanInterval {
			return ctx.Err()
		}
	}
}

func (a *App) processDueSnoozeBatch(ctx context.Context) (bool, error) {
	cutoff := a.now()
	at := queueTimestamp(cutoff)
	rows, err := a.db.QueryContext(ctx, `SELECT s.message_id,s.user_id FROM message_snoozes s
	 JOIN mailboxes mb ON mb.id=s.mailbox_id JOIN domains d ON d.id=mb.domain_id
	 WHERE mb.status='active' AND d.status='active'
	 AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=s.message_id)
	 AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states fs WHERE fs.local_folder_id=s.folder_id)
	 AND s.next_attempt_at<=? AND s.lease_until<=?
	 AND EXISTS (SELECT 1 FROM users u WHERE u.id=s.user_id AND u.disabled=0)
	 ORDER BY s.next_attempt_at,s.message_id LIMIT ?`, at, at, snoozeBatchSize)
	if err != nil {
		return false, err
	}
	// Release the single SQLite connection before attempting any move.
	type candidate struct{ id, userID string }
	var batch []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.userID); err != nil {
			rows.Close()
			return false, err
		}
		batch = append(batch, c)
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	if err := rows.Err(); err != nil {
		return false, err
	}

	changed := map[string]struct{}{}
	for _, c := range batch {
		if ctx.Err() != nil {
			break
		}
		mailboxID, err := a.restoreSnooze(ctx, c.userID, c.id, cutoff)
		if err != nil {
			if !errors.Is(err, errSnoozeBusy) && !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
				a.log.Warn("failed to restore snoozed message", "message", c.id, "error", err)
			}
			continue
		}
		changed[mailboxID] = struct{}{}
	}
	if len(changed) > 0 {
		ids := make([]string, 0, len(changed))
		for id := range changed {
			ids = append(ids, id)
		}
		// Restores already committed must reach their audience even if the
		// scan was canceled. A canceled lookup would broadcast to all users.
		publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		a.publishSyncEventForMailboxes(publishCtx, ids)
	}
	return len(batch) == snoozeBatchSize && len(changed) > 0, ctx.Err()
}
