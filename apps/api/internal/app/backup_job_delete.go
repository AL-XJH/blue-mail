package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"lanqin-email-api/internal/backup/storage"
)

var (
	errBackupJobMissing   = errors.New("backup_job_not_found")
	errBackupJobActive    = errors.New("backup_job_active")
	errBackupDeleteRemote = errors.New("backup_delete_remote_failed")
	errBackupDeleteTarget = errors.New("backup_destination_unavailable")
	errBackupRestoreKept  = errors.New("backup_restore_record_kept")
)

func (a *App) handleDeleteBackupUpload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := a.deleteBackupUpload(r.Context(), chi.URLParam(r, "id")); err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// deleteBackupUpload removes one terminal job. The job row is the only pointer
// to its remote objects, so every succeeded copy is verified and deleted before
// the row (and its discovery pages) disappears. A failed remote delete keeps
// the row with a pending receipt, which is exactly what pruneBackupHistory
// already refuses to drop.
func (a *App) deleteBackupUpload(ctx context.Context, id string) error {
	job, _, err := a.backupReadJob(ctx, id)
	if err != nil {
		if errors.Is(err, errBackupMissing) {
			return errBackupJobMissing
		}
		return err
	}
	if job.Kind == "restore" {
		return errBackupRestoreKept
	}
	if !backupJobTerminal(job.Status) {
		return errBackupJobActive
	}
	registry, _, err := a.backupRegistry(ctx)
	if err != nil {
		return err
	}
	if registry.Active != nil && registry.Active.ID == id {
		return errBackupJobActive
	}
	for _, pending := range registry.Pending {
		if pending == id {
			return errBackupJobActive
		}
	}
	for _, result := range job.Results {
		if result.State != "succeeded" || result.ObjectKey == "" {
			continue
		}
		if backupPrunedTerminal(job.Pruned[result.DestinationID].State) {
			continue
		}
		if err := a.deleteBackupJobObject(ctx, job, result); err != nil {
			return err
		}
	}
	if err := a.forgetBackupSuccess(ctx, id); err != nil {
		return err
	}
	return a.deleteBackupJobRecord(ctx, id)
}

func (a *App) deleteBackupJobObject(ctx context.Context, job backupJob, result storage.Result) error {
	var target backupTarget
	found := false
	for _, candidate := range job.Targets {
		if candidate.ID == result.DestinationID {
			target, found = candidate, true
			break
		}
	}
	if !found {
		return errBackupDeleteTarget
	}
	record, err := a.backupDestinationForDeletion(ctx, target)
	if err != nil {
		return err
	}
	c := record.Credentials
	credentials := storage.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Username: c.Username, Password: c.Password}
	if record.Config.Type == "drive" {
		credentials.DriveAccessToken, err = a.backupDriveToken(ctx, target.ID, target.Fingerprint)
		if err != nil {
			return errBackupDeleteTarget
		}
	}
	mark := func(state string) error {
		return a.mutateBackupJobCAS(ctx, job.ID, func(current *backupJob) error {
			if !backupJobTerminal(current.Status) {
				return errBackupJobActive
			}
			if current.Pruned == nil {
				current.Pruned = map[string]backupPruned{}
			}
			current.Pruned[target.ID] = backupPruned{State: state, At: a.now().UTC(), JobID: job.ID}
			return nil
		})
	}
	// Record the delete intent first: a crash between remote delete and row
	// removal must leave a receipt that keeps the job row alive.
	if err := mark("pending"); err != nil {
		return err
	}
	// DeleteVerifiedGuarded already performs the full readback (age header,
	// length and SHA-256) before it builds the DELETE, so a separate
	// VerifyRemote call would download the whole object a second time.
	remove := a.backupDeleteRemote
	if remove == nil {
		remove = storage.DeleteVerifiedGuarded
	}
	guard := func(ctx context.Context) error {
		registry, _, err := a.backupRegistry(ctx)
		if err != nil {
			return err
		}
		if registry.Active != nil && registry.Active.ID == job.ID {
			return errBackupConflict
		}
		current, _, err := a.backupReadJob(ctx, job.ID)
		if err != nil {
			return err
		}
		if !backupJobTerminal(current.Status) || current.Pruned[target.ID].State != "pending" {
			return errBackupConflict
		}
		return ctx.Err()
	}
	if err := remove(ctx, record.Config, result.ObjectKey, job.Artifact.SHA256, job.Artifact.Bytes, credentials, guard); err != nil {
		if errors.Is(err, storage.ErrRemoteObjectMissing) {
			return mark("missing")
		}
		// Keep the errors.Is contract for the HTTP mapping while making the
		// underlying cause visible in the "backup delete failed" log line.
		return fmt.Errorf("%w: %v", errBackupDeleteRemote, err)
	}
	return mark("deleted")
}

