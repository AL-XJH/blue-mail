package app

import (
	"blue-mail-api/internal/backup"
	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/online"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"runtime"
)

func (a *App) backupCaptureCapabilityFor(ctx context.Context) (string, string) {
	driver := normalizeDatabaseConfig(*a.config()).DBDriver
	if driver != databaseDriverSQLite && driver != databaseDriverMySQL && driver != databaseDriverPostgres {
		return "", "database_unsupported"
	}
	encryption, err := a.backupEncryptionConfiguration(ctx)
	if err != nil {
		return "", "configuration_unavailable"
	}
	if encryption.Mode != "password" || !validStoredBackupPassword(encryption.Password) || !passwordDescriptor(encryption.Recipient) || a.config().BackupWorkspace == "" || a.config().BackupArtifactDir == "" {
		return "", "configuration_required"
	}
	if _, err := a.backupMasterKey(); err != nil {
		return "", "configuration_required"
	}
	data, err := resolvedBackupDirectory(a.config().DataDir)
	if err != nil {
		return "", "workspace_unavailable"
	}
	mail, err := resolvedBackupDirectory(a.config().MaildirRoot)
	if err != nil {
		return "", "workspace_unavailable"
	}
	work, err := resolvedBackupDirectory(a.config().BackupWorkspace)
	if err != nil {
		return "", "workspace_unavailable"
	}
	objects, err := resolvedBackupDirectory(a.config().BackupArtifactDir)
	if err != nil || backupPathWithin(data, work) || backupPathWithin(mail, work) || backupPathWithin(data, objects) || backupPathWithin(mail, objects) {
		return "", "workspace_unavailable"
	}
	info, err := os.Stat(work)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", "workspace_unavailable"
	}
	return encryption.Recipient, ""
}

// backupCaptureConfigurationError keeps the safe capability reason so callers
// can distinguish an unavailable workspace or store from a changed recipient
// configuration. It is still an errBackupExecution for HTTP error mapping.
type backupCaptureConfigurationError struct{ reason string }

func (e backupCaptureConfigurationError) Error() string { return e.reason }
func (e backupCaptureConfigurationError) Unwrap() error { return errBackupExecution }

func (a *App) backupCaptureConfigurationFor(ctx context.Context) (string, error) {
	recipient, reason := a.backupCaptureCapabilityFor(ctx)
	if reason != "" {
		return "", backupCaptureConfigurationError{reason: reason}
	}
	return recipient, nil
}

func (a *App) handleBackupCapabilities(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	recipient, reason := a.backupCaptureCapabilityFor(r.Context())
	response := map[string]any{"onlineBackupAvailable": reason == ""}
	discoveryKey, discoveryKeyErr := a.backupMasterKey()
	clear(discoveryKey)
	_, discoveryPolicyErr := a.backupNetworkPolicy()
	response["discoveryAvailable"] = discoveryKeyErr == nil && discoveryPolicyErr == nil
	response["restoreMaxBytes"] = backupMaxBytes
	_, restoreErr := a.backupRestoreRoot()
	response["restoreAvailable"] = restoreErr == nil
	_, _, driveErr := a.backupDriveOAuthConfigFor(r.Context())
	response["driveOAuthAvailable"] = driveErr == nil
	if encryption, err := a.backupEncryptionConfiguration(r.Context()); err == nil {
		response["encryptionMode"] = encryption.Mode
	}
	if reason != "" {
		response["reason"] = reason
	} else {
		response["recipient"] = recipient
	}
	respondJSON(w, http.StatusOK, response)
}

