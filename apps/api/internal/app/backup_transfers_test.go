package app

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func assertBackupTransferDatabaseContract(t *testing.T, a *App) {
	t.Helper()
	entry, records, _ := backupJobFixture(t, a)
	job, err := a.enqueueBackupUpload(t.Context(), "transfer-contract", "transfer-contract-source", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	store := &backupTransferStore{app: a, lease: *lease}
	checkpoint := storage.Checkpoint{Version: 1, Type: "s3", SHA256: entry.SHA256, Bytes: entry.Bytes, Name: "blue-mail-0123456789abcdef0123456789abcdef.age", Phase: "uploading", UploadID: "synthetic-sensitive-multipart-session", Offset: 1, Binding: "synthetic-source-binding"}
	if err := store.Save(t.Context(), records[0].Config.ID, checkpoint); err != nil {
		t.Fatal("checkpoint contract save", err)
	}
	key, _ := store.key(records[0].Config.ID)
	var ciphertext string
	if err := a.db.QueryRow(`SELECT value FROM system_settings WHERE `+keyColumnSQL(a.config().DBDriver)+`=?`, key).Scan(&ciphertext); err != nil || strings.Contains(ciphertext, checkpoint.UploadID) {
		t.Fatal("checkpoint was not encrypted", err)
	}
	if err := a.finishBackupUpload(t.Context(), *lease, nil, "upload_failed"); err != nil {
		t.Fatal(err)
	}
	_, vaultRaw, _ := a.loadBackupDestinationState(t.Context())
	resumed, err := a.resumeBackupUpload(t.Context(), job.ID, "synthetic-contract-admin", backupRevision(vaultRaw))
	if err != nil || resumed.Status != "queued" || resumed.ResumeCount != 1 {
		t.Fatal("checkpoint resume contract enqueue", err)
	}
	if _, after, err := a.loadBackupDestinationState(t.Context()); err != nil || after != vaultRaw {
		t.Fatal("resume changed the destination revision", err)
	}
	lease2, err := a.claimBackupUpload(t.Context())
	if err != nil || lease2 == nil || lease2.ID != job.ID {
		t.Fatal(err)
	}
	store2 := &backupTransferStore{app: a, lease: *lease2}
	loaded, err := store2.Load(t.Context(), records[0].Config.ID)
	if err != nil || loaded.UploadID != checkpoint.UploadID || loaded.Offset != 1 {
		t.Fatal("cross-instance checkpoint was lost", err)
	}
	if err := store.Save(t.Context(), records[0].Config.ID, checkpoint); !errors.Is(err, errBackupConflict) {
		t.Fatal("stale worker overwrote checkpoint", err)
	}
	if err := a.finishBackupUpload(t.Context(), *lease2, nil, "synthetic-contract-finish"); err != nil {
		t.Fatal(err)
	}
}

func TestBackupResumeDoesNotPretendToRetryOnlyFailedRecoveryIndexes(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(map[bool]string{false: "index-only", true: "mixed-cipher-and-index"}[mixed], func(t *testing.T) {
			a := newTestApp(t)
			entry, records, _ := backupJobFixture(t, a)
			ids := []string{records[0].Config.ID}
			if mixed {
				ids = append(ids, records[1].Config.ID)
			}
			job, err := a.enqueueBackupUpload(t.Context(), "index-resume-actor", "index-resume-request-0001", entry.ID, ids)
			if err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(t.Context())
			if err != nil || lease == nil {
				t.Fatal(err)
			}
			store := &backupTransferStore{app: a, lease: *lease}
			completed := storage.Checkpoint{Version: 1, Type: records[0].Config.Type, SHA256: entry.SHA256, Bytes: entry.Bytes, Name: "blue-mail-0123456789abcdef0123456789abcdef.age", Phase: "completed", Offset: entry.Bytes}
			if err := store.Save(t.Context(), records[0].Config.ID, completed); err != nil {
				t.Fatal(err)
			}
			now := a.now().UTC()
			indexedFailure := storage.Result{DestinationID: records[0].Config.ID, State: "succeeded", CompletedAt: &now, ObjectKey: records[0].Config.S3.Prefix + "/" + completed.Name, RecoveryIndexState: "failed", RecoveryIndexErrorCode: "recovery_index_publish_failed"}
			results := []storage.Result{indexedFailure}
			code := "recovery_index_publish_failed"
			if mixed {
				partial := completed
				partial.Type, partial.Phase, partial.Offset = records[1].Config.Type, "uploading", entry.Bytes/2
				if err := store.Save(t.Context(), records[1].Config.ID, partial); err != nil {
					t.Fatal(err)
				}
				results = append(results, storage.Result{DestinationID: records[1].Config.ID, State: "failed", ErrorCode: "network_error"})
				code = "upload_failed"
			}
			if err := a.finishBackupUpload(t.Context(), *lease, results, code); err != nil {
				t.Fatal(err)
			}
			stored, _, err := a.backupReadJob(t.Context(), job.ID)
			if err != nil || stored.Status != "partial" || backupJobResponse(stored).CanResume != mixed {
				t.Fatal("DTO advertised the wrong continuation capability", err)
			}
			_, vaultRaw, err := a.loadBackupDestinationState(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			client := backupLoggedInAdmin(t, a)
			var response backupJobView
			status := client.do("POST", "/api/admin/backups/jobs/"+job.ID+"/resume", map[string]string{"destinationsRevision": backupRevision(vaultRaw)}, &response)
			if !mixed {
				if status != http.StatusConflict {
					t.Fatal("index-only continuation API falsely accepted work", status)
				}
				if _, err := a.resumeBackupUpload(t.Context(), job.ID, "index-resume-actor", backupRevision(vaultRaw)); !errors.Is(err, errBackupResume) {
					t.Fatal("index-only continuation bypassed API capability check", err)
				}
				unchanged, _, err := a.backupReadJob(t.Context(), job.ID)
				if err != nil || unchanged.ResumeCount != 0 || len(unchanged.Results) != 1 || jsonEncode(unchanged.Results[0]) != jsonEncode(indexedFailure) {
					t.Fatal("rejected index-only continuation changed durable receipt", err)
				}
				return
			}
			if status != http.StatusAccepted || response.ResumeCount != 1 {
				t.Fatal("mixed transfer could not continue failed ciphertext", status)
			}
			resumed, err := a.claimBackupUpload(t.Context())
			if err != nil || resumed == nil {
				t.Fatal(err)
			}
			a.backupUploadFile = func(ctx context.Context, _ *os.File, _ string, cfg storage.Config, opts storage.Options, _ func(string) (storage.Credentials, error)) (storage.Report, error) {
				if len(cfg.Destinations) != 1 || cfg.Destinations[0].ID != records[1].Config.ID {
					t.Fatal("index failure caused successful ciphertext to upload again")
				}
				checkpoint, err := opts.Checkpoints.Load(ctx, records[1].Config.ID)
				if err != nil || checkpoint.Offset != entry.Bytes/2 {
					t.Fatal("failed ciphertext checkpoint lost", err)
				}
				checkpoint.Offset, checkpoint.Phase = entry.Bytes, "completed"
				if err := opts.Checkpoints.Save(ctx, records[1].Config.ID, *checkpoint); err != nil {
					t.Fatal(err)
				}
				at := a.now().UTC()
				return storage.Report{Destinations: []storage.Result{{DestinationID: records[1].Config.ID, State: "succeeded", ObjectKey: completed.Name, CompletedAt: &at, RecoveryIndexState: "succeeded"}}}, nil
			}
			a.runBackupUpload(t.Context(), *resumed)
			finished, _, err := a.backupReadJob(t.Context(), job.ID)
			if err != nil || finished.Status != "partial" || finished.ErrorCode != "recovery_index_publish_failed" || len(finished.Results) != 2 || jsonEncode(finished.Results[0]) != jsonEncode(indexedFailure) || finished.Results[1].RecoveryIndexState != "succeeded" || backupJobResponse(finished).CanResume {
				t.Fatal("mixed continuation cleared failed index or claimed it had been repaired", finished.Status, err)
			}
		})
	}
}

func TestBackupTransferSQLiteDatabaseContract(t *testing.T) {
	assertBackupTransferDatabaseContract(t, newTestApp(t))
}

func TestBackupResumeSkipsSuccessfulTargetsAndPreservesNewerSuccess(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
	oldTime := a.now().UTC()
	job, err := a.enqueueBackupUpload(t.Context(), "synthetic-transfer", "synthetic-transfer-partial", entry.ID, []string{records[0].Config.ID, records[1].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	a.backupUploadFile = func(ctx context.Context, _ *os.File, hash string, cfg storage.Config, opts storage.Options, _ func(string) (storage.Credentials, error)) (storage.Report, error) {
		results := []storage.Result{}
		for _, destination := range cfg.Destinations {
			state := storage.Checkpoint{Version: 1, Type: destination.Type, SHA256: entry.SHA256, Bytes: entry.Bytes, Name: "blue-mail-0123456789abcdef0123456789abcdef.age", Phase: "uploading", Offset: entry.Bytes / 2, UploadID: "synthetic-private-session"}
			result := storage.Result{DestinationID: destination.ID, State: "failed", ErrorCode: "network_error"}
			if destination.Type == "webdav" {
				state.Phase = "completed"
				state.Offset = entry.Bytes
				result.State = "succeeded"
				result.ErrorCode = ""
				result.CompletedAt = &oldTime
				result.ObjectKey = "blue-mail-0123456789abcdef0123456789abcdef.age"
			}
			if err := opts.Checkpoints.Save(ctx, destination.ID, state); err != nil {
				t.Fatal(err)
			}
			results = append(results, result)
		}
		return storage.Report{SHA256: hash, Bytes: entry.Bytes, Destinations: results}, storage.ErrPartialFailure
	}
	a.runBackupUpload(t.Context(), *lease)
	stored, raw, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || stored.Status != "partial" || !backupJobResponse(stored).CanResume {
		t.Fatal("partial transfer did not become resumable", err)
	}
	public := jsonEncode(backupJobResponse(stored))
	if strings.Contains(public, "synthetic-private-session") || strings.Contains(public, "uploadId") || strings.Contains(public, "fingerprint") {
		t.Fatal("private checkpoint appeared in public progress")
	}
	// An uploaded snapshot must resume the existing archive, never capture live
	// mail again. Keep the same task ID and source receipt.
	stored.Kind, stored.Recipient = "snapshot", "synthetic-public-recipient"
	if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+job.ID, raw, stored); err != nil {
		t.Fatal(err)
	}
	newerTime := oldTime.Add(2 * time.Minute)
	a.setNow(func() time.Time { return newerTime })
	newer, err := a.enqueueBackupUpload(t.Context(), "synthetic-transfer", "synthetic-transfer-newer", entry.ID, []string{records[0].Config.ID, records[1].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	newLease, err := a.claimBackupUpload(t.Context())
	if err != nil || newLease == nil {
		t.Fatal(err)
	}
	if err := a.finishBackupUpload(t.Context(), *newLease, []storage.Result{{DestinationID: records[0].Config.ID, State: "succeeded", CompletedAt: &newerTime, ObjectKey: "s3/blue-mail-11111111111111111111111111111111.age"}, {DestinationID: records[1].Config.ID, State: "succeeded", CompletedAt: &newerTime, ObjectKey: "blue-mail-11111111111111111111111111111111.age"}}, ""); err != nil {
		t.Fatal(err)
	}
	vault, vaultRaw, _ := a.loadBackupDestinationState(t.Context())
	vault.Items[1].KeepLast = 1
	vault.Items[0].KeepLast = 1
	if err := a.saveBackupDestinationState(t.Context(), vaultRaw, vault); err != nil {
		t.Fatal(err)
	}
	_, vaultRaw, _ = a.loadBackupDestinationState(t.Context())
	a.setNow(func() time.Time { return oldTime.Add(3 * time.Minute) })
	resumed, err := a.resumeBackupUpload(t.Context(), job.ID, "synthetic-admin", backupRevision(vaultRaw))
	if err != nil || resumed.ResumeCount != 1 || resumed.ID != job.ID {
		t.Fatal(err)
	}
	duplicate, err := a.resumeBackupUpload(t.Context(), job.ID, "synthetic-admin", backupRevision(vaultRaw))
	if err != nil || duplicate.ResumeCount != 1 {
		t.Fatal("resume request appended twice", err)
	}
	registry, _, _ := a.backupRegistry(t.Context())
	if len(registry.Pending) != 1 {
		t.Fatal("resume duplicated queue work")
	}
	second, err := a.claimBackupUpload(t.Context())
	if err != nil || second == nil {
		t.Fatal(err)
	}
	claimed, _, _ := a.backupReadJob(t.Context(), job.ID)
	if claimed.Phase != "uploading" {
		t.Fatal("resumed snapshot reentered collection")
	}
	restarted := cloneTestApp(a)
	restarted.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
		t.Fatal("old successful target triggered retention after resume")
		return nil
	}
	restarted.backupPrepareSnapshot = func(context.Context, Config, string, OnlineBackupOptions) (*PreparedOnlineBackup, error) {
		t.Fatal("resume recollected mail")
		return nil, nil
	}
	restarted.backupUploadFile = func(ctx context.Context, _ *os.File, _ string, cfg storage.Config, opts storage.Options, _ func(string) (storage.Credentials, error)) (storage.Report, error) {
		if len(cfg.Destinations) != 1 || cfg.Destinations[0].ID != records[0].Config.ID {
			t.Fatal("already successful destination uploaded again")
		}
		state, err := opts.Checkpoints.Load(ctx, records[0].Config.ID)
		if err != nil || state.UploadID != "synthetic-private-session" || state.Offset != entry.Bytes/2 {
			t.Fatal("new instance lost checkpoint", err)
		}
		state.Offset, state.Phase = entry.Bytes, "completed"
		if err := opts.Checkpoints.Save(ctx, records[0].Config.ID, *state); err != nil {
			t.Fatal(err)
		}
		now := a.now().UTC()
		return storage.Report{Destinations: []storage.Result{{DestinationID: records[0].Config.ID, State: "succeeded", CompletedAt: &now, ObjectKey: "s3/blue-mail-22222222222222222222222222222222.age"}}}, nil
	}
	restarted.runBackupUpload(t.Context(), *second)
	finished, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || finished.Status != "succeeded" || len(finished.Results) != 2 || finished.ResumeCount != 1 || len(finished.ResumeAudit) != 1 {
		t.Fatal("resume lost final result or audit", err)
	}
	registry, _, _ = a.backupRegistry(t.Context())
	if registry.Success[records[1].Config.ID].JobID != newer.ID || !registry.Success[records[1].Config.ID].At.Equal(newerTime) {
		t.Fatal("resuming older partial task regressed recent success")
	}
	if registry.Success[records[0].Config.ID].JobID != newer.ID || !registry.Success[records[0].Config.ID].At.Equal(newerTime) {
		t.Fatal("late resumed success replaced a newer backup's recent-success record")
	}
}

// partialTransferFixture leaves a durable receipt and a different target with
// an incomplete checkpoint, just as a mixed upload does before a resume.
func partialTransferFixture(t *testing.T) (*App, backupJob, string) {
	t.Helper()
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	first, second := records[0].Config, records[1].Config
	job, err := a.enqueueBackupUpload(ctx, "actor", "partial-transfer-source", entry.ID, []string{first.ID, second.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal("claim", err)
	}
	store := backupTransferStore{app: a, lease: *lease}
	cp := storage.Checkpoint{Version: 1, Type: second.Type, SHA256: entry.SHA256, Bytes: entry.Bytes, Phase: "uploading", Offset: 1}
	if err := store.Save(ctx, second.ID, cp); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	results := []storage.Result{
		{DestinationID: first.ID, State: "succeeded", CompletedAt: &now, ObjectKey: "synthetic/receipt.age", RecoveryIndexState: "succeeded"},
		{DestinationID: second.ID, State: "failed", ErrorCode: "network_error"},
	}
	retention := []backupRetentionResult{{DestinationID: first.ID, Deleted: 2, ErrorCode: "retention_delete_failed"}}
	if err := a.finishBackupUpload(ctx, *lease, results, "upload_failed", retention); err != nil {
		t.Fatal(err)
	}
	job, _, err = a.backupReadJob(ctx, job.ID)
	if err != nil || !canResumeBackupUpload(job) || len(job.Retention) != 1 {
		t.Fatal("expected resumable job", err)
	}
	_, vault, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return a, job, backupRevision(vault)
}

func TestBackupResumePreflightFailureKeepsReceipts(t *testing.T) {
	a, job, revision := partialTransferFixture(t)
	ctx := t.Context()
	if _, err := a.resumeBackupUpload(ctx, job.ID, "actor", revision); err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal("resume claim", err)
	}
	if err := os.Remove(filepath.Join(a.config().BackupArtifactDir, job.Artifact.ID+".age")); err != nil {
		t.Fatal(err)
	}
	a.runBackupUpload(ctx, *lease)
	after, _, err := a.backupReadJob(ctx, job.ID)
	if err != nil || after.Status != "partial" || after.ErrorCode != "artifact_unavailable" || jsonEncode(after.Results) != jsonEncode(job.Results) {
		t.Fatalf("resume lost prior results, status=%s code=%s results=%v err=%v", after.Status, after.ErrorCode, after.Results, err)
	}
	if len(after.Retention) != 1 || after.Retention[0] != job.Retention[0] {
		t.Fatal("failed resume lost prior retention outcome")
	}
}

func TestBackupConcurrentResumeReplaysCommittedAttempt(t *testing.T) {
	for _, claim := range []bool{false, true} {
		t.Run(map[bool]string{false: "queued", true: "running"}[claim], func(t *testing.T) {
			a, job, revision := partialTransferFixture(t)
			ctx := t.Context()
			other := cloneTestApp(a)
			// Pause one admission at the audit timestamp, after it read the
			// registry. A second instance wins and may already claim the job.
			other.setNow(func() time.Time {
				other.setNow(a.now)
				if _, err := a.resumeBackupUpload(ctx, job.ID, "winner", revision); err != nil {
					t.Fatal(err)
				}
				if claim {
					if lease, err := a.claimBackupUpload(ctx); err != nil || lease == nil {
						t.Fatal("claim", err)
					}
				}
				return a.now()
			})
			got, err := other.resumeBackupUpload(ctx, job.ID, "retry", revision)
			want := "queued"
			if claim {
				want = "running"
			}
			if err != nil || got.ID != job.ID || got.Status != want || got.ResumeCount != 1 || len(got.ResumeAudit) != 1 || got.ResumeAudit[0].ActorID != "winner" {
				t.Fatalf("concurrent retry returned status=%s attempts=%d audit=%v err=%v", got.Status, got.ResumeCount, got.ResumeAudit, err)
			}
			registry, _, err := a.backupRegistry(ctx)
			if err != nil || claim && (registry.Active == nil || registry.Active.ID != job.ID || len(registry.Pending) != 0) || !claim && (len(registry.Pending) != 1 || registry.Pending[0] != job.ID) {
				t.Fatal("duplicate or missing resume", err)
			}
		})
	}
}

func TestBackupManualDeleteExcludesResume(t *testing.T) {
	a, job, revision := partialTransferFixture(t)
	ctx := t.Context()
	called := false
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		called = true
		if err := guard(ctx); err != nil {
			t.Fatal(err)
		}
		current, _, err := a.backupReadJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if backupJobResponse(current).CanResume {
			t.Error("pending delete advertised as resumable")
		}
		if _, err := a.resumeBackupUpload(ctx, job.ID, "actor", revision); !errors.Is(err, errBackupResume) {
			t.Errorf("concurrent resume: %v", err)
		}
		return nil
	}
	if err := a.deleteBackupUpload(ctx, job.ID); err != nil || !called {
		t.Fatal("delete did not finish", err)
	}
	registry, _, err := a.backupRegistry(ctx)
	if err != nil || len(registry.Pending) != 0 {
		t.Fatal("unexpected queue entry", err)
	}
}

func runPartialTransferResume(t *testing.T, a *App, job backupJob, revision string) {
	t.Helper()
	ctx := t.Context()
	if _, err := a.resumeBackupUpload(ctx, job.ID, "actor", revision); err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil || lease.ID != job.ID {
		t.Fatal("resume claim", err)
	}
	second := job.Results[1].DestinationID
	a.backupUploadFile = func(_ context.Context, _ *os.File, _ string, cfg storage.Config, _ storage.Options, _ func(string) (storage.Credentials, error)) (storage.Report, error) {
		if len(cfg.Destinations) != 1 || cfg.Destinations[0].ID != second {
			t.Fatal("resume must only retry the failed destination")
		}
		now := a.now().UTC()
		return storage.Report{Destinations: []storage.Result{{DestinationID: second, State: "succeeded", CompletedAt: &now, ObjectKey: "synthetic/resumed.age"}}}, nil
	}
	a.runBackupUpload(ctx, *lease)
	finished, _, err := a.backupReadJob(ctx, job.ID)
	if err != nil || finished.Status != "succeeded" || len(finished.Results) != 2 || jsonEncode(finished.Results[0]) != jsonEncode(job.Results[0]) || finished.Results[1].ObjectKey != "synthetic/resumed.age" {
		t.Fatal("resume did not persist both receipts", finished.Status, err)
	}
}

func TestBackupResumePreservesRetentionWarnings(t *testing.T) {
	a, job, revision := partialTransferFixture(t)
	runPartialTransferResume(t, a, job, revision)
	after, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	view := backupJobResponse(after)
	if len(view.Retention) != 1 || view.Retention[0] != job.Retention[0] {
		t.Fatal("resume dropped historical deletion count or warning", view.Retention)
	}
	filter := backupHistoryFilter{destinationID: job.Results[0].DestinationID, retentionState: "warning"}
	if !filter.matchesExceptStatus(after) {
		t.Fatal("warning no longer visible in history")
	}
	filter.destinationID = job.Results[1].DestinationID
	if filter.matchesExceptStatus(after) {
		t.Fatal("warning moved to retried target")
	}
}

func TestBackupResumeDoesNotRestorePrunedSuccess(t *testing.T) {
	a, job, revision := partialTransferFixture(t)
	ctx := t.Context()
	first, second := job.Results[0].DestinationID, job.Results[1].DestinationID
	// A newer upload pruned this copy and was itself later removed.
	stored, raw, err := a.backupReadJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored.Pruned = map[string]backupPruned{first: {State: "deleted", At: a.now(), JobID: "bkj_" + strings.Repeat("1", 32)}}
	if err := a.backupCAS(ctx, a.db, backupJobPrefix+job.ID, raw, stored); err != nil {
		t.Fatal(err)
	}
	if err := a.clearBackupSuccessForTest(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	runPartialTransferResume(t, a, job, revision)
	registry, _, err := a.backupRegistry(ctx)
	if err != nil || len(registry.Success) != 1 || registry.Success[second].JobID != job.ID {
		t.Fatal("resume should register only the newly uploaded destination", len(registry.Success), err)
	}
}

func TestBackupResumeUnavailableLegacySuccess(t *testing.T) {
	for _, state := range []string{"missing", "invalid", "unreadable"} {
		t.Run(state, func(t *testing.T) {
			a, job, revision := partialTransferFixture(t)
			ctx := t.Context()
			registry, raw, err := a.backupRegistry(ctx)
			if err != nil {
				t.Fatal(err)
			}
			second := job.Targets[1]
			legacy := backupSuccess{JobID: "bkj_" + strings.Repeat("2", 32), Fingerprint: second.Fingerprint, At: job.CreatedAt.Add(-time.Minute)}
			registry.Success[second.ID] = legacy
			if err := a.backupCAS(ctx, a.db, backupRegistryKey, raw, registry); err != nil {
				t.Fatal(err)
			}
			if state != "missing" {
				var value any = backupJob{ID: legacy.JobID}
				if state == "unreadable" {
					value = "wrong data type"
				}
				if err := a.backupCAS(ctx, a.db, backupJobPrefix+legacy.JobID, "", value); err != nil {
					t.Fatal(err)
				}
			}
			runPartialTransferResume(t, a, job, revision)
			registry, _, err = a.backupRegistry(ctx)
			if err != nil || registry.Active != nil || registry.Success[second.ID] != legacy {
				t.Fatal("resume must release the lease and preserve the unknown ordering of the legacy success", err)
			}
		})
	}
}
