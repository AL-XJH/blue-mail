package app

import (
	"context"
	"errors"
	"slices"
	"time"

	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/storage"
)

func (a *App) backupUploadWorker(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		select {
		case execution := <-a.backupRestoreRequests:
			a.runBackupRestore(ctx, execution)
			continue
		default:
		}
		lease, err := a.claimBackupUpload(ctx)
		if err != nil && !errors.Is(err, errBackupConflict) && ctx.Err() == nil {
			a.log.Warn("backup queue unavailable", "error", err)
			// A corrupted/unavailable queue must not produce a log storm or a
			// tight retry loop competing with normal mail database operations.
			timer := time.NewTimer(10 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		if lease != nil {
			a.runBackupUpload(ctx, *lease)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-a.backupWake:
		case execution := <-a.backupRestoreRequests:
			a.runBackupRestore(ctx, execution)
		}
	}
}

// Stop before reading the result, and also on panic before the supervisor
// recovers. Otherwise an abandoned job can renew its lease for a full hour.
func (a *App) startBackupHeartbeat(parent context.Context, lease backupLease) (context.Context, <-chan string, func()) {
	ctx, cancel := context.WithTimeout(parent, time.Hour)
	reason := make(chan string, 1)
	done := make(chan struct{})
	go a.monitorBackupUpload(ctx, lease, cancel, reason, done)
	return ctx, reason, func() {
		cancel()
		<-done
	}
}

func (a *App) monitorBackupUpload(ctx context.Context, lease backupLease, cancel context.CancelFunc, reason chan<- string, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	nextRenew := a.now().Add(5 * time.Second)
	fail := func(code string) {
		select {
		case reason <- code:
		default:
		}
		cancel()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		job, _, err := a.backupReadJob(ctx, lease.ID)
		if err != nil {
			// 单次读失败不等于租约丢失：租约仍有效时继续重试，避免一次 DB 抖动白扔长上传。
			if ctx.Err() == nil && a.now().Before(lease.Until) {
				continue
			}
			if ctx.Err() == nil {
				a.log.Warn("backup heartbeat read failed", "job", lease.ID, "error", err)
				fail("heartbeat_failed")
			}
			return
		}
		if job.Status != "running" || job.WorkerToken != lease.Token {
			fail("lease_lost")
			return
		}
		if job.CancelRequested {
			fail("user_cancelled")
			return
		}
		if a.now().Before(nextRenew) {
			continue
		}
		registry, raw, err := a.backupRegistry(ctx)
		if err != nil {
			// registry 读取失败不等于租约丢失：租约仍有效时下个 tick 重试，
			// 避免一次普通 DB 抖动让长上传被标记为 lease_lost。
			if ctx.Err() == nil && a.now().Before(lease.Until) {
				continue
			}
			if ctx.Err() == nil {
				a.log.Warn("backup heartbeat registry read failed", "job", lease.ID, "error", err)
				fail("heartbeat_failed")
			}
			return
		}
		if registry.Active == nil || registry.Active.ID != lease.ID || registry.Active.Token != lease.Token || !registry.Active.Until.After(a.now()) {
			if ctx.Err() == nil {
				fail("lease_lost")
			}
			return
		}
		if err := a.renewBackupLease(ctx, registry, raw); err != nil {
			if errors.Is(err, errBackupConflict) {
				continue
			}
			if ctx.Err() == nil && a.now().Before(lease.Until) {
				continue
			}
			if ctx.Err() == nil {
				a.log.Warn("backup heartbeat renewal failed", "job", lease.ID, "error", err)
				fail("heartbeat_failed")
			}
			return
		}
		lease.Until = registry.Active.Until
		nextRenew = a.now().Add(5 * time.Second)
	}
}

func (a *App) renewBackupLease(ctx context.Context, registry backupRegistry, raw string) error {
	until := registry.Active.Until
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	registry.Active.Until = a.now().Add(backupLeaseTTL)
	err = a.backupCAS(ctx, tx, backupRegistryKey, raw, registry)
	return a.endBackupLeaseWrite(tx, until, err)
}

func (a *App) runBackupUpload(parent context.Context, lease backupLease) {
	// A process can be suspended between claim and dispatch. Check ownership
	// before the first provider call, without waiting for the heartbeat.
	store := backupTransferStore{app: a, lease: lease, allowCancellation: true}
	state, err := store.active(parent)
	job := state.job
	if err != nil {
		if errors.Is(err, errBackupConflict) {
			return
		}
		a.log.Warn("failed to load claimed backup job", "job", lease.ID, "error", err)
		return
	}
	ctx, reason, stopHeartbeat := a.startBackupHeartbeat(parent, lease)
	defer stopHeartbeat()
	var results []storage.Result
	var retention []backupRetentionResult
	code := ""
	if job.CancelRequested {
		code = "user_cancelled"
	} else if backupJobKind(job) == "discover" {
		results, code = a.executeBackupDiscovery(ctx, lease, job)
	} else if backupJobKind(job) == "snapshot" && job.Artifact.ID == "" {
		job, code = a.createBackupArtifact(ctx, lease, job)
	}
	if code == "" && backupJobKind(job) != "discover" {
		results, code = a.executeBackupUpload(ctx, job, lease)
	}
	// Retention failures are reported separately; they must not turn a durable
	// successful upload into a failed upload or clear its trusted receipt.
	if ctx.Err() == nil && len(results) > 0 && backupJobKind(job) != "discover" {
		retention = a.runBackupRetention(ctx, lease, job, results)
	}
	deadline := errors.Is(ctx.Err(), context.DeadlineExceeded)
	stopHeartbeat()
	select {
	case why := <-reason:
		code = why
	default:
	}
	if parent.Err() != nil && (code != "" || backupJobKind(job) == "discover") {
		code = "server_shutdown"
	}
	if deadline && (code != "" || backupJobKind(job) == "discover") {
		code = "timeout"
	}
	if parent.Err() == nil {
		current, _, err := a.backupReadJob(parent, lease.ID)
		if err == nil && current.CancelRequested && backupJobKind(current) != "discover" {
			a.cleanupCancelledTransfers(parent, lease, current)
		}
	}
	// Persist termination before App.Close closes the pool. Fencing rejects a
	// stale process trying to finish after lease recovery by another instance.
	finishCtx, finishCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer finishCancel()
	if err := a.finishBackupUpload(finishCtx, lease, results, code, retention); err != nil {
		// 冲突同样需要留痕：CAS 重试耗尽时 job 会停在 running，直到租约过期被回收。
		a.log.Warn("backup result persistence failed; remote outcome may be uncertain", "job", lease.ID, "error", err)
	}
}

func (a *App) executeBackupUpload(ctx context.Context, job backupJob, leases ...backupLease) ([]storage.Result, string) {
	key, err := a.backupMasterKey()
	if err != nil {
		return nil, "key_unavailable"
	}
	defer clear(key)
	file, entry, err := catalog.Open(a.config().BackupArtifactDir, job.Artifact.ID, key, backupMaxBytes)
	if err != nil || entry.SHA256 != job.Artifact.SHA256 || entry.Bytes != job.Artifact.Bytes {
		if file != nil {
			file.Close()
		}
		return nil, "artifact_unavailable"
	}
	defer file.Close()
	vault, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return nil, "credentials_unavailable"
	}
	records := map[string]backupDestinationRecord{}
	for _, record := range vault.Items {
		records[record.Config.ID] = record
	}
	cfg := storage.Config{Version: 1, Destinations: []storage.Destination{}}
	results := map[string]storage.Result{}
	for _, result := range job.Results {
		if result.State == "succeeded" {
			results[result.DestinationID] = result
		}
	}
	credentials := map[string]storage.Credentials{}
	for _, target := range job.Targets {
		if previous, ok := results[target.ID]; ok && previous.State == "succeeded" {
			continue
		}
		record, ok := records[target.ID]
		if !ok || record.Config.Disabled || backupTargetFingerprint(record) != target.Fingerprint {
			results[target.ID] = storage.Result{DestinationID: target.ID, State: "failed", ErrorCode: "destination_changed"}
			continue
		}
		config := record.Config
		driveToken := ""
		if config.Type == "drive" {
			var tokenErr error
			driveToken, tokenErr = a.backupDriveToken(ctx, target.ID, target.Fingerprint)
			if tokenErr != nil {
				code := "credentials_unavailable"
				if errors.Is(tokenErr, errBackupDriveOAuth) {
					code = "reauthorization_required"
				}
				results[target.ID] = storage.Result{DestinationID: target.ID, State: "failed", ErrorCode: code}
				continue
			}
		}
		if config.S3 != nil {
			copy := *config.S3
			config.S3 = &copy
			if record.Credentials.SessionToken != "" {
				config.S3.SessionTokenEnv = "BACKUP_TOKEN"
			}
		}
		cfg.Destinations = append(cfg.Destinations, config)
		c := record.Credentials
		credentials[target.ID] = storage.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Username: c.Username, Password: c.Password, DriveAccessToken: driveToken}
	}
	code := ""
	if len(cfg.Destinations) > 0 {
		opts := storage.DefaultOptions()
		opts.MaxBytes = backupMaxBytes
		opts.RecoveryIndexKey = key
		opts.RecoveryIndexGuard = func(ctx context.Context, id string) error {
			if len(leases) != 1 {
				return errBackupConflict
			}
			for _, target := range job.Targets {
				if target.ID == id {
					return a.guardBackupRecoveryIndex(ctx, leases[0], target)
				}
			}
			return errBackupConflict
		}
		if len(leases) > 0 {
			opts.Checkpoints = &backupTransferStore{app: a, lease: leases[0]}
		}
		report, err := a.backupUploadFile(ctx, file, entry.SHA256, cfg, opts, func(id string) (storage.Credentials, error) {
			c, ok := credentials[id]
			if !ok {
				return c, errBackupAuth
			}
			return c, nil
		})
		if err != nil {
			code = "upload_failed"
			if errors.Is(err, storage.ErrRecoveryIndexFailure) {
				code = "recovery_index_publish_failed"
			}
		}
		for _, result := range report.Destinations {
			results[result.DestinationID] = result
		}
	}
	ordered := []storage.Result{}
	for _, target := range job.Targets {
		result, ok := results[target.ID]
		if !ok {
			result = storage.Result{DestinationID: target.ID, State: "failed", ErrorCode: "upload_failed"}
		}
		if result.State != "succeeded" {
			code = "upload_failed"
		} else if result.RecoveryIndexState != "" && result.RecoveryIndexState != "succeeded" && code == "" {
			code = "recovery_index_publish_failed"
		}
		ordered = append(ordered, result)
	}
	return ordered, code
}