// Updates only short-lived metadata. All collection, hashing, encryption and
// filesystem publication must happen OUTSIDE this function and DB transactions.
func (a *App) updateBackupCapture(ctx context.Context, lease backupLease, phase string, artifact *catalog.Entry, summary *OnlineBackupSummary) (backupJob, error) {
	for range 5 {
		job, raw, err := a.backupReadJob(ctx, lease.ID)
		if err != nil {
			return job, err
		}
		registry, registryRaw, err := a.backupRegistry(ctx)
		if err != nil {
			return job, err
		}
		if job.Status != "running" || job.WorkerToken != lease.Token || registry.Active == nil || registry.Active.ID != lease.ID || registry.Active.Token != lease.Token || !registry.Active.Until.After(a.now()) {
			return job, errBackupConflict
		}
		if job.CancelRequested {
			return job, context.Canceled
		}
		job.Phase = phase
		if artifact != nil {
			job.Artifact = *artifact
		}
		if summary != nil {
			copy := *summary
			job.Summary = &copy
		}
		if err := ctx.Err(); err != nil {
			return job, err
		}
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return job, err
		}
		err = a.backupCASCompare(ctx, tx, backupRegistryKey, registryRaw)
		if err == nil {
			err = a.backupCAS(ctx, tx, backupJobPrefix+job.ID, raw, job)
		}
		err = a.endBackupLeaseWrite(tx, registry.Active.Until, err)
		if !errors.Is(err, errBackupConflict) {
			return job, err
		}
	}
	return backupJob{}, errBackupConflict
}

// backupProtectedArtifacts returns the artifact IDs still referenced by queued
// jobs. An unreadable queue returns an error so retention is skipped rather than
// deleting a source that a later claim may still need.
func (a *App) backupProtectedArtifacts(ctx context.Context, lease backupLease, extra string) (map[string]struct{}, error) {
	registry, rows, err := a.readBackupQueueSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	if registry.Active == nil || registry.Active.ID != lease.ID || registry.Active.Token != lease.Token {
		return nil, errBackupConflict
	}
	active, err := a.openBackupQueueJob(rows, lease.ID, lease.Token)
	if err != nil {
		return nil, err
	}
	if active.Kind != "snapshot" || active.CancelRequested {
		return nil, errBackupConflict
	}
	protected := map[string]struct{}{extra: {}}
	for _, id := range registry.Pending {
		job, err := a.openBackupQueueJob(rows, id, "")
		if err != nil {
			return nil, err
		}
		if job.Artifact.ID != "" {
			protected[job.Artifact.ID] = struct{}{}
		}
	}
	if !registry.Active.Until.After(a.now()) {
		return nil, errBackupConflict
	}
	return protected, nil
}

// backupSnapshotFailureClass reduces a preparation error to a stable code safe
// for logs. The wrapped errors can carry private paths and message IDs, so only
// the class ever crosses this boundary.
func backupSnapshotFailureClass(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, online.ErrSourceMissing):
		return "source_missing"
	case errors.Is(err, online.ErrSourceChanged):
		return "source_changed"
	case errors.Is(err, online.ErrUnsafePath):
		return "unsafe_path"
	case errors.Is(err, online.ErrFileLimit):
		return "file_limit"
	case errors.Is(err, online.ErrFileIO):
		return "file_io"
	case errors.Is(err, errBackupSnapshotInvalid):
		return "snapshot_invalid"
	case errors.Is(err, errBackupExportRuntime):
		return "export_runtime"
	default:
		return "other"
	}
}

