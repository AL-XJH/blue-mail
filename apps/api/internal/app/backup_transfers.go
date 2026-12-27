package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/storage"
	"github.com/go-chi/chi/v5"
)

const backupResumeLimit = 10

const backupTransferPrefix = "backup.transfer.v1."

var errBackupResume = errors.New("backup_resume_unavailable")

type backupTransferProgress struct {
	Phase        string `json:"phase"`
	Bytes        int64  `json:"bytes"`
	Total        int64  `json:"total"`
	CleanupError string `json:"cleanupError,omitempty"`
}

type backupResumeAudit struct {
	At                time.Time `json:"at"`
	ActorID           string    `json:"actorId"`
	PreviousStatus    string    `json:"previousStatus"`
	PreviousErrorCode string    `json:"previousErrorCode,omitempty"`
}

type backupTransferStore struct {
	app               *App
	lease             backupLease
	allowCancellation bool
}

func (s *backupTransferStore) key(id string) (string, error) {
	if id == "" || len(id) > 64 {
		return "", errBackupInvalid
	}
	for _, c := range id {
		if c != '_' && c != '-' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return "", errBackupInvalid
		}
	}
	return backupTransferPrefix + s.lease.ID + "." + id, nil
}

func (s *backupTransferStore) active(ctx context.Context) (backupRegistry, string, backupJob, string, error) {
	registry, raw, job, jobRaw, err := s.app.activeBackupJob(ctx, s.lease, s.allowCancellation)
	if err == nil && job.Kind == "restore" {
		return registry, "", job, "", errBackupConflict
	}
	return registry, raw, job, jobRaw, err
}

// Read the renewed deadline rather than the original worker's lease copy.
func (a *App) activeBackupJob(ctx context.Context, lease backupLease, allowCancellation bool) (backupRegistry, string, backupJob, string, error) {
	registry, registryRaw, err := a.backupRegistry(ctx)
	if err != nil {
		return registry, "", backupJob{}, "", err
	}
	if registry.Active == nil || registry.Active.ID != lease.ID || registry.Active.Token != lease.Token || !registry.Active.Until.After(a.now()) {
		return registry, "", backupJob{}, "", errBackupConflict
	}
	job, jobRaw, err := a.backupReadJob(ctx, lease.ID)
	if err != nil {
		// 读取失败与租约被抢不是同一类：前者要按真实错误上抛，转成
		// errBackupConflict 会让调用方以为可以重试抢租约，掩盖库故障。
		return registry, "", job, "", err
	}
	// The job read can block past the deadline checked above. Dispatch,
	// index publication and remote retention all rely on this final check.
	if !registry.Active.Until.After(a.now()) || job.Status != "running" || job.WorkerToken != lease.Token || job.CancelRequested && !allowCancellation {
		return registry, "", job, "", errBackupConflict
	}
	return registry, registryRaw, job, jobRaw, nil
}

func (s *backupTransferStore) Load(ctx context.Context, id string) (*storage.Checkpoint, error) {
	key, err := s.key(id)
	if err != nil {
		return nil, err
	}
	registry, _, job, _, err := s.active(ctx)
	if err != nil {
		return nil, err
	}
	var target *backupTarget
	for i := range job.Targets {
		if job.Targets[i].ID == id {
			target = &job.Targets[i]
			break
		}
	}
	if target == nil {
		return nil, errBackupInvalid
	}
	var checkpoint storage.Checkpoint
	_, err = s.app.backupRead(ctx, key, &checkpoint)
	missing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !missing {
		return nil, err
	}
	// Every provider loads its checkpoint before each attempt, even for a
	// new transfer. Credentials may have changed during staging or backoff.
	// Cancellation cleanup reads old state and checks abort credentials itself.
	if !s.allowCancellation {
		if err := s.app.checkBackupTransferTarget(ctx, *target); err != nil {
			return nil, err
		}
	}
	if !registry.Active.Until.After(s.app.now()) {
		return nil, errBackupConflict
	}
	if missing {
		if _, known := job.Transfers[id]; known {
			return nil, errBackupInvalid
		}
		return nil, nil
	}
	return &checkpoint, nil
}

