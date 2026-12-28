package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"blue-mail-api/internal/backup/storage"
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

type backupDeleteCopy struct {
	DestinationID     string `json:"destinationId"`
	Action            string `json:"action"`
	Pending           bool   `json:"pending"`
	ClearsLastSuccess bool   `json:"clearsLastSuccess"`
}

type backupDeletePreview struct {
	JobID          string             `json:"jobId"`
	Kind           string             `json:"kind"`
	Copies         []backupDeleteCopy `json:"copies"`
	CandidateBytes int64              `json:"candidateBytes"`
	Blocked        bool               `json:"blocked"`
	RemoteVerified bool               `json:"remoteVerified"`
}

func (a *App) handlePreviewBackupDeletion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_, preview, err := a.planBackupDeletion(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, preview)
}

// Resolve all outstanding receipts before deleting the first copy. A stale
// destination must not cause a predictable partial delete. This only reads
// local configuration, never refreshes OAuth or probes remote storage.
func (a *App) planBackupDeletion(ctx context.Context, id string) (backupJob, backupDeletePreview, error) {
	var plan backupDeletePreview
	job, _, err := a.backupReadJob(ctx, id)
	if err != nil {
		if errors.Is(err, errBackupMissing) {
			err = errBackupJobMissing
		}
		return job, plan, err
	}
	if job.Kind == "restore" {
		return job, plan, errBackupRestoreKept
	}
	if !backupJobTerminal(job.Status) {
		return job, plan, errBackupJobActive
	}
	registry, _, err := a.backupDeletionGuard(ctx, id)
	if err != nil {
		return job, plan, err
	}
	plan = backupDeletePreview{JobID: id, Kind: backupJobKind(job), Copies: []backupDeleteCopy{}}
	var vault *backupDestinationState
	for _, result := range job.Results {
		if result.State != "succeeded" || result.ObjectKey == "" {
			continue
		}
		dest := result.DestinationID
		state := job.Pruned[dest].State
		item := backupDeleteCopy{DestinationID: dest, Pending: state == "pending", ClearsLastSuccess: registry.Success[dest].JobID == id}
		if backupPrunedTerminal(state) {
			item.Action = "skip"
		} else {
			if vault == nil {
				current, _, err := a.loadBackupDestinationState(ctx)
				if err != nil {
					return job, plan, err
				}
				vault = &current
			}
			_, _, ok := a.resolveBackupDeletionTarget(ctx, *vault, job, dest)
			if !ok {
				plan.Blocked = true
				item.Action = "blocked"
			} else {
				item.Action = "delete"
				plan.CandidateBytes += job.Artifact.Bytes
			}
		}
		plan.Copies = append(plan.Copies, item)
	}
	return job, plan, nil
}

