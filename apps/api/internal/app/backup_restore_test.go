package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup"
	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/install"
	"blue-mail-api/internal/backup/storage"
	"filippo.io/age"
)

// TempDir's numbered directory follows the process umask. Private backup
// workspaces must satisfy the production permission check on Unix as well.
func privateBackupTestDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func restoreJobFixture(t *testing.T, a *App) (backupJob, backupRestoreRequest, []byte) {
	t.Helper()
	_, records, _ := backupJobFixture(t, a)
	a.config().MaildirRoot = t.TempDir()
	a.config().BackupRestoreDir = privateBackupTestDir(t)
	if _, _, err := a.backfillSQLiteMessagesToMaildir(t.Context()); err != nil {
		t.Fatal(err)
	}
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	opts := DefaultOnlineBackupOptions()
	prepared, err := PrepareOnlineBackup(t.Context(), *a.config(), privateBackupTestDir(t), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	var data bytes.Buffer
	if _, err := backup.WriteOnline(t.Context(), prepared.Path, &data, identity.Recipient().String(), backup.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(data.Bytes())
	archive := filepath.Join(t.TempDir(), "recovery.age")
	if err := os.WriteFile(archive, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	key, _ := a.backupMasterKey()
	entry, err := catalog.Publish(t.Context(), a.config().BackupArtifactDir, archive, hex.EncodeToString(hash[:]), key, backupMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	job, err := a.enqueueBackupUpload(t.Context(), "restore-fixture", "restore-fixture-upload", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	if err := a.finishBackupUpload(t.Context(), *lease, []storage.Result{{DestinationID: records[0].Config.ID, State: "succeeded", CompletedAt: &now, ObjectKey: records[0].Config.S3.Prefix + "/blue-mail-0123456789abcdef0123456789abcdef.age"}}, ""); err != nil {
		t.Fatal(err)
	}
	_, raw, _ := a.loadBackupDestinationState(t.Context())
	req := backupRestoreRequest{SourceJobID: job.ID, DestinationID: records[0].Config.ID, ExpectedSHA256: entry.SHA256, DestinationsRevision: backupRevision(raw), RequestID: "restore-fixture-request", Identity: identity.String(), Confirm: true, Password: a.config().AdminPassword}
	return job, req, append([]byte{}, data.Bytes()...)
}

func TestBackupRestoreMappedPrivateRootBindsAuthenticatedRecordAndCopiedPayload(t *testing.T) {
	a := newTestApp(t)
	_, req, ciphertext := restoreJobFixture(t, a)
	job, execution, err := a.admitBackupRestore(t.Context(), "synthetic-admin", req)
	if err != nil || execution == nil {
		t.Fatal("restore admission failed", err)
	}
	a.backupDownloadFile = func(_ context.Context, _ storage.Destination, _, hash, output string, _ storage.Options, _ storage.Credentials) (storage.DownloadReceipt, error) {
		if err := os.WriteFile(output, ciphertext, 0o600); err != nil {
			return storage.DownloadReceipt{}, err
		}
		return storage.DownloadReceipt{SHA256: hash, Bytes: int64(len(ciphertext))}, nil
	}
	a.runBackupRestore(t.Context(), *execution)
	stored, raw, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || stored.Status != "succeeded" || stored.Restore == nil || !stored.Restore.Ready {
		t.Fatal("mapped-root fixture restore failed", err)
	}
	// The actual database/archive flow ran above. Emulate the authenticated
	// Linux container namespace independently of this Windows/Linux test host.
	const recordedRoot = "/synthetic-container/private-recovery"
	stored.Restore.Root = recordedRoot
	if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+job.ID, raw, stored); err != nil {
		t.Fatal(err)
	}
	originalRoot := a.config().BackupRestoreDir
	hostRoot := filepath.Join(t.TempDir(), "mapped-private-recovery")
	if err := os.Rename(originalRoot, hostRoot); err != nil {
		t.Fatal("cannot move complete private recovery root", err)
	}
	assertPrivateFailure := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatal("invalid mapped-root recovery accepted")
		}
		for _, secret := range []string{recordedRoot, originalRoot, hostRoot, a.config().DBPath, a.config().BackupSecretKey} {
			if secret != "" && strings.Contains(err.Error(), secret) {
				t.Fatal("mapped handoff error exposed source configuration")
			}
		}
	}
	_, _, err = ResolveWebRestore(t.Context(), a.config().DBPath, hostRoot, a.config().BackupSecretKey, job.ID)
	assertPrivateFailure(err)
	for _, root := range []string{"/wrong/recorded-private-root", "/", "relative", "/synthetic/../private", "/synthetic/"} {
		_, _, err := ResolveWebRestoreAt(t.Context(), a.config().DBPath, hostRoot, root, a.config().BackupSecretKey, job.ID)
		assertPrivateFailure(err)
	}
	container, receipt, err := ResolveWebRestoreAt(t.Context(), a.config().DBPath, hostRoot, recordedRoot, a.config().BackupSecretKey, job.ID)
	if err != nil || container != filepath.Join(hostRoot, stored.Restore.Directory, "recovered") || receipt != stored.Restore.ReportSHA256 {
		t.Fatal("explicit host/container mapping rejected", err)
	}
	if _, err := os.Lstat(originalRoot); !os.IsNotExist(err) {
		t.Fatal("mapped handoff recreated original recovery root")
	}
	// Resolving authenticates the report. Final installer preparation must still
	// validate the copied payload; mapping never grants permission to skip it.
	databasePath := filepath.Join(container, "snapshot", "data", "blue-mail.db")
	database, err := os.ReadFile(databasePath)
	if err != nil || len(database) == 0 {
		t.Fatal("missing recovered SQLite fixture", err)
	}
	modified := append([]byte{}, database...)
	modified[len(modified)-1] ^= 1
	if err := os.WriteFile(databasePath, modified, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolveWebRestoreAt(t.Context(), a.config().DBPath, hostRoot, recordedRoot, a.config().BackupSecretKey, job.ID); err != nil {
		t.Fatal("report-only resolver unexpectedly replaced payload validation", err)
	}
	prepared, err := install.Prepare(t.Context(), container, privateBackupTestDir(t), "/runtime/data", "/runtime/mail", backup.DefaultLimits(), receipt)
	if err == nil {
		prepared.Close()
		t.Fatal("mapped handoff installed changed payload")
	}
	assertPrivateFailure(err)
	if err := os.WriteFile(databasePath, database, 0o600); err != nil {
		t.Fatal(err)
	}
	prepared, err = install.Prepare(t.Context(), container, privateBackupTestDir(t), "/runtime/data", "/runtime/mail", backup.DefaultLimits(), receipt)
	if err != nil {
		t.Fatal("valid mapped payload could not be prepared", err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(container, "snapshot", "data", "backup-online.json")
	report, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportPath, append(report, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = ResolveWebRestoreAt(t.Context(), a.config().DBPath, hostRoot, recordedRoot, a.config().BackupSecretKey, job.ID)
	assertPrivateFailure(err)
}

func TestBackupRestoreRealArchiveAdmissionRecoveryAndPrivacy(t *testing.T) {
	a := newTestApp(t)
	source, req, data := restoreJobFixture(t, a)
	// New captures require a password, but explicit historical X25519 archive
	// metadata and its matching offline recovery identity remain supported.
	identity, err := age.ParseX25519Identity(req.Identity)
	if err != nil {
		t.Fatal(err)
	}
	storedSource, sourceRaw, err := a.backupReadJob(t.Context(), source.ID)
	if err != nil {
		t.Fatal(err)
	}
	storedSource.Recipient = identity.Recipient().String()
	if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+source.ID, sourceRaw, storedSource); err != nil {
		t.Fatal(err)
	}
	job, execution, err := a.admitBackupRestore(t.Context(), "synthetic-admin", req)
	if err != nil || execution == nil {
		t.Fatal("admission", err)
	}
	// Receipt must be bound before doing any slow network work, and repeats
	// cannot create a second private-key operation or mutate the active request.
	duplicate, next, err := a.admitBackupRestore(t.Context(), "synthetic-admin", req)
	if err != nil || next != nil || duplicate.ID != job.ID {
		t.Fatal("idempotency", err)
	}
	other := req
	other.RequestID += "-different"
	if _, _, err := a.admitBackupRestore(t.Context(), "synthetic-admin", other); !errors.Is(err, errBackupRestoreBusy) {
		t.Fatal("concurrent recovery was admitted", err)
	}
	a.backupDownloadFile = func(ctx context.Context, d storage.Destination, object, hash, output string, opts storage.Options, c storage.Credentials) (storage.DownloadReceipt, error) {
		if a.db.Stats().InUse != 0 || hash != source.Artifact.SHA256 || c.SecretAccessKey != "s3-synthetic-secret" || d.ID != req.DestinationID || opts.MaxBytes != int64(len(data)) || opts.ExpectedDownloadBytes != int64(len(data)) {
			t.Fatal("download held business connection or used unbound source")
		}
		if err := os.WriteFile(output, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return storage.DownloadReceipt{SHA256: hash, Bytes: int64(len(data))}, nil
	}
	a.runBackupRestore(t.Context(), *execution)
	if !bytes.Equal(execution.Identity, make([]byte, len(execution.Identity))) {
		t.Fatal("private identity buffer was retained")
	}
	stored, raw, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || stored.Status != "succeeded" || !stored.Restore.Ready || stored.Restore.Manifest.Scope != "online-data" {
		t.Fatal("actual age/SQLite/installer verification failed", stored.Status, stored.ErrorCode, err)
	}
	path := filepath.Join(a.config().BackupRestoreDir, stored.Restore.Directory)
	for _, name := range []string{"recovered/READY", "recovered/snapshot/data/blue-mail.db", "recovered/snapshot/data/backup-online.json"} {
		if _, err := os.Stat(filepath.Join(path, name)); err != nil {
			t.Fatal("verified recovery missing", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(path, "ciphertext.age")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("redundant download retained")
	}
	public := jsonEncode(backupJobResponse(stored))
	for _, secret := range []string{req.Identity, req.Password, a.config().BackupRestoreDir, stored.Restore.Directory, "workerToken", "fingerprint", "synthetic-secret"} {
		if strings.Contains(raw, secret) || strings.Contains(public, secret) {
			t.Fatal("secret/local path leaked to report or unencrypted storage")
		}
	}
	registry, _, _ := a.backupRegistry(t.Context())
	if registry.Active != nil || registry.Success[req.DestinationID].JobID != source.ID {
		t.Fatal("restore contaminated upload success registry")
	}
	// Source DB/session state stays live; recovery validation modifies only its
	// disposable prepared copy, not live or verified original staged data.
	if _, err := a.db.Exec("SELECT 1"); err != nil {
		t.Fatal("recovery touched live database", err)
	}
	resolved, receipt, err := ResolveWebRestore(t.Context(), a.config().DBPath, a.config().BackupRestoreDir, a.config().BackupSecretKey, job.ID)
	if err != nil || resolved != filepath.Join(path, "recovered") || receipt != stored.Restore.ReportSHA256 || len(receipt) != 64 {
		t.Fatal("authenticated maintenance handoff failed", err)
	}
	if _, _, err := ResolveWebRestore(t.Context(), a.config().DBPath, a.config().BackupRestoreDir, backupTestKey+"x", job.ID); err == nil {
		t.Fatal("handoff accepted incorrect master key")
	}
	if _, _, err := ResolveWebRestore(t.Context(), a.config().DBPath, t.TempDir(), a.config().BackupSecretKey, job.ID); err == nil {
		t.Fatal("handoff accepted another staging root")
	}
	report := filepath.Join(resolved, "snapshot", "data", "backup-online.json")
	content, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, append(content, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolveWebRestore(t.Context(), a.config().DBPath, a.config().BackupRestoreDir, a.config().BackupSecretKey, job.ID); err == nil {
		t.Fatal("handoff trusted a modified plaintext report")
	}
}

func TestBackupRestoreFailureCancellationAndRestartNeverReplay(t *testing.T) {
	for _, scenario := range []string{"wrong-key", "tampered", "download-failed", "cancel", "restart"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			_, req, data := restoreJobFixture(t, a)
			if scenario == "wrong-key" {
				key, _ := age.GenerateX25519Identity()
				req.Identity = key.String() // Upload receipts may predate public-key metadata.
			}
			job, execution, err := a.admitBackupRestore(t.Context(), "synthetic-admin", req)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "restart" {
				registry, raw, _ := a.backupRegistry(t.Context())
				registry.Active.Until = a.now().Add(-time.Second)
				if err := a.backupCAS(t.Context(), a.db, backupRegistryKey, raw, registry); err != nil {
					t.Fatal(err)
				}
				if lease, err := a.claimBackupUpload(t.Context()); err != nil || lease != nil {
					t.Fatal("private key job replayed", err)
				}
				duplicate, replay, err := a.admitBackupRestore(t.Context(), "synthetic-admin", req)
				if err != nil || replay != nil || duplicate.Status != "interrupted" {
					t.Fatal("restart recovered secret or auto-replayed restore", err)
				}
				clear(execution.Identity)
				return
			}
			a.backupDownloadFile = func(ctx context.Context, _ storage.Destination, _, hash, output string, _ storage.Options, _ storage.Credentials) (storage.DownloadReceipt, error) {
				if scenario == "download-failed" {
					return storage.DownloadReceipt{}, errors.New("synthetic provider secret must not escape")
				}
				if scenario == "cancel" {
					if err := a.cancelBackupUpload(ctx, job.ID); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "tampered" {
					data[len(data)-1] ^= 1
				}
				if err := os.WriteFile(output, data, 0o600); err != nil {
					t.Fatal(err)
				}
				return storage.DownloadReceipt{SHA256: hash, Bytes: int64(len(data))}, nil
			}
			a.runBackupRestore(t.Context(), *execution)
			stored, _, err := a.backupReadJob(t.Context(), job.ID)
			if err != nil || stored.Restore.Ready || stored.Status != "failed" && stored.Status != "cancelled" || stored.ErrorCode == "" {
				t.Fatal("failed restore advertised ready", stored.Status, stored.ErrorCode, err)
			}
			entries, err := os.ReadDir(a.config().BackupRestoreDir)
			if err != nil || len(entries) != 0 {
				t.Fatal("failed recovery leaked plaintext workspace", err)
			}
		})
	}
}

func TestBackupRestoreHTTPReauthenticationAndSourceRestrictions(t *testing.T) {
	a := newTestApp(t)
	source, req, _ := restoreJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	var body map[string]any
	wrong := req
	wrong.Password = "wrong-synthetic-password"
	if code := client.do("POST", "/api/admin/backups/restores", wrong, &body); code != http.StatusForbidden {
		t.Fatal("restore accepted wrong administrator password", code)
	}
	registry, _, _ := a.backupRegistry(t.Context())
	if registry.Active != nil || len(a.backupRestoreRequests) != 0 {
		t.Fatal("failed reauth dispatched private-key work")
	}
	// Pruned, altered receipts and unconfirmed operations are rejected before
	// network traffic or retaining the private key in a persistent work item.
	for _, mutate := range []func(*backupRestoreRequest){
		func(r *backupRestoreRequest) { r.Confirm = false },
		func(r *backupRestoreRequest) { r.ExpectedSHA256 = strings.Repeat("0", 64) },
		func(r *backupRestoreRequest) { r.DestinationsRevision = "stale" },
		func(r *backupRestoreRequest) { r.DestinationID = "unrelated-destination" },
	} {
		invalid := req
		mutate(&invalid)
		if _, _, err := a.admitBackupRestore(t.Context(), "synthetic-admin", invalid); err == nil {
			t.Fatal("invalid recovery admitted")
		}
	}
	stored, raw, _ := a.backupReadJob(t.Context(), source.ID)
	stored.Pruned = map[string]backupPruned{req.DestinationID: {State: "pending"}}
	if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+source.ID, raw, stored); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.admitBackupRestore(t.Context(), "synthetic-admin", req); !errors.Is(err, errBackupRestoreSource) {
		t.Fatal("possibly deleted copy offered for recovery", err)
	}
}

func TestBackupRestoreHTTPRequiresFreshTwoFactorAndRateLimits(t *testing.T) {
	for _, scenario := range []string{"two-factor", "rate-limit"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			_, req, _ := restoreJobFixture(t, a)
			client := backupLoggedInAdmin(t, a)
			var body map[string]any
			if scenario == "rate-limit" {
				req.Password = "synthetic-wrong-password"
				for i := 0; i < 6; i++ {
					code := client.do("POST", "/api/admin/backups/restores", req, &body)
					if i < 4 && code != http.StatusForbidden || i >= 4 && code != http.StatusTooManyRequests {
						t.Fatal("recovery reauthentication was not throttled", i, code)
					}
				}
				if len(a.backupRestoreRequests) != 0 {
					t.Fatal("incorrect authentication queued private key")
				}
				return
			}
			secret, err := newTOTPSecret()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`UPDATE users SET two_factor_secret=?,two_factor_enabled=1 WHERE email=?`, secret, a.config().AdminEmail); err != nil {
				t.Fatal(err)
			}
			if code := client.do("POST", "/api/admin/backups/restores", req, &body); code != http.StatusForbidden {
				t.Fatal("session bypassed second factor", code)
			}
			req.TwoFactorCode, err = generateTOTP(secret, a.now())
			if err != nil {
				t.Fatal(err)
			}
			if code := client.do("POST", "/api/admin/backups/restores", req, &body); code != http.StatusAccepted {
				t.Fatal("fresh reauthentication rejected", code)
			}
			execution := <-a.backupRestoreRequests
			defer clear(execution.Identity)
			if code := client.do("POST", "/api/admin/backups/restores", req, &body); code != http.StatusForbidden {
				t.Fatal("TOTP replay authorized another private-key operation", code)
			}
			if err := a.finishBackupUpload(t.Context(), execution.Lease, nil, "synthetic-stop"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBackupRestoreWorkspaceRejectsLiveOverlapAndRetainedDataLimit(t *testing.T) {
	a := newTestApp(t)
	_, req, _ := restoreJobFixture(t, a)
	original := a.config().BackupRestoreDir
	for _, directory := range []string{a.config().DataDir, a.config().MaildirRoot, a.config().BackupArtifactDir, filepath.Dir(a.config().DBPath)} {
		a.config().BackupRestoreDir = directory
		if _, _, err := a.admitBackupRestore(t.Context(), "synthetic-admin", req); err == nil {
			t.Fatal("live/capture/storage root accepted as recovery workspace")
		}
	}
	a.config().BackupRestoreDir = original
	// Cloud recovery must not depend on having the original local catalog.
	a.config().BackupArtifactDir = filepath.Join(t.TempDir(), "lost-local-catalog")
	if _, err := a.backupRestoreRoot(); err != nil {
		t.Fatal("lost local upload catalog blocked independent cloud recovery", err)
	}
	for range 8 {
		if _, err := os.MkdirTemp(original, "synthetic-retained-"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := a.admitBackupRestore(t.Context(), "synthetic-admin", req); !errors.Is(err, errBackupRestoreWorkspaceLimit) {
		t.Fatal("unbounded retained recovery workspace", err)
	}
}

// This contract tests encrypted metadata admission/CAS, not external database
// payload restoration. The synthetic fixture is intentionally never decrypted.
func assertBackupRestoreDatabaseContract(t *testing.T, a *App) {
	t.Helper()
	entry, records, _ := backupJobFixture(t, a)
	a.config().BackupRestoreDir = privateBackupTestDir(t)
	source, err := a.enqueueBackupUpload(t.Context(), "restore-contract", "restore-contract-source", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	if err := a.finishBackupUpload(t.Context(), *lease, []storage.Result{{DestinationID: records[0].Config.ID, State: "succeeded", CompletedAt: &now, ObjectKey: records[0].Config.S3.Prefix + "/blue-mail-0123456789abcdef0123456789abcdef.age"}}, ""); err != nil {
		t.Fatal(err)
	}
	identity, _ := age.GenerateX25519Identity()
	_, raw, _ := a.loadBackupDestinationState(t.Context())
	req := backupRestoreRequest{SourceJobID: source.ID, DestinationID: records[0].Config.ID, ExpectedSHA256: entry.SHA256, DestinationsRevision: backupRevision(raw), RequestID: "restore-contract-admit", Identity: identity.String(), Confirm: true}
	job, execution, err := a.admitBackupRestore(t.Context(), "contract-actor", req)
	if err != nil || execution == nil {
		t.Fatal("cross-database admission failed", err)
	}
	defer clear(execution.Identity)
	stored, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || stored.Kind != "restore" || stored.Status != "running" || stored.Restore.SourceJobID != source.ID {
		t.Fatal("restore metadata contract lost", err)
	}
	if err := a.finishBackupUpload(t.Context(), execution.Lease, nil, "synthetic-stop"); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRestoreSQLiteMetadataContract(t *testing.T) {
	assertBackupRestoreDatabaseContract(t, newTestApp(t))
}

func TestBackupRestoreReadinessRequiresCommittedSuccess(t *testing.T) {
	a := newTestApp(t)
	_, req, _ := restoreJobFixture(t, a)
	job, exec, err := a.admitBackupRestore(t.Context(), "synthetic-admin", req)
	if err != nil || exec == nil {
		t.Fatal(err)
	}
	defer exec.clearSecrets()
	// Older workers could stop after staging readiness but before completing
	// the job. Their persisted records must remain safe across an upgrade.
	if err := a.mutateBackupRetention(t.Context(), exec.Lease, job.ID, func(current *backupJob) error {
		current.Phase = "decrypting"
		current.Restore.Ready = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	staged, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || !staged.Restore.Ready || staged.Status != "running" {
		t.Fatal("missing staging receipt", err)
	}
	if backupJobResponse(staged).Restore.Ready {
		t.Error("uncommitted restore advertised ready")
	}
	registry, raw, err := a.backupRegistry(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	registry.Active.Until = a.now().Add(-time.Second)
	if err := a.backupCAS(t.Context(), a.db, backupRegistryKey, raw, registry); err != nil {
		t.Fatal(err)
	}
	if lease, err := a.claimBackupUpload(t.Context()); err != nil || lease != nil {
		t.Fatal("unexpected claim", err)
	}
	stopped, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || stopped.Status != "interrupted" || stopped.Restore.Ready || backupJobResponse(stopped).Restore.Ready {
		t.Fatal("interrupted restore still ready", err)
	}
}

func TestBackupRestoreProtectsSourceDuringManualDelete(t *testing.T) {
	for _, timing := range []string{"before-delete", "before-intent"} {
		t.Run(timing, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			source, req, _ := restoreJobFixture(t, a)
			deleter := cloneTestApp(a)
			admit := func() {
				_, execution, err := a.admitBackupRestore(ctx, "actor", req)
				if err != nil || execution == nil {
					t.Fatal("admission", err)
				}
				clear(execution.Identity)
			}
			if timing == "before-delete" {
				admit()
			} else {
				// Admit on another instance while the first intent is being built.
				deleter.setNow(func() time.Time {
					deleter.setNow(a.now)
					admit()
					return a.now()
				})
			}
			called := false
			deleter.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
				called = true
				return guard(ctx)
			}
			if err := deleter.deleteBackupUpload(ctx, source.ID); !errors.Is(err, errBackupJobActive) || called {
				t.Errorf("delete during restore: remote=%v err=%v", called, err)
			}
			stored, _, err := a.backupReadJob(ctx, source.ID)
			if err != nil || len(stored.Pruned) != 0 || stored.Status != "succeeded" {
				t.Fatal("source was removed or marked pending", err)
			}
		})
	}
}

func TestBackupRestoreQueueShutdownClearsSecrets(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	makeExecution := func() backupRestoreExecution {
		return backupRestoreExecution{Identity: []byte("synthetic-identity"), Secret: []byte("synthetic-password")}
	}
	assertCleared := func(e backupRestoreExecution) {
		t.Helper()
		for _, b := range [][]byte{e.Identity, e.Secret} {
			if !bytes.Equal(b, make([]byte, len(b))) {
				t.Fatal("restore credential retained")
			}
		}
	}
	queued, full, late := makeExecution(), makeExecution(), makeExecution()
	if !a.offerBackupRestore(queued) || a.offerBackupRestore(full) {
		t.Fatal("unexpected queue admission")
	}
	assertCleared(full)
	if string(queued.Secret) != "synthetic-password" || string(queued.Identity) != "synthetic-identity" {
		t.Fatal("cleared live credentials")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	assertCleared(queued)
	if a.offerBackupRestore(late) || len(a.backupRestoreRequests) != 0 {
		t.Fatal("queued after shutdown")
	}
	assertCleared(late)
}

// Exercise the same plan and transaction without requiring a browser session
// in worker tests. Production admits work only through writeWithBackupReauth.
func (a *App) admitBackupRestore(ctx context.Context, actor string, req backupRestoreRequest) (backupJob, *backupRestoreExecution, error) {
	job, plan, err := a.prepareBackupRestore(ctx, actor, req)
	if err != nil || plan == nil {
		return job, nil, err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return backupJob{}, nil, err
	}
	defer tx.Rollback()
	if err := a.saveBackupRestoreTx(ctx, tx, job, plan); err != nil {
		return backupJob{}, nil, err
	}
	if err := tx.Commit(); err != nil {
		return backupJob{}, nil, err
	}
	return job, plan.execution(req), nil
}

func TestBackupRestoreAdmissionRollsBackSecondFactor(t *testing.T) {
	a := newTestApp(t)
	_, req, _ := restoreJobFixture(t, a)
	admin := backupLoggedInAdmin(t, a)
	_, _, totp := loginChallengeFixture(t, a)
	req.TwoFactorCode = totp
	const path = "/api/admin/backups/restores"
	submit := func(want int) {
		t.Helper()
		if got := admin.do("POST", path, req, nil); got != want {
			t.Fatalf("status=%d want=%d", got, want)
		}
	}
	revision := req.DestinationsRevision
	req.DestinationsRevision = "stale"
	submit(409)
	req.DestinationsRevision = revision
	if _, err := a.db.Exec("CREATE TRIGGER fail_restore_insert BEFORE INSERT ON system_settings WHEN NEW.key LIKE 'backup.job.v1.%' BEGIN SELECT RAISE(ABORT,'synthetic'); END"); err != nil {
		t.Fatal(err)
	}
	submit(500)
	registry, _, err := a.backupRegistry(t.Context())
	if err != nil || registry.Active != nil || len(a.backupRestoreRequests) != 0 {
		t.Fatal("uncommitted restore dispatched", err)
	}
	if _, err := a.db.Exec("DROP TRIGGER fail_restore_insert"); err != nil {
		t.Fatal(err)
	}
	submit(202)
	execution := <-a.backupRestoreRequests
	defer execution.clearSecrets()
	submit(403)
	if err := a.finishBackupUpload(t.Context(), execution.Lease, nil, "synthetic-stop"); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRestoreRechecksAdminSession(t *testing.T) {
	for _, scenario := range []string{"role", "logout"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			_, req, _ := restoreJobFixture(t, a)
			admin := backupLoggedInAdmin(t, a)
			r := httptest.NewRequest("POST", "/api/admin/backups/restores", strings.NewReader(jsonEncode(req)))
			r.AddCookie(admin.cookie)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			want := 403
			a.requireAuth(a.requireSuperAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user := currentUser(r)
				query := "UPDATE users SET role='user' WHERE id=?"
				if scenario == "logout" {
					query = "DELETE FROM sessions WHERE user_id=?"
					want = 401
				}
				if _, err := a.db.Exec(query, user.ID); err != nil {
					t.Fatal(err)
				}
				a.handleCreateBackupRestore(w, r)
			}))).ServeHTTP(w, r)
			if w.Code != want || len(a.backupRestoreRequests) != 0 {
				t.Fatal(w.Code, want)
			}
			registry, _, err := a.backupRegistry(t.Context())
			if err != nil || registry.Active != nil {
				t.Fatal("lease created for stale administrator", err)
			}
		})
	}
}

func TestBackupRestoreRechecksLeaseAfterDriveRefresh(t *testing.T) {
	for _, mode := range []string{"cancel", "expire"} {
		t.Run(mode, func(t *testing.T) {
			f := newDiscoveryFixture(t, "drive")
			a, ctx := f.a, t.Context()
			a.backupDiscoverIndexes = func(context.Context, storage.Destination, []byte, storage.Credentials) ([]storage.RecoveryIndexEntry, error) {
				return []storage.RecoveryIndexEntry{f.entry}, nil
			}
			source := f.run(t, f.create(t, "drive-discovery-before-restore"))
			if source.Status != "succeeded" {
				t.Fatal(source.ErrorCode)
			}
			_, raw, err := a.loadBackupDestinationState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			req := backupRestoreRequest{SourceJobID: source.ID, DiscoveryEntryID: discoveryEntryID(f.entry), DestinationID: f.record.Config.ID, ExpectedSHA256: f.entry.SHA256, DestinationsRevision: backupRevision(raw), RequestID: "drive-restore-after-refresh", Identity: f.identity.String(), Confirm: true}
			job, execution, err := a.admitBackupRestore(ctx, "actor", req)
			if err != nil || execution == nil {
				t.Fatal("admission", err)
			}
			defer execution.clearSecrets()
			refreshed, downloaded := false, false
			transport := a.backupDriveOAuthClient.Transport
			a.backupDriveOAuthClient.Transport = backupDriveTestTransport(func(r *http.Request) (*http.Response, error) {
				refreshed = true
				if mode == "cancel" {
					if err := a.cancelBackupUpload(ctx, job.ID); err != nil {
						t.Fatal(err)
					}
				} else {
					a.setNow(func() time.Time { return execution.Lease.Until })
				}
				return transport.RoundTrip(r)
			})
			a.backupDownloadFile = func(context.Context, storage.Destination, string, string, string, storage.Options, storage.Credentials) (storage.DownloadReceipt, error) {
				downloaded = true
				return storage.DownloadReceipt{}, errors.New("unexpected download")
			}
			if code := a.executeBackupRestore(ctx, *execution); code != "restore_interrupted" || !refreshed || downloaded {
				t.Fatalf("refreshed=%t downloaded=%t code=%s", refreshed, downloaded, code)
			}
			if files, err := os.ReadDir(a.config().BackupRestoreDir); err != nil || len(files) != 0 {
				t.Fatal("workspace leaked", err)
			}
		})
	}
}

func TestBackupWorkerPanicStopsHeartbeatAndCleansPrivateWorkspace(t *testing.T) {
	for _, kind := range []string{"upload", "restore"} {
		t.Run(kind, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var worker context.Context
			var run func()
			var lease backupLease
			if kind == "restore" {
				_, req, _ := restoreJobFixture(t, a)
				_, exec, err := a.admitBackupRestore(ctx, "actor", req)
				if err != nil || exec == nil {
					t.Fatal("restore admission", err)
				}
				lease = exec.Lease
				a.backupDownloadFile = func(c context.Context, _ storage.Destination, _, _, _ string, _ storage.Options, _ storage.Credentials) (storage.DownloadReceipt, error) {
					worker = c
					panic("synthetic worker failure")
				}
				run = func() { a.runBackupRestore(ctx, *exec) }
			} else {
				entry, records, _ := backupJobFixture(t, a)
				if _, err := a.enqueueBackupUpload(ctx, "actor", "worker-panic-test", entry.ID, []string{records[0].Config.ID}); err != nil {
					t.Fatal(err)
				}
				claimed, err := a.claimBackupUpload(ctx)
				if err != nil || claimed == nil {
					t.Fatal("claim", err)
				}
				lease = *claimed
				a.backupUploadFile = func(c context.Context, _ *os.File, _ string, _ storage.Config, _ storage.Options, _ func(string) (storage.Credentials, error)) (storage.Report, error) {
					worker = c
					panic("synthetic worker failure")
				}
				run = func() { a.runBackupUpload(ctx, lease) }
			}
			func() {
				defer func() {
					if recover() != "synthetic worker failure" {
						t.Fatal("worker did not propagate failure")
					}
				}()
				run()
			}()
			if worker == nil || worker.Err() != context.Canceled {
				t.Error("orphaned heartbeat can renew failed job")
			}
			if kind == "restore" {
				if entries, err := os.ReadDir(a.config().BackupRestoreDir); err != nil || len(entries) != 0 {
					t.Error("failed restore retained unverified data", err)
				}
			}
			a.setNow(func() time.Time { return lease.Until })
			if next, err := a.claimBackupUpload(ctx); err != nil || next != nil {
				t.Fatal("expired lease", err)
			}
			if job, _, err := a.backupReadJob(ctx, lease.ID); err != nil || job.Status != "interrupted" {
				t.Fatal("failed job not recovered", err)
			}
		})
	}
}

func TestBackupRestoreRechecksCapacityAtDispatch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	_, req, _ := restoreJobFixture(t, a)
	job, execution, err := a.admitBackupRestore(ctx, "actor", req)
	if err != nil || execution == nil {
		t.Fatal("admission", err)
	}
	root := a.config().BackupRestoreDir
	for range backupRestoreWorkspaceLimit {
		if _, err := os.MkdirTemp(root, "retained-"); err != nil {
			t.Fatal(err)
		}
	}
	downloaded := false
	a.backupDownloadFile = func(context.Context, storage.Destination, string, string, string, storage.Options, storage.Credentials) (storage.DownloadReceipt, error) {
		downloaded = true
		return storage.DownloadReceipt{}, errors.New("unexpected download")
	}
	a.runBackupRestore(ctx, *execution)
	stored, _, err := a.backupReadJob(ctx, job.ID)
	if err != nil || downloaded || stored.Status != "failed" || stored.ErrorCode != errBackupRestoreWorkspaceLimit.Error() || stored.Restore.Directory != "" || stored.Restore.Ready {
		t.Fatalf("download=%t status=%s code=%s err=%v", downloaded, stored.Status, stored.ErrorCode, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != backupRestoreWorkspaceLimit {
		t.Fatal("changed retained workspaces", err)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "retained-") {
			t.Fatal("unexpected workspace")
		}
	}
}

func TestBackupRestorePublishesOnlyWithFinalLeaseRelease(t *testing.T) {
	for _, scenario := range []string{"success", "cancel", "expired"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			_, req, data := restoreJobFixture(t, a)
			job, execution, err := a.admitBackupRestore(ctx, "actor", req)
			if err != nil || execution == nil {
				t.Fatal("admit", err)
			}
			worker := cloneTestApp(a)
			worker.backupRestoreRequests = a.backupRestoreRequests
			worker.backupDownloadFile = func(_ context.Context, _ storage.Destination, _, hash, output string, _ storage.Options, _ storage.Credentials) (storage.DownloadReceipt, error) {
				return storage.DownloadReceipt{SHA256: hash, Bytes: int64(len(data))}, os.WriteFile(output, data, 0600)
			}
			// Inspect committed state from another connection before each write.
			// Cancel at the publication boundary after real archive verification.
			checked := false
			beforeWrite := func() {
				current, _, err := a.backupReadJob(ctx, job.ID)
				if err != nil {
					t.Fatal(err)
				}
				if current.Status == "running" && current.Restore.Ready {
					t.Error("verified workspace was published separately from lease release")
					if err := a.cancelBackupUpload(ctx, job.ID); err != nil {
						t.Fatal(err)
					}
				}
				if checked || current.Phase != "decrypting" {
					return
				}
				if _, err := os.Stat(filepath.Join(current.Restore.Root, current.Restore.Directory, "recovered", "READY")); err != nil {
					t.Fatal("missing verified archive", err)
				}
				checked = true
				switch scenario {
				case "cancel":
					if err := a.cancelBackupUpload(ctx, job.ID); err != nil {
						t.Fatal(err)
					}
				case "expired":
					a.setNow(func() time.Time { return execution.Lease.Until })
				}
			}
			worker.db = sql.OpenDB(adminInterleavingConnector{a.db.Driver(), sqliteDSN(a.config().DBPath), beforeWrite})
			worker.db.SetMaxOpenConns(1)
			defer worker.db.Close()
			worker.runBackupRestore(ctx, *execution)
			if !checked {
				t.Fatal("publication boundary not reached")
			}
			if scenario == "expired" {
				if claimed, err := a.claimBackupUpload(ctx); err != nil || claimed != nil {
					t.Fatal("recover expired lease", err)
				}
			}
			stored, _, err := a.backupReadJob(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			registry, _, err := a.backupRegistry(ctx)
			if err != nil || registry.Active != nil || registry.Success[req.DestinationID].JobID != req.SourceJobID {
				t.Fatal("wrong lease or upload success", err)
			}
			entries, err := os.ReadDir(a.config().BackupRestoreDir)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "success" {
				if !stored.resultReady() || len(stored.Results) != 1 || len(entries) != 1 {
					t.Fatalf("inconsistent publication: status=%s workspaces=%d", stored.Status, len(entries))
				}
			} else if stored.Restore.Ready || len(stored.Results) != 0 || len(entries) != 0 || !backupJobTerminal(stored.Status) {
				t.Fatalf("uncommitted recovery leaked: status=%s workspaces=%d", stored.Status, len(entries))
			}
		})
	}
}

func TestBackupRestoreAndDiscoveryFinishWithUnreadableDestinations(t *testing.T) {
	for _, kind := range []string{"restore", "discover"} {
		t.Run(kind, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			source, req, _ := restoreJobFixture(t, a)
			var job backupJob
			var run func()
			if kind == "restore" {
				admitted, execution, err := a.admitBackupRestore(ctx, "synthetic-admin", req)
				if err != nil || execution == nil {
					t.Fatal("admit restore", err)
				}
				job = admitted
				run = func() { a.runBackupRestore(ctx, *execution) }
			} else {
				admitted, err := a.enqueueBackupDiscovery(ctx, "synthetic-admin", backupDiscoveryRequest{
					DestinationID: req.DestinationID, DestinationsRevision: req.DestinationsRevision, RequestID: "unreadable-discovery-vault",
				})
				if err != nil {
					t.Fatal("enqueue discovery", err)
				}
				lease, err := a.claimBackupUpload(ctx)
				if err != nil || lease == nil || lease.ID != admitted.ID {
					t.Fatal("claim discovery", err)
				}
				job = admitted
				run = func() { a.runBackupUpload(ctx, *lease) }
			}
			const malformed = "synthetic unreadable destination state"
			if _, err := a.db.ExecContext(ctx, "UPDATE system_settings SET value=? WHERE key=?", malformed, backupDestinationSetting); err != nil {
				t.Fatal(err)
			}
			run()
			stored, raw, err := a.backupReadJob(ctx, job.ID)
			if err != nil || stored.Status != "failed" || stored.Phase != "completed" || stored.ErrorCode != "credentials_unavailable" || stored.WorkerToken != "" || stored.CompletedAt == nil {
				t.Fatal("expected terminal credentials failure", stored.Status, stored.Phase, stored.ErrorCode, err)
			}
			if stored.Restore != nil && stored.Restore.Ready || stored.Discovery != nil && stored.Discovery.Ready || strings.Contains(raw, req.Identity) {
				t.Fatal("failed job advertised readiness or exposed private identity")
			}
			registry, _, err := a.backupRegistry(ctx)
			if err != nil || registry.Active != nil || registry.Success[req.DestinationID].JobID != source.ID {
				t.Fatal("lease or previous upload receipt changed unexpectedly", err)
			}
			if raw, err := a.backupRaw(ctx, backupDestinationSetting); err != nil || raw != malformed {
				t.Fatal("terminal write changed destination state", err)
			}
			if entries, err := os.ReadDir(a.config().BackupRestoreDir); err != nil || len(entries) != 0 {
				t.Fatal("failed job left a recovery workspace", err)
			}
		})
	}
}

func TestBackupRestoreShutdownSettlesBufferedLease(t *testing.T) {
	for _, scenario := range []string{"waiting", "cancelled", "replaced"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			source, req, _ := restoreJobFixture(t, a)
			job, execution, err := a.admitBackupRestore(ctx, "actor", req)
			if err != nil || execution == nil || !a.offerBackupRestore(*execution) {
				t.Fatal("restore handoff", err)
			}
			// Observe committed state independently of the closing pool.
			observer := cloneTestApp(a)
			observer.db, err = sql.Open("sqlite", sqliteDSN(a.config().DBPath))
			if err != nil {
				t.Fatal(err)
			}
			defer observer.db.Close()
			wantStatus, wantCode := "interrupted", "server_shutdown"
			var replacement *backupRestoreExecution
			switch scenario {
			case "cancelled":
				if err := a.cancelBackupUpload(ctx, job.ID); err != nil {
					t.Fatal(err)
				}
				wantStatus, wantCode = "cancelled", "user_cancelled"
			case "replaced":
				a.setNow(func() time.Time { return execution.Lease.Until })
				if lease, err := a.claimBackupUpload(ctx); err != nil || lease != nil {
					t.Fatal("expire queued restore", err)
				}
				req.RequestID += "-replacement"
				observer.backupRestoreRequests = make(chan backupRestoreExecution, 1)
				_, replacement, err = observer.admitBackupRestore(ctx, "actor", req)
				if err != nil || replacement == nil {
					t.Fatal("replacement admission", err)
				}
				defer replacement.clearSecrets()
				wantCode = "lease_expired"
			}
			closed := make(chan error, 2)
			for range 2 {
				go func() { closed <- a.Close() }()
			}
			for range 2 {
				if err := <-closed; err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(execution.Identity, make([]byte, len(execution.Identity))) {
				t.Fatal("queued secret retained after shutdown")
			}
			stored, _, err := observer.backupReadJob(ctx, job.ID)
			if err != nil || stored.Status != wantStatus || stored.ErrorCode != wantCode || stored.CompletedAt == nil ||
				stored.WorkerToken != "" || stored.Restore.Ready || stored.Restore.Directory != "" {
				t.Fatal("unexpected restore state", stored.Status, stored.ErrorCode, err)
			}
			registry, _, err := observer.backupRegistry(ctx)
			if err != nil || registry.Success[req.DestinationID].JobID != source.ID {
				t.Fatal("lost source success", err)
			}
			if replacement != nil {
				if registry.Active == nil || registry.Active.Token != replacement.Lease.Token {
					t.Fatal("shutdown disturbed replacement worker")
				}
			} else if registry.Active != nil {
				t.Fatal("buffered restore still occupies the queue")
			}
		})
	}
}

func TestBackupRestoreRemapsPersistedMaildirRoot(t *testing.T) {
	source := newTestApp(t)
	stopTestWorkers(source)
	ctx := t.Context()
	oldRoot := t.TempDir()
	source.updateConfig(func(cfg *Config) { cfg.MaildirRoot = oldRoot })
	if err := source.saveSystemSettings(ctx, *source.config()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := source.backfillSQLiteMessagesToMaildir(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot, err := PrepareOnlineBackup(ctx, *source.config(), privateBackupTestDir(t), DefaultOnlineBackupOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	limits := backup.DefaultLimits()
	if _, err := backup.WriteOnline(ctx, snapshot.Path, &archive, identity.Recipient().String(), limits); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(archive.Bytes())
	stage := filepath.Join(privateBackupTestDir(t), "stage")
	if _, err := backup.Restore(ctx, &archive, stage, identity.String(), hex.EncodeToString(digest[:]), limits); err != nil {
		t.Fatal(err)
	}
	receipt, err := backup.StagedOnlineReportSHA256(ctx, stage)
	if err != nil {
		t.Fatal(err)
	}
	const mail = "/runtime/mail"
	prepared, err := install.Prepare(ctx, stage, privateBackupTestDir(t), "/runtime/data", mail, limits, receipt)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	// Load persisted settings exactly as startup does, without starting any
	// worker against the old or the staged tree.
	for _, tc := range []struct{ name, root, want string }{
		{"installed", prepared.Path, mail}, {"archive", filepath.Join(stage, "snapshot"), oldRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := *source.config()
			cfg.MaildirRoot = mail
			cfg.DBPath = filepath.Join(tc.root, "data", "blue-mail.db")
			app := newAppWithConfigOnly(cfg)
			db, err := sql.Open("sqlite", cfg.DBPath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			app.db = db
			if err := app.loadPersistedSystemSettings(ctx); err != nil {
				t.Fatal(err)
			}
			if app.config().MaildirRoot != tc.want {
				t.Fatal("persisted settings redirected mail delivery away from the expected root")
			}
		})
	}
}
