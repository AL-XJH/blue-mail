package app

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// Pending order is FIFO, not createdAt. A resumed job keeps its creation
// time. Never include worker tokens, storage locations or restore paths.
type backupQueueItem struct {
	ID               string                       `json:"id"`
	Position         int                          `json:"position,omitempty"`
	Kind             string                       `json:"kind,omitempty"`
	Phase            string                       `json:"phase,omitempty"`
	CreatedAt        *time.Time                   `json:"createdAt,omitempty"`
	StartedAt        *time.Time                   `json:"startedAt,omitempty"`
	CancelRequested  bool                         `json:"cancelRequested"`
	ResumeCount      int                          `json:"resumeCount"`
	TransferProgress *backupQueueTransferProgress `json:"transferProgress,omitempty"`
	Unavailable      bool                         `json:"unavailable,omitempty"`
}

// Ciphertext transfer progress across all attempts. A full byte count can
// precede multipart completion, index publication and retention. Never load
// private checkpoint rows to serve the queue.
type backupQueueTransferProgress struct {
	TotalTargets     int   `json:"totalTargets"`
	CompletedTargets int   `json:"completedTargets"`
	TotalBytes       int64 `json:"totalBytes"`
	ReportedBytes    int64 `json:"reportedBytes"`
}

func queueTransferProgress(job backupJob) *backupQueueTransferProgress {
	size := job.Artifact.Bytes
	if kind := backupJobKind(job); (kind != "upload" && kind != "snapshot") || job.Artifact.ID == "" || size <= 0 || size > backupMaxBytes || len(job.Targets) == 0 {
		return nil
	}
	progress := backupQueueTransferProgress{TotalTargets: len(job.Targets), TotalBytes: int64(len(job.Targets)) * size}
	// A resume can carry successful receipts even without checkpoints. Count
	// each destination once, including those skipped in this attempt.
	completed := make(map[string]bool, len(job.Targets))
	for _, result := range job.Results {
		if result.State == "succeeded" {
			completed[result.DestinationID] = true
		}
	}
	for _, target := range job.Targets {
		checkpoint, ok := job.Transfers[target.ID]
		if !completed[target.ID] {
			if !ok || checkpoint.Phase == "aborted" {
				continue
			}
			if checkpoint.Total != size || checkpoint.Bytes < 0 || checkpoint.Bytes > size {
				return nil
			}
			if checkpoint.Phase != "completed" {
				progress.ReportedBytes += checkpoint.Bytes
				continue
			}
		}
		progress.CompletedTargets++
		progress.ReportedBytes += size
	}
	return &progress
}

type backupQueueView struct {
	Active             *backupQueueItem  `json:"active"`
	ActiveLeaseExpired bool              `json:"activeLeaseExpired"`
	Pending            []backupQueueItem `json:"pending"`
	QueueLimit         int               `json:"queueLimit"`
	QueueSlots         int               `json:"queueSlots"`
	RestoreBusy        bool              `json:"restoreBusy"`
}

func (a *App) handleBackupQueue(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	view, err := a.backupQueueSnapshot(r.Context())
	if err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, view)
}

func (a *App) backupQueueSnapshot(ctx context.Context) (backupQueueView, error) {
	var empty backupQueueView
	if _, err := a.backupCipher(); err != nil {
		return empty, err
	}
	for range 3 {
		registry, raw, err := a.backupRegistry(ctx)
		if err != nil {
			return empty, err
		}
		view := backupQueueView{
			Pending:    make([]backupQueueItem, 0, len(registry.Pending)),
			QueueLimit: backupQueueLimit, QueueSlots: backupQueueLimit - len(registry.Pending),
			RestoreBusy: registry.Active != nil || len(registry.Pending) > 0 || len(a.backupRestoreRequests) > 0,
		}
		if registry.Active == nil && len(registry.Pending) == 0 {
			return view, nil
		}
		rows, err := a.backupQueueRows(ctx, registry)
		if err != nil {
			return empty, err
		}
		// Read the encrypted registry again in the same SQL snapshot as the job
		// rows. A claim or cancellation between reads must not mix two queues.
		if rows[backupRegistryKey] != raw {
			continue
		}
		if registry.Active != nil {
			active := a.backupQueueEntry(rows, registry.Active.ID, 0, registry.Active.Token)
			view.Active = &active
			view.ActiveLeaseExpired = !registry.Active.Until.After(a.now())
		}
		for i, id := range registry.Pending {
			view.Pending = append(view.Pending, a.backupQueueEntry(rows, id, i+1, ""))
		}
		return view, nil
	}
	return empty, errBackupConflict
}

func (a *App) backupQueueRows(ctx context.Context, registry backupRegistry) (map[string]string, error) {
	args := []any{backupRegistryKey}
	if registry.Active != nil {
		args = append(args, backupJobPrefix+registry.Active.ID)
	}
	for _, id := range registry.Pending {
		args = append(args, backupJobPrefix+id)
	}
	column := keyColumnSQL(a.config().DBDriver)
	query := "SELECT " + column + ",value FROM system_settings WHERE " + column + " IN (?" + strings.Repeat(",?", len(args)-1) + ")"
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make(map[string]string, len(args))
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		values[key] = raw
	}
	return values, rows.Err()
}

func (a *App) backupQueueEntry(rows map[string]string, id string, position int, token string) backupQueueItem {
	key := backupJobPrefix + id
	var job backupJob
	status := "queued"
	if position == 0 {
		status = "running"
	}
	if err := a.backupOpen(key, rows[key], &job); err != nil || job.ID != id || !validBackupJob(job) || job.Status != status || job.WorkerToken != token {
		// Preserve the slot until the worker actually releases it.
		return backupQueueItem{ID: id, Position: position, Unavailable: true}
	}
	return backupQueueItem{ID: id, Position: position, Kind: backupJobKind(job), Phase: job.Phase,
		CreatedAt: &job.CreatedAt, StartedAt: job.StartedAt, CancelRequested: job.CancelRequested, ResumeCount: job.ResumeCount,
		TransferProgress: queueTransferProgress(job)}
}