// Rebuild the plan even if the caller already previewed it. Each remote
// operation still checks current credentials, guards and the full object.
func (a *App) deleteBackupUpload(ctx context.Context, id string) error {
	job, plan, err := a.planBackupDeletion(ctx, id)
	if err != nil {
		return err
	}
	if plan.Blocked {
		return errBackupDeleteTarget
	}
	for _, result := range job.Results {
		if result.State != "succeeded" || result.ObjectKey == "" || backupPrunedTerminal(job.Pruned[result.DestinationID].State) {
			continue
		}
		if err := a.deleteBackupJobObject(ctx, job, result); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return a.deleteBackupJobRecord(ctx, job)
}

// A restore has its own lease ID but still needs its source. Check before
// remote work and fence the delete intent against concurrent admission.
func (a *App) backupDeletionGuard(ctx context.Context, id string) (backupRegistry, string, error) {
	registry, raw, err := a.backupRegistry(ctx)
	if err != nil {
		return registry, "", err
	}
	for _, pending := range registry.Pending {
		if pending == id {
			return registry, "", errBackupJobActive
		}
	}
	if registry.Active != nil {
		if registry.Active.ID == id {
			return registry, "", errBackupJobActive
		}
		active, _, err := a.backupReadJob(ctx, registry.Active.ID)
		if err != nil {
			return registry, "", err
		}
		if active.Restore != nil && active.Restore.SourceJobID == id {
			return registry, "", errBackupJobActive
		}
	}
	return registry, raw, nil
}

func (a *App) deleteBackupJobObject(ctx context.Context, job backupJob, result storage.Result) error {
	vault, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return err
	}
	target, record, ok := a.resolveBackupDeletionTarget(ctx, vault, job, result.DestinationID)
	if !ok {
		return errBackupDeleteTarget
	}
	c := record.Credentials
	credentials := storage.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Username: c.Username, Password: c.Password}
	if record.Config.Type == "drive" {
		credentials.DriveAccessToken, err = a.backupDriveToken(ctx, target.ID, target.Fingerprint)
		if err != nil {
			return errBackupDeleteTarget
		}
	}
	// Record the delete intent first: a crash between remote delete and row
	// removal must leave a receipt that keeps the job row alive.
	if err := a.mutateBackupDeletion(ctx, job, target.ID, "pending"); err != nil {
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
		if _, _, err := a.backupDeletionGuard(ctx, job.ID); err != nil {
			return err
		}
		current, _, err := a.backupReadJob(ctx, job.ID)
		if err != nil {
			return err
		}
		if !sameBackupAttempt(job, current) || !backupJobTerminal(current.Status) || current.Pruned[target.ID].State != "pending" {
			return errBackupConflict
		}
		// Readback can take minutes. The destination or its grant may have
		// been replaced since we opened the remote object.
		latest, _, err := a.loadBackupDestinationState(ctx)
		if err != nil {
			return err
		}
		if _, _, ok := a.resolveBackupDeletionTarget(ctx, latest, current, target.ID); !ok {
			return errBackupDeleteTarget
		}
		return ctx.Err()
	}
	state := "deleted"
	if err := remove(ctx, record.Config, result.ObjectKey, job.Artifact.SHA256, job.Artifact.Bytes, credentials, guard); err != nil {
		if errors.Is(err, errBackupDeleteTarget) || errors.Is(err, errBackupConflict) || errors.Is(err, errBackupJobActive) {
			return err
		}
		if errors.Is(err, storage.ErrRemoteObjectMissing) {
			state = "missing"
		} else {
			// Keep the errors.Is contract for the HTTP mapping while making the
			// underlying cause visible in the "backup delete failed" log line.
			return fmt.Errorf("%w: %v", errBackupDeleteRemote, err)
		}
	}
	// The provider confirmed the outcome. Save the receipt even if the
	// request ended, so a retry can skip this copy.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return a.mutateBackupDeletion(finish, job, target.ID, state)
}

// Disabled S3 and WebDAV destinations remain deletable. Drive refresh
// requires an enabled destination and a grant for the current OAuth client.
func (a *App) resolveBackupDeletionTarget(ctx context.Context, vault backupDestinationState, job backupJob, id string) (backupTarget, backupDestinationRecord, bool) {
	for _, target := range job.Targets {
		if target.ID != id {
			continue
		}
		for _, record := range vault.Items {
			if record.Config.ID != id || backupTargetFingerprint(record) != target.Fingerprint {
				continue
			}
			if record.Config.Type == "drive" {
				var grant backupDriveGuard
				if record.Config.Disabled || !grant.accepts(ctx, a, record) {
					break
				}
			}
			return target, record, true
		}
		break
	}
	return backupTarget{}, backupDestinationRecord{}, false
}