func (s *backupTransferStore) Save(ctx context.Context, id string, checkpoint storage.Checkpoint) error {
	key, err := s.key(id)
	if err != nil {
		return err
	}
	a := s.app
	for range 5 {
		registry, registryRaw, job, jobRaw, err := s.active(ctx)
		if err != nil {
			return err
		}
		found := false
		for _, target := range job.Targets {
			found = found || target.ID == id && target.Config.Type == checkpoint.Type
		}
		if !found || checkpoint.Version != 1 || checkpoint.SHA256 != job.Artifact.SHA256 || checkpoint.Bytes != job.Artifact.Bytes {
			return errBackupInvalid
		}
		var previous storage.Checkpoint
		previousRaw, err := a.backupRead(ctx, key, &previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if errors.Is(err, sql.ErrNoRows) {
			if _, known := job.Transfers[id]; known {
				return errBackupInvalid
			}
			previousRaw = ""
		}
		progress := backupTransferProgress{Phase: checkpoint.Phase, Total: checkpoint.Bytes, Bytes: checkpoint.Offset, CleanupError: checkpoint.CleanupError}
		if checkpoint.Phase == "completed" {
			progress.Bytes = checkpoint.Bytes
		}
		if progress.Bytes < 0 || progress.Bytes > progress.Total {
			return errBackupInvalid
		}
		if job.Transfers == nil {
			job.Transfers = map[string]backupTransferProgress{}
		}
		job.Transfers[id] = progress
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		err = a.backupCAS(ctx, tx, backupRegistryKey, registryRaw, registry)
		if err == nil {
			err = a.backupCAS(ctx, tx, key, previousRaw, checkpoint)
		}
		if err == nil {
			err = a.backupCAS(ctx, tx, backupJobPrefix+job.ID, jobRaw, job)
		}
		err = a.endBackupLeaseWrite(tx, registry.Active.Until, err)
		if !errors.Is(err, errBackupConflict) {
			return err
		}
	}
	return errBackupConflict
}

func canResumeBackupUpload(job backupJob) bool {
	if job.Kind == "restore" || !catalog.ValidID(job.Artifact.ID) || len(job.Transfers) == 0 || job.CancelRequested || job.ResumeCount >= backupResumeLimit || job.Status != "failed" && job.Status != "partial" && job.Status != "interrupted" {
		return false
	}
	// Manual deletion records the job itself as the initiator before remote
	// I/O. A retry must finish that deletion, even if its response was lost.
	// Retention initiated by another job affects only that individual copy.
	for _, receipt := range job.Pruned {
		if receipt.JobID == job.ID {
			return false
		}
	}
	// Resume only continues failed ciphertext transfers. Completed checkpoints
	// may remain when sidecar publication failed, but successful ciphertext is
	// deliberately skipped on resume; an index-only retry uses publish-index.
	succeeded := map[string]bool{}
	for _, result := range job.Results {
		succeeded[result.DestinationID] = result.State == "succeeded"
	}
	for _, target := range job.Targets {
		if !succeeded[target.ID] {
			return true
		}
	}
	return false
}

type backupResumeRequest struct {
	DestinationsRevision string `json:"destinationsRevision"`
}

type backupResumeTarget struct {
	DestinationID   string `json:"destinationId"`
	Action          string `json:"action"`
	CheckpointBytes *int64 `json:"checkpointBytes,omitempty"`
}

// Keep the encrypted CAS snapshots private. Both preflight and admission
// check the local catalog and checkpoint metadata without provider calls.
type backupResumePlan struct {
	drive                 backupDriveGuard
	targets               []backupResumeTarget
	vaultRaw, registryRaw string
	registry              backupRegistry
}

func (a *App) checkBackupResume(ctx context.Context, job backupJob, revision string) (*backupResumePlan, error) {
	if revision == "" {
		return nil, errBackupInvalid
	}
	if !canResumeBackupUpload(job) {
		return nil, errBackupResume
	}
	vault, vaultRaw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return nil, err
	}
	if revision != backupRevision(vaultRaw) {
		return nil, errBackupConflict
	}
	plan := &backupResumePlan{vaultRaw: vaultRaw}
	succeeded := map[string]bool{}
	for _, result := range job.Results {
		succeeded[result.DestinationID] = result.State == "succeeded"
	}
	for _, target := range job.Targets {
		if succeeded[target.ID] {
			plan.targets = append(plan.targets, backupResumeTarget{DestinationID: target.ID, Action: "skip"})
			continue
		}
		found := false
		for _, record := range vault.Items {
			if record.Config.ID == target.ID && !record.Config.Disabled && backupTargetFingerprint(record) == target.Fingerprint && plan.drive.accepts(ctx, a, record) {
				found = true
			}
		}
		if !found {
			return nil, errBackupResume
		}
		next := backupResumeTarget{DestinationID: target.ID, Action: "retry"}
		if _, known := job.Transfers[target.ID]; known {
			var checkpoint storage.Checkpoint
			_, err := a.backupRead(ctx, backupTransferPrefix+job.ID+"."+target.ID, &checkpoint)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, errBackupResume
			}
			if err != nil {
				// 读取或解码失败要按真实错误上抛；折叠成 errBackupResume 会让
				// 调用方误以为只是断点不可用，掩盖存储或数据损坏故障。
				return nil, err
			}
			if checkpoint.Version != 1 || checkpoint.Type != target.Config.Type || checkpoint.SHA256 != job.Artifact.SHA256 || checkpoint.Bytes != job.Artifact.Bytes || checkpoint.Phase == "aborted" || checkpoint.Offset < 0 || checkpoint.Offset > checkpoint.Bytes {
				return nil, errBackupResume
			}
			offset := checkpoint.Offset
			if checkpoint.Phase == "completed" {
				offset = checkpoint.Bytes
			}
			next.CheckpointBytes = &offset
		}
		plan.targets = append(plan.targets, next)
	}
	master, err := a.backupMasterKey()
	if err != nil {
		return nil, err
	}
	defer clear(master)
	file, entry, err := catalog.Open(a.config().BackupArtifactDir, job.Artifact.ID, master, backupMaxBytes)
	if err != nil {
		// 保留底层原因（缺件、权限、密钥解密失败等），同时让调用方仍能用
		// errors.Is 匹配 errBackupExecution。
		return nil, fmt.Errorf("%w: %w", errBackupExecution, err)
	}
	file.Close()
	if entry.SHA256 != job.Artifact.SHA256 || entry.Bytes != job.Artifact.Bytes {
		return nil, errBackupExecution
	}
	registry, registryRaw, err := a.backupRegistry(ctx)
	if err != nil {
		return nil, err
	}
	plan.registry, plan.registryRaw = registry, registryRaw
	return plan, nil
}