// Use the same statement snapshot for the lease, cancellation, destination
// and independently rotated Drive client. None of these checks alone grants
// permission to start a transfer.
func (a *App) checkBackupTransferTarget(ctx context.Context, state backupWorkerState, target backupTarget) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, ok := state.rows[backupDestinationSetting]
	if !ok {
		return errBackupConflict
	}
	policy, err := a.backupNetworkPolicy()
	if err != nil {
		return err
	}
	vault, _, err := a.openBackupDestinationState(raw, policy)
	if err != nil {
		return err
	}
	for _, record := range vault.Items {
		if record.Config.ID == target.ID && !record.Config.Disabled && backupTargetFingerprint(record) == target.Fingerprint {
			drive := backupDriveGuard{snapshot: state.rows}
			if drive.accepts(ctx, a, record) && state.registry.Active.Until.After(a.now()) {
				return ctx.Err()
			}
			break
		}
	}
	return errBackupConflict
}

func (a *App) guardBackupRecoveryIndex(ctx context.Context, lease backupLease, target backupTarget) error {
	store := backupTransferStore{app: a, lease: lease}
	state, err := store.active(ctx, backupDestinationSetting, backupDriveClientSetting)
	if err != nil {
		return err
	}
	for _, bound := range state.job.Targets {
		if bound.ID == target.ID && bound.Fingerprint == target.Fingerprint {
			return a.checkBackupTransferTarget(ctx, state, bound)
		}
	}
	return errBackupConflict
}