func (a *App) mutateBackupDeletion(ctx context.Context, planned backupJob, target, state string) error {
	id := planned.ID
	starting := state == "pending"
	for range 5 {
		var registryRaw string
		if starting {
			var err error
			_, registryRaw, err = a.backupDeletionGuard(ctx, id)
			if err != nil {
				return err
			}
		}
		job, raw, err := a.backupReadJob(ctx, id)
		if err != nil {
			return err
		}
		if !backupJobTerminal(job.Status) {
			return errBackupJobActive
		}
		if !sameBackupAttempt(planned, job) {
			return errBackupConflict
		}
		if !starting {
			// Only settle this copy's existing intent. A restore may already
			// hold a lease for another copy and does not need to be blocked.
			previous := job.Pruned[target]
			if backupPrunedTerminal(previous.State) {
				return nil
			}
			if previous.State != "pending" || previous.JobID != id {
				return errBackupConflict
			}
		}
		if err := job.recordPrune(target, backupPruned{State: state, At: a.now().UTC(), JobID: id}); err != nil {
			return err
		}
		if !starting {
			// Admission also compares and reseals this row. Retry on that
			// change without touching the restore lease or other copy receipts.
			err = a.backupCAS(ctx, a.db, backupJobPrefix+id, raw, job)
			if !errors.Is(err, errBackupConflict) {
				return err
			}
			continue
		}
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		err = a.backupCASCompare(ctx, tx, backupRegistryKey, registryRaw)
		if err == nil {
			err = a.backupCAS(ctx, tx, backupJobPrefix+id, raw, job)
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

func (a *App) deleteBackupJobRecord(ctx context.Context, planned backupJob) error {
	id := planned.ID
	for range 5 {
		job, raw, err := a.backupReadJob(ctx, id)
		if err != nil {
			return err
		}
		if !backupJobTerminal(job.Status) {
			return errBackupJobActive
		}
		if !sameBackupAttempt(planned, job) {
			return errBackupConflict
		}
		for _, result := range job.Results {
			if result.State == "succeeded" && result.ObjectKey != "" && !backupPrunedTerminal(job.Pruned[result.DestinationID].State) {
				return errBackupDeleteRemote
			}
		}
		// Discovery jobs have no remote delete intent. Check each fresh row
		// version, including after a concurrent admission changed its ciphertext.
		registry, registryRaw, err := a.backupDeletionGuard(ctx, id)
		if err != nil {
			return err
		}
		err = a.commitBackupJobDeletion(ctx, id, raw, registry, registryRaw)
		if !errors.Is(err, errBackupConflict) {
			return err
		}
	}
	return errBackupConflict
}

// Lock the registry before deleting any job rows, in the same order as
// restore admission and resume. Remove success references in this transaction
// so a failed cleanup leaves the delete retry with the same local records.
func (a *App) commitBackupJobDeletion(ctx context.Context, id, raw string, registry backupRegistry, registryRaw string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	changed := false
	for destID, success := range registry.Success {
		if success.JobID == id {
			delete(registry.Success, destID)
			changed = true
		}
	}
	if changed {
		err = a.backupCAS(ctx, tx, backupRegistryKey, registryRaw, registry)
	} else if registryRaw != "" {
		err = a.backupCASCompare(ctx, tx, backupRegistryKey, registryRaw)
	}
	// With no registry row, admission still has to change the job ciphertext.
	if err != nil {
		return err
	}
	if err := a.deleteBackupJobRowsTx(ctx, tx, id, raw); err != nil {
		return err
	}
	return tx.Commit()
}

// The job and all private child rows share a lifetime. A failed CAS (e.g.
// concurrent resume) or child cleanup must leave the full job intact.
func (a *App) deleteBackupJobRows(ctx context.Context, id, raw string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := a.deleteBackupJobRowsTx(ctx, tx, id, raw); err != nil {
		return err
	}
	return tx.Commit()
}

// SQLite LIKE uses ASCII case folding. Only index discovery pages and
// transfer checkpoints, keeping other settings out of the NOCASE index.
const sqliteBackupChildPredicate = "(substr(key,1,length('" + backupDiscoveryPrefix + "'))='" + backupDiscoveryPrefix + "' COLLATE NOCASE OR " +
	"substr(key,1,length('" + backupTransferPrefix + "'))='" + backupTransferPrefix + "' COLLATE NOCASE)"

func backupChildDeleteSQL(driver string) string {
	match := keyColumnSQL(driver) + " LIKE ? ESCAPE '!'"
	if driver == databaseDriverSQLite {
		// Independent subqueries keep both prefix searches on the partial index.
		lookup := "SELECT key FROM system_settings WHERE " + sqliteBackupChildPredicate + " AND " + match
		return "DELETE FROM system_settings WHERE key IN (" + lookup + " UNION ALL " + lookup + ")"
	}
	return "DELETE FROM system_settings WHERE " + match + " OR " + match
}

func (a *App) deleteBackupJobRowsTx(ctx context.Context, tx *sql.Tx, id, raw string) error {
	driver := a.config().DBDriver
	column := keyColumnSQL(driver)
	result, err := tx.ExecContext(ctx, "DELETE FROM system_settings WHERE "+column+"=? AND value=?", backupJobPrefix+id, raw)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return errBackupConflict
	}
	// Job IDs contain a literal underscore, a wildcard in SQL LIKE.
	suffix := strings.ReplaceAll(id, "_", "!_") + ".%"
	_, err = tx.ExecContext(ctx, backupChildDeleteSQL(driver), backupDiscoveryPrefix+suffix, backupTransferPrefix+suffix)
	return err
}