func (a *App) handleBackupResumePreflight(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req backupResumeRequest
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	job, _, err := a.backupReadJob(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		a.backupError(w, err)
		return
	}
	plan, err := a.checkBackupResume(r.Context(), job, req.DestinationsRevision)
	if err != nil {
		a.backupError(w, err)
		return
	}
	slots := backupQueueLimit - len(plan.registry.Pending)
	if slots <= 0 {
		a.backupError(w, errBackupQueue)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"jobId": job.ID, "artifactBytes": job.Artifact.Bytes, "targets": plan.targets,
		"remainingAttempts": backupResumeLimit - job.ResumeCount, "queueSlots": slots,
		"contentVerified": false, "remoteVerified": false,
	})
}

func (a *App) resumeBackupUpload(ctx context.Context, id, actor, revision string) (backupJob, error) {
	var empty backupJob
	if revision == "" || actor == "" || len(actor) > 128 {
		return empty, errBackupInvalid
	}
	job, raw, err := a.backupReadJob(ctx, id)
	if err != nil {
		return empty, err
	}
	if job.Kind != "restore" && (job.Status == "queued" || job.Status == "running") && job.ResumeCount > 0 {
		return job, nil
	}
	plan, err := a.checkBackupResume(ctx, job, revision)
	if err != nil {
		return empty, err
	}
	registry, registryRaw, vaultRaw := plan.registry, plan.registryRaw, plan.vaultRaw
	// A concurrent resume can win the final queue slot, or commit after our
	// registry read. Only replay the same job incarnation and a newer attempt.
	attempt := job.ResumeCount
	replay := func(failure error) (backupJob, error) {
		current, _, err := a.backupReadJob(ctx, id)
		if err != nil && !errors.Is(err, errBackupMissing) {
			return empty, err
		}
		if err == nil && current.RequestFingerprint == job.RequestFingerprint && current.CreatedAt.Equal(job.CreatedAt) &&
			current.ResumeCount > attempt && (current.Status == "queued" || current.Status == "running") {
			return current, nil
		}
		return empty, failure
	}
	if len(registry.Pending) >= backupQueueLimit {
		return replay(errBackupQueue)
	}
	job.ResumeAudit = append(job.ResumeAudit, backupResumeAudit{At: a.now().UTC(), ActorID: actor, PreviousStatus: job.Status, PreviousErrorCode: job.ErrorCode})
	job.ResumeCount++
	job.Status, job.Phase, job.ErrorCode, job.WorkerToken = "queued", "queued", "", ""
	job.StartedAt, job.CompletedAt = nil, nil
	registry.Pending = append(registry.Pending, job.ID)
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	err = a.backupCAS(ctx, tx, backupRegistryKey, registryRaw, registry)
	if err == nil {
		err = a.backupCASCompare(ctx, tx, backupDestinationSetting, vaultRaw)
	}
	if err == nil {
		err = plan.drive.checkTx(ctx, a, tx)
	}
	if err == nil {
		err = a.backupCAS(ctx, tx, backupJobPrefix+job.ID, raw, job)
	}
	if errors.Is(err, errBackupConflict) {
		// Release SQLite's single connection before reading the winner.
		tx.Rollback()
		return replay(err)
	}
	if err != nil {
		return empty, err
	}
	if err := tx.Commit(); err != nil {
		return empty, err
	}
	select {
	case a.backupWake <- struct{}{}:
	default:
	}
	return job, nil
}

func (a *App) handleResumeBackupUpload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req backupResumeRequest
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	job, err := a.resumeBackupUpload(r.Context(), chi.URLParam(r, "id"), currentUser(r).ID, req.DestinationsRevision)
	if err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, backupJobResponse(job))
}