// backupDestinationForDeletion resolves credentials for an existing job target
// without requiring the destination to be enabled or its KeepLast to be valid:
// history must stay deletable after a destination is retired or reconfigured.
func (a *App) backupDestinationForDeletion(ctx context.Context, target backupTarget) (backupDestinationRecord, error) {
	state, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return backupDestinationRecord{}, err
	}
	for _, record := range state.Items {
		if record.Config.ID == target.ID && backupTargetFingerprint(record) == target.Fingerprint {
			return record, nil
		}
	}
	return backupDestinationRecord{}, errBackupDeleteTarget
}

func (a *App) mutateBackupJobCAS(ctx context.Context, id string, change func(*backupJob) error) error {
	for range 5 {
		job, raw, err := a.backupReadJob(ctx, id)
		if err != nil {
			return err
		}
		if err := change(&job); err != nil {
			return err
		}
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		err = a.backupCAS(ctx, tx, backupJobPrefix+id, raw, job)
		if err == nil {
			err = tx.Commit()
		} else {
			tx.Rollback()
		}
		if !errors.Is(err, errBackupConflict) {
			return err
		}
	}
	return errBackupConflict
}

// forgetBackupSuccess drops registry entries that point at the removed job so
// the destinations page stops reporting a deleted backup as the last success.
func (a *App) forgetBackupSuccess(ctx context.Context, id string) error {
	for range 5 {
		registry, raw, err := a.backupRegistry(ctx)
		if err != nil {
			return err
		}
		changed := false
		for destID, success := range registry.Success {
			if success.JobID == id {
				delete(registry.Success, destID)
				changed = true
			}
		}
		if !changed {
			return nil
		}
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		err = a.backupCAS(ctx, tx, backupRegistryKey, raw, registry)
		if err == nil {
			err = tx.Commit()
		} else {
			tx.Rollback()
		}
		if !errors.Is(err, errBackupConflict) {
			return err
		}
	}
	return errBackupConflict
}

func (a *App) deleteBackupJobRecord(ctx context.Context, id string) error {
	column := keyColumnSQL(a.config().DBDriver)
	for range 5 {
		job, raw, err := a.backupReadJob(ctx, id)
		if err != nil {
			return err
		}
		if !backupJobTerminal(job.Status) {
			return errBackupJobActive
		}
		for _, result := range job.Results {
			if result.State == "succeeded" && result.ObjectKey != "" && !backupPrunedTerminal(job.Pruned[result.DestinationID].State) {
				return errBackupDeleteRemote
			}
		}
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		// Discovery pages first, job row by CAS: the same order and reasoning as
		// pruneBackupHistory, so an interrupted delete stays recoverable.
		_, err = tx.ExecContext(ctx, `DELETE FROM system_settings WHERE `+column+` LIKE ?`, backupDiscoveryPrefix+id+".%")
		if err == nil {
			result, execErr := tx.ExecContext(ctx, `DELETE FROM system_settings WHERE `+column+`=? AND value=?`, backupJobPrefix+id, raw)
			err = execErr
			if err == nil {
				var affected int64
				affected, err = result.RowsAffected()
				if err == nil && affected != 1 {
					err = errBackupConflict
				}
			}
		}
		if err == nil {
			err = tx.Commit()
		} else {
			tx.Rollback()
		}
		if !errors.Is(err, errBackupConflict) {
			return err
		}
	}
	return errBackupConflict
}