// Returns only safe stage codes. The prepared private report with paths and
// message IDs is never persisted in task JSON or returned by HTTP.
func (a *App) createBackupArtifact(ctx context.Context, lease backupLease, job backupJob) (backupJob, string) {
	recipient, err := a.backupCaptureConfigurationFor(ctx)
	if err != nil {
		var failure backupCaptureConfigurationError
		if errors.As(err, &failure) {
			switch failure.reason {
			case "database_unsupported", "workspace_unavailable", "configuration_unavailable":
				return job, failure.reason
			}
		}
		return job, "capture_configuration_changed"
	}
	if recipient != job.Recipient {
		return job, "capture_configuration_changed"
	}
	encryption, err := a.backupEncryptionConfiguration(ctx)
	if err != nil || encryption.Mode != "password" || !validStoredBackupPassword(encryption.Password) || encryption.Recipient != recipient {
		return job, "capture_configuration_changed"
	}
	prepare := a.backupPrepareSnapshot
	if prepare == nil {
		prepare = PrepareOnlineBackup
	}
	opts := DefaultOnlineBackupOptions()
	// Reserve transport/container overhead, with a second hard ciphertext cap.
	// Long PAX paths can still exceed the cap; such output is safely rejected.
	opts.MaxBytes = backupMaxBytes - (128 << 20)
	prepared, err := prepare(ctx, *a.config(), a.config().BackupWorkspace, opts)
	if err != nil {
		a.log.Warn("backup snapshot preparation failed", "job", job.ID, "class", backupSnapshotFailureClass(err))
		return job, "snapshot_failed"
	}
	defer prepared.Close()
	job, err = a.updateBackupCapture(ctx, lease, "encrypting", nil, &prepared.Report.Summary)
	if err != nil {
		return job, "capture_interrupted"
	}
	file, err := os.CreateTemp(a.config().BackupWorkspace, ".blue-mail-encrypted-*")
	if err != nil {
		return job, "encryption_failed"
	}
	defer os.Remove(file.Name()) // Only our own EXCL ciphertext temporary file.
	defer file.Close()
	digest := sha256.New()
	bounded := backupCipherWriter{dst: io.MultiWriter(file, digest), remaining: backupMaxBytes}
	limits := backup.Limits{MaxBytes: opts.MaxBytes, MaxEntries: opts.MaxEntries}
	driver := normalizeDatabaseConfig(*a.config()).DBDriver
	if driver == databaseDriverSQLite {
		_, err = backup.WriteOnlinePassword(ctx, prepared.Path, &bounded, encryption.Password, limits)
	} else {
		_, err = backup.WriteNativePassword(ctx, prepared.Path, &bounded, encryption.Password, driver, limits)
	}
	if err != nil {
		return job, "encryption_failed"
	}
	current, loadErr := a.backupEncryptionConfiguration(ctx)
	if loadErr != nil || current.Recipient != encryption.Recipient {
		return job, "capture_configuration_changed"
	}
	if err := prepared.Close(); err != nil {
		return job, "snapshot_cleanup_failed"
	}
	if err := file.Sync(); err != nil {
		return job, "encryption_failed"
	}
	if err := file.Close(); err != nil {
		return job, "encryption_failed"
	}
	// Fence before filesystem publication and again before allowing upload. An
	// interruption between publication and attachment may leave a valid orphan
	// ciphertext. Never delete catalog objects based on an uncertain DB outcome.
	job, err = a.updateBackupCapture(ctx, lease, "encrypting", nil, nil)
	if err != nil {
		return job, "capture_interrupted"
	}
	key, err := a.backupMasterKey()
	if err != nil {
		return job, "key_unavailable"
	}
	entry, err := catalog.Publish(ctx, a.config().BackupArtifactDir, file.Name(), hex.EncodeToString(digest.Sum(nil)), key, backupMaxBytes)
	if err != nil {
		return job, "artifact_publication_failed"
	}
	// Local artifact copies are capped independently of remote retention. A
	// prune failure must not invalidate the just-published verified artifact.
	// 排队中的 upload job 仍可能引用较旧的 artifact，因此按引用保护，不能只靠
	// 保留份数大于 pending 上限（16）来避免 claim 时报 artifact_unavailable。
	_, err = catalog.PruneWithProtection(ctx, a.config().BackupArtifactDir, 20, key, backupMaxBytes, func() (map[string]struct{}, error) {
		return a.backupProtectedArtifacts(ctx, lease, entry.ID)
	})
	if err != nil {
		// Filesystem errors may include private catalog paths.
		a.log.Warn("backup artifact retention incomplete", "job", lease.ID)
	}
	job, err = a.updateBackupCapture(ctx, lease, "uploading", &entry, nil)
	if err != nil {
		return job, "capture_interrupted"
	}
	return job, ""
}

type backupCipherWriter struct {
	dst       io.Writer
	remaining int64
}

func (w *backupCipherWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errors.New("encrypted backup exceeds artifact size limit")
	}
	n, err := w.dst.Write(p)
	w.remaining -= int64(n)
	return n, err
}
