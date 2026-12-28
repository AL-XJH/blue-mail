package app

import (
	"context"
	"net/http"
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
	registry, rows, err := a.readBackupQueueSnapshot(ctx)
	if err != nil {
		return empty, err
	}
	view := backupQueueView{
		Pending:    make([]backupQueueItem, 0, len(registry.Pending)),
		QueueLimit: backupQueueLimit, QueueSlots: backupQueueLimit - len(registry.Pending),
		RestoreBusy: registry.Active != nil || len(registry.Pending) > 0 || len(a.backupRestoreRequests) > 0,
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

// The encrypted registry determines which jobs to fetch. Read it again with
// those jobs so a concurrent admission, claim or cancellation cannot mix queues.
func (a *App) readBackupQueueSnapshot(ctx context.Context) (backupRegistry, map[string]string, error) {
	for range 3 {
		registry, raw, err := a.backupRegistry(ctx)
		if err != nil {
			return backupRegistry{}, nil, err
		}
		if registry.Active == nil && len(registry.Pending) == 0 {
			return registry, nil, nil
		}
		keys := []string{backupRegistryKey}
		if registry.Active != nil {
			keys = append(keys, backupJobPrefix+registry.Active.ID)
		}
		for _, id := range registry.Pending {
			keys = append(keys, backupJobPrefix+id)
		}
		rows, err := a.readSettingValues(ctx, keys)
		if err != nil {
			return backupRegistry{}, nil, err
		}
		if rows[backupRegistryKey] == raw {
			return registry, rows, nil
		}
	}
	return backupRegistry{}, nil, errBackupConflict
}

func (a *App) openBackupQueueJob(rows map[string]string, id, token string) (backupJob, error) {
	key := backupJobPrefix + id
	raw, ok := rows[key]
	if !ok {
		return backupJob{}, errBackupMissing
	}
	var job backupJob
	if err := a.backupOpen(key, raw, &job); err != nil {
		return backupJob{}, err
	}
	status := "queued"
	if token != "" {
		status = "running"
	}
	if job.ID != id || !validBackupJob(job) || job.Status != status || job.WorkerToken != token {
		return backupJob{}, errBackupInvalid
	}
	return job, nil
}

func (a *App) backupQueueEntry(rows map[string]string, id string, position int, token string) backupQueueItem {
	job, err := a.openBackupQueueJob(rows, id, token)
	if err != nil {
		// Preserve the slot until the worker actually releases it.
		return backupQueueItem{ID: id, Position: position, Unavailable: true}
	}
	return backupQueueItem{ID: id, Position: position, Kind: backupJobKind(job), Phase: job.Phase,
		CreatedAt: &job.CreatedAt, StartedAt: job.StartedAt, CancelRequested: job.CancelRequested, ResumeCount: job.ResumeCount,
		TransferProgress: queueTransferProgress(job)}
}