func (a *App) finishBackupUpload(ctx context.Context, lease backupLease, results []storage.Result, code string, retention ...[]backupRetentionResult) error {
	var retryErr error
retryFinish:
	for range 5 {
		retryErr = nil
		state, err := a.activeBackupJob(ctx, lease, true)
		if err != nil {
			return err
		}
		job, registry := state.job, state.registry
		raw, registryRaw := state.rows[backupJobPrefix+job.ID], state.rows[backupRegistryKey]
		now := a.now().UTC()
		job.CompletedAt = &now
		job.Phase = "completed"
		// Resume reports include receipts from skipped destinations. They are
		// history, not new uploads, and their copies may already be gone.
		carried := make(map[string]bool)
		if job.ResumeCount > 0 {
			for _, previous := range job.Results {
				if previous.State == "succeeded" {
					carried[previous.DestinationID] = true
				}
			}
		}
		// A resumed transfer can fail before the uploader produces a report.
		// Its previous receipts still own remote objects and must survive.
		if job.ResumeCount == 0 || len(results) != 0 || code == "" {
			job.Results = results
		}
		// Resumes skip retention. Their empty report must preserve cleanup
		// outcomes from the original attempt, including partial failures.
		if job.ResumeCount == 0 && len(retention) > 0 {
			job.Retention = retention[0]
		}
		job.ErrorCode = code
		if job.Restore != nil && (code != "" || job.CancelRequested) {
			job.Restore.Ready = false
		}
		if job.Discovery != nil && (code != "" || job.CancelRequested) {
			job.Discovery.Ready = false
		}
		if job.Results == nil {
			job.Results = []storage.Result{}
		}
		job.Status = "failed"
		succeeded := 0
		for _, r := range job.Results {
			if r.State == "succeeded" {
				succeeded++
			}
		}
		if succeeded == len(job.Targets) && code == "" {
			job.Status = "succeeded"
		} else if succeeded > 0 {
			job.Status = "partial"
		}
		if job.CancelRequested || code == "user_cancelled" {
			job.Status = "cancelled"
			job.ErrorCode = "user_cancelled"
		} else if code == "server_shutdown" || code == "lease_lost" || code == "heartbeat_failed" {
			job.Status = "interrupted"
		}
		job.WorkerToken = ""
		// A failed upload may itself be caused by an unreadable vault. Only
		// depend on that vault when a fresh receipt can change last success.
		fresh := func(r storage.Result) bool {
			return r.State == "succeeded" && r.CompletedAt != nil &&
				!carried[r.DestinationID] && job.Pruned[r.DestinationID].State == ""
		}
		kind := backupJobKind(job)
		updatesSuccess := (kind == "upload" || kind == "snapshot") && slices.ContainsFunc(results, fresh)
		var vaultRaw string
		current := map[string]string{}
		if updatesSuccess {
			// A renamed/disabled target retains history; a new endpoint/key does not.
			vault, raw, err := a.loadBackupDestinationState(ctx)
			switch {
			case errors.Is(err, errBackupStore), errors.Is(err, errBackupKey), errors.Is(err, errBackupExecution):
				// A confirmed upload still owns its remote object. Preserve its
				// receipt without inferring any bindings from an unreadable vault.
				updatesSuccess = false
				a.log.Warn("backup destinations unreadable; keeping previous success bindings", "job", job.ID)
			case err != nil:
				return err
			default:
				vaultRaw = raw
				for _, r := range vault.Items {
					current[r.Config.ID] = backupTargetFingerprint(r)
				}
				for id := range registry.Success {
					if _, ok := current[id]; !ok {
						delete(registry.Success, id)
					}
				}
			}
		}
		for _, r := range results {
			if updatesSuccess && fresh(r) {
				for _, t := range job.Targets {
					if t.ID == r.DestinationID && current[t.ID] == t.Fingerprint {
						previous := registry.Success[t.ID]
						if job.ResumeCount > 0 && previous.Fingerprint == t.Fingerprint && previous.JobID != "" && previous.JobID != job.ID {
							created := previous.CreatedAt
							if created.IsZero() {
								previousJob, _, err := a.backupReadJob(ctx, previous.JobID)
								// Missing or corrupt history cannot establish which job
								// is newer. Preserve the pointer and finish this upload.
								if errors.Is(err, errBackupMissing) || errors.Is(err, errBackupInvalid) || errors.Is(err, errBackupKey) {
									a.log.Warn("keeping previous backup success with unavailable history", "job", job.ID, "previous_job", previous.JobID, "error", err)
									continue
								}
								if err != nil {
									a.log.Warn("backup previous success job unavailable; retrying result persistence", "job", job.ID, "previous_job", previous.JobID, "error", err)
									retryErr = err
									continue retryFinish
								}
								created = previousJob.CreatedAt
							}
							if created.After(job.CreatedAt) {
								continue
							}
						}
						if previous.Fingerprint != t.Fingerprint || !previous.At.After(*r.CompletedAt) {
							registry.Success[t.ID] = backupSuccess{At: *r.CompletedAt, CreatedAt: job.CreatedAt, Fingerprint: t.Fingerprint, JobID: job.ID}
						}
					}
				}
			}
		}
		until := registry.Active.Until
		registry.Active = nil
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		err = a.backupCAS(ctx, tx, backupRegistryKey, registryRaw, registry)
		// A destination edit between the read and commit invalidates the
		// success bindings. Retry with the new vault without rewriting it.
		if err == nil && vaultRaw != "" {
			err = a.backupCASCompare(ctx, tx, backupDestinationSetting, vaultRaw)
		}
		if err == nil {
			err = a.backupCAS(ctx, tx, backupJobPrefix+job.ID, raw, job)
		}
		err = a.endBackupLeaseWrite(tx, until, err)
		if !errors.Is(err, errBackupConflict) {
			return err
		}
	}
	if retryErr != nil {
		return retryErr
	}
	return errBackupConflict
}
