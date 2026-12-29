package app

import (
	"context"
	"errors"
	"time"

	"blue-mail-api/internal/backup/storage"
)

// An explicit user cancellation closes known incomplete S3 multipart sessions.
// Shutdown/lease loss preserves resumable sessions. The original job still owns
// its lease; this short cleanup never deletes a completed backup object.
func (a *App) cleanupCancelledTransfers(parent context.Context, lease backupLease, job backupJob) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	store := &backupTransferStore{app: a, lease: lease, allowCancellation: true}
	abort := a.backupAbortTransfer
	if abort == nil {
		abort = storage.AbortCheckpoint
	}
	for _, target := range job.Targets {
		if ctx.Err() != nil {
			return
		}
		if target.Config.Type != "s3" {
			continue
		}
		// A preceding abort can take seconds. Reload credentials for this
		// destination, then verify the active lease before using them.
		vault, _, vaultErr := a.loadBackupDestinationState(ctx)
		state, err := store.Load(ctx, target.ID)
		if err != nil || state == nil || state.Phase == "completed" || state.Phase == "aborted" {
			continue
		}
		state.CleanupError = "multipart_cleanup_failed"
		var record *backupDestinationRecord
		if vaultErr == nil {
			for _, item := range vault.Items {
				if item.Config.ID == target.ID && !item.Config.Disabled && backupTargetFingerprint(item) == target.Fingerprint {
					copy := item
					record = &copy
				}
			}
		}
		if record != nil {
			config := record.Config
			if record.Credentials.SessionToken != "" {
				copy := *config.S3
				copy.SessionTokenEnv = "BACKUP_TOKEN"
				config.S3 = &copy
			}
			c := record.Credentials
			credentials := storage.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken}
			if err := abort(ctx, config, *state, job.Artifact.SHA256, job.Artifact.Bytes, credentials); err == nil {
				state.Phase, state.Offset, state.Parts, state.CleanupError = "aborted", 0, nil, ""
			} else {
				state.CleanupError = storage.CleanupErrorCode(err)
			}
		}
		// Shutdown or the abort deadline can race the provider response.
		// Only persist this outcome after cancellation. Save still fences
		// the write against lease expiry and a replacement worker.
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err = store.Save(finish, target.ID, *state)
		stop()
		if err != nil {
			if errors.Is(err, errBackupConflict) {
				return
			}
			a.log.Warn("backup multipart cleanup status could not be persisted", "target", target.ID, "error", err)
		}
	}
}
