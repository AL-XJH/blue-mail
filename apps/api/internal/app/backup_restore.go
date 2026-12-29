package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"blue-mail-api/internal/backup"
	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/install"
	"blue-mail-api/internal/backup/storage"
	"filippo.io/age"
)

var errBackupRestoreBusy = errors.New("backup_restore_busy")
var errBackupRestoreSource = errors.New("backup_restore_source_unavailable")
var errBackupRestoreConfiguration = errors.New("backup_restore_configuration_unavailable")
var errBackupRestoreFinished = errors.New("backup_restore_finished")

// 恢复工作区（/backups/restore）条目过多与「备份地点/配置大小」是两回事，独立错误码避免误导向。
var errBackupRestoreWorkspaceLimit = errors.New("backup_restore_workspace_limit")

// The recovery identity is transferred directly to THIS instance's existing
// bounded worker, never serialized in a job, environment, report or log.
type backupRestoreExecution struct {
	Lease          backupLease
	Identity       []byte
	EncryptionMode string
	Secret         []byte
}

func (execution backupRestoreExecution) clearSecrets() {
	clear(execution.Identity)
	clear(execution.Secret)
}

// Serialize handoff with Close. A request can finish admission after shutdown
// starts, or outlive its lease while another execution fills the only slot.
func (a *App) offerBackupRestore(execution backupRestoreExecution) bool {
	a.backupRestoreMu.Lock()
	defer a.backupRestoreMu.Unlock()
	if !a.backupRestoreClosed {
		select {
		case a.backupRestoreRequests <- execution:
			return true
		default:
		}
	}
	execution.clearSecrets()
	return false
}

// Admission already owns a database lease before the local handoff. Once
// offers have stopped, either the worker or this drain owns each execution.
func (a *App) drainBackupRestores() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		select {
		case execution, ok := <-a.backupRestoreRequests:
			if !ok {
				return
			}
			execution.clearSecrets()
			if execution.Lease.ID == "" {
				continue
			}
			if err := a.finishBackupUpload(ctx, execution.Lease, nil, "server_shutdown"); err != nil && !errors.Is(err, errBackupConflict) {
				a.log.Warn("failed to finalize buffered restore during shutdown", "job", execution.Lease.ID, "error", err)
			}
		default:
			return
		}
	}
}

type backupRestoreRequest struct {
	SourceJobID          string `json:"sourceJobId"`
	DestinationID        string `json:"destinationId"`
	ExpectedSHA256       string `json:"expectedSHA256"`
	DestinationsRevision string `json:"destinationsRevision"`
	RequestID            string `json:"requestId"`
	Identity             string `json:"identity"`
	EncryptionMode       string `json:"encryptionMode,omitempty"`
	BackupPassword       string `json:"backupPassword,omitempty"`
	Password             string `json:"password"`
	TwoFactorCode        string `json:"twoFactorCode"`
	Confirm              bool   `json:"confirm"`
	DiscoveryEntryID     string `json:"discoveryEntryId,omitempty"`
}

func (a *App) backupRestoreRoot() (string, error) {
	if _, err := a.backupMasterKey(); err != nil || a.backupRestoreRequests == nil {
		return "", errBackupRestoreConfiguration
	}
	root, err := resolvedBackupDirectory(a.config().BackupRestoreDir)
	if err != nil {
		return "", errBackupRestoreConfiguration
	}
	info, err := os.Stat(root)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", errBackupRestoreConfiguration
	}
	// Recovery data must neither become a live source nor be recursively captured
	// into a subsequent backup. Reject overlap in BOTH directions.
	for _, name := range []string{a.config().DataDir, a.config().MaildirRoot, a.config().BackupArtifactDir, a.config().BackupWorkspace, filepath.Dir(a.config().DBPath)} {
		if strings.TrimSpace(name) == "" || name == "." && a.config().DBPath == "" {
			continue
		}
		other, err := backupRestoreConfiguredPath(name)
		if err != nil || backupPathWithin(root, other) || backupPathWithin(other, root) {
			return "", errBackupRestoreConfiguration
		}
	}
	return root, nil
}

// A disaster may have removed a local catalog or old Maildir. Still prevent
// overlap with their configured future locations without requiring them to
// exist before a cloud recovery can start. Existing ancestor symlinks resolve.
func backupRestoreConfiguredPath(name string) (string, error) {
	abs, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	base := abs
	for {
		info, err := os.Stat(base)
		if err == nil {
			if !info.IsDir() {
				return "", errBackupRestoreConfiguration
			}
			resolved, err := filepath.EvalSymlinks(base)
			if err != nil {
				return "", err
			}
			relative, err := filepath.Rel(base, abs)
			if err != nil {
				return "", err
			}
			return filepath.Join(resolved, relative), nil
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(base) == base {
			return "", errBackupRestoreConfiguration
		}
		if _, err := os.Lstat(base); err == nil || !errors.Is(err, os.ErrNotExist) {
			// In particular, do not treat a dangling symlink/junction as an
			// absent ordinary component whose future location is known.
			return "", errBackupRestoreConfiguration
		}
		base = filepath.Dir(base)
	}
}

func (a *App) handleCreateBackupRestore(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req backupRestoreRequest
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	var job backupJob
	var plan *backupRestorePlan
	var prepErr error
	prepare := func() { job, plan, prepErr = a.prepareBackupRestore(r.Context(), currentUser(r).ID, req) }
	save := func(tx *sql.Tx) bool {
		if prepErr != nil {
			a.backupError(w, prepErr)
			return false
		}
		if plan != nil {
			if err := a.saveBackupRestoreTx(r.Context(), tx, job, plan); err != nil {
				a.backupError(w, err)
				return false
			}
		}
		return true
	}
	if !a.writeWithBackupReauth(w, r, req.Password, req.TwoFactorCode, prepare, save) {
		return
	}
	execution := plan.execution(req)
	req = backupRestoreRequest{}
	if execution != nil && !a.offerBackupRestore(*execution) {
		// The lease may already be gone. Never overwrite a newer worker's result.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.finishBackupUpload(ctx, execution.Lease, nil, "restore_interrupted"); err != nil && !errors.Is(err, errBackupConflict) {
			a.log.Warn("failed to finalize unqueued restore", "job", job.ID)
		}
		a.backupError(w, errBackupExecution)
		return
	}
	respondJSON(w, http.StatusAccepted, backupJobResponse(job))
}

func (a *App) writeWithBackupReauth(w http.ResponseWriter, r *http.Request, password, code string, prepare func(), write func(*sql.Tx) bool) bool {
	user := currentUser(r)
	if retry, err := a.checkLoginRateLimit(r.Context(), user.Email, r.RemoteAddr); err != nil {
		a.backupError(w, err)
		return false
	} else if retry > 0 {
		respondLoginRateLimited(w, retry)
		return false
	}
	return a.runSessionReauth(w, r, user, password, code, sessionReauthAction{
		prepare: prepare, authorize: requireSuperAdminTx(w), write: write,
		rejectCredentials: func() { respondError(w, http.StatusForbidden, "backup_restore_reauthentication_failed") },
	})
}

// Preparation can read encrypted history and inspect the filesystem. Keep it
// outside the write transaction and compare the inputs again before admission.
func (a *App) prepareBackupRestore(ctx context.Context, actor string, req backupRestoreRequest) (backupJob, *backupRestorePlan, error) {
	var empty backupJob
	selection := backupRestoreSelection{
		SourceJobID: req.SourceJobID, DestinationID: req.DestinationID, ExpectedSHA256: req.ExpectedSHA256,
		DestinationsRevision: req.DestinationsRevision, DiscoveryEntryID: req.DiscoveryEntryID,
	}
	if !req.Confirm || !backupRequestPattern.MatchString(req.RequestID) || !selection.valid() || len(req.Identity) > 256 || len(req.BackupPassword) > 1024 {
		return empty, nil, errBackupInvalid
	}
	mode := req.EncryptionMode
	if mode == "" {
		mode = "key"
	}
	publicRecipient := ""
	secretBinding := ""
	if mode == "password" {
		if req.Identity != "" || !utf8.ValidString(req.BackupPassword) || req.BackupPassword == "" {
			return empty, nil, errBackupInvalid
		}
		if _, err := age.NewScryptIdentity(req.BackupPassword); err != nil {
			return empty, nil, errBackupInvalid
		}
		master, err := a.backupMasterKey()
		if err != nil {
			return empty, nil, err
		}
		mac := hmac.New(sha256.New, master)
		mac.Write([]byte("backup/restore/password-binding/v1\x00"))
		mac.Write([]byte(req.BackupPassword))
		clear(master)
		secretBinding = "password:" + hex.EncodeToString(mac.Sum(nil))
	} else if mode == "key" {
		if req.BackupPassword != "" {
			return empty, nil, errBackupInvalid
		}
		identity, err := age.ParseX25519Identity(strings.TrimSpace(req.Identity))
		if err != nil {
			return empty, nil, errBackupInvalid
		}
		publicRecipient = identity.Recipient().String()
		secretBinding = publicRecipient
	} else {
		return empty, nil, errBackupInvalid
	}
	root, err := a.backupRestoreRoot()
	if err != nil {
		return empty, nil, err
	}
	digest := sha256.Sum256([]byte("restore\x00" + actor + "\x00" + req.RequestID))
	id := "bkj_" + hex.EncodeToString(digest[:16])
	fingerprintInput := req.SourceJobID + "\x00" + req.DestinationID + "\x00" + strings.ToLower(req.ExpectedSHA256) + "\x00" + secretBinding
	if req.DiscoveryEntryID != "" {
		fingerprintInput += "\x00discover\x00" + req.DiscoveryEntryID
	}
	fingerprint := sha256.Sum256([]byte(fingerprintInput))
	requestFingerprint := hex.EncodeToString(fingerprint[:])
	if existing, _, err := a.backupReadJob(ctx, id); err == nil {
		if existing.Kind != "restore" || existing.RequestFingerprint != requestFingerprint {
			return empty, nil, errBackupConflict
		}
		// 同一个 requestId 只在「上一次结果不确定」时重放。已经落终态还复用，
		// 会让前端的「重试恢复」看起来成功、实际根本没有新任务。
		switch existing.Status {
		case "failed", "succeeded", "cancelled":
			return empty, nil, errBackupRestoreFinished
		}
		return existing, nil, nil // Never replay a private-key operation after restart.
	} else if !errors.Is(err, errBackupMissing) {
		return empty, nil, err
	}
	plan, err := a.checkBackupRestore(ctx, root, selection)
	if err != nil {
		return empty, nil, err
	}
	source := plan.source
	if source.Kind != "discover" && source.Recipient != "" {
		if mode == "key" && source.Recipient != publicRecipient || mode == "password" && !passwordDescriptor(source.Recipient) {
			return empty, nil, errBackupRestoreSource
		}
	}
	now := a.now().UTC()
	lease := backupLease{ID: id, Token: newID("bkl"), Until: now.Add(backupLeaseTTL)}
	jobRecipient := publicRecipient
	if mode == "password" {
		jobRecipient = "password"
	}
	job := backupJob{Version: 1, Kind: "restore", ID: id, Phase: "downloading", Status: "running", Artifact: plan.artifact, Recipient: jobRecipient, Summary: source.Summary, CreatedAt: now, StartedAt: &now, Targets: []backupTarget{plan.target}, Results: []storage.Result{}, WorkerToken: lease.Token, RequestFingerprint: requestFingerprint,
		Restore: &backupRestoreState{SourceJobID: source.ID, DestinationID: plan.target.ID, ObjectKey: plan.object, Root: root, DiscoveryEntryID: req.DiscoveryEntryID, SourceDestinationID: plan.sourceDestinationID, SourceFolderID: plan.sourceFolderID}}
	plan.registry.Active = &lease
	return job, plan, nil
}

func (a *App) saveBackupRestoreTx(ctx context.Context, tx *sql.Tx, job backupJob, plan *backupRestorePlan) error {
	source := plan.source
	// A concurrent retention intent or destination edit must invalidate admission.
	for _, guard := range []struct {
		key, raw string
		value    any
	}{{backupRegistryKey, plan.registryRaw, plan.registry}, {backupJobPrefix + source.ID, plan.sourceRaw, source}, {backupJobPrefix + job.ID, "", job}} {
		if err := a.backupCAS(ctx, tx, guard.key, guard.raw, guard.value); err != nil {
			return err
		}
	}
	// 目的地配置只做事务内比对，不重写：重封装会换 nonce，内容没变 revision 也会变，
	// 另一个标签页拿着同一份内容提交就会被误判成冲突。
	if err := a.backupCASCompare(ctx, tx, backupDestinationSetting, plan.vaultRaw); err != nil {
		return err
	}
	if err := plan.drive.checkTx(ctx, a, tx); err != nil {
		return err
	}
	if discoveryGuard := plan.discoveryGuard; discoveryGuard != nil {
		if err := a.backupCAS(ctx, tx, discoveryGuard.key, discoveryGuard.raw, discoveryGuard.value); err != nil {
			return err
		}
	}
	// Reauthentication and the CAS writes may have waited for locks. Let the
	// caller roll back the whole transaction, including any consumed TOTP.
	if !plan.registry.Active.Until.After(a.now()) {
		return errBackupConflict
	}
	return nil
}

// Materialize secret bytes only after commit. A replay has no plan to dispatch.
func (plan *backupRestorePlan) execution(req backupRestoreRequest) *backupRestoreExecution {
	if plan == nil {
		return nil
	}
	execution := &backupRestoreExecution{Lease: *plan.registry.Active, EncryptionMode: "key"}
	if req.EncryptionMode == "password" {
		execution.EncryptionMode = "password"
		execution.Secret = []byte(req.BackupPassword)
	} else {
		execution.Identity = []byte(strings.TrimSpace(req.Identity))
	}
	return execution
}

const backupRestoreWorkspaceLimit = 8

// Keep this request separate: preflight neither accepts nor needs credentials.
type backupRestoreSelection struct {
	SourceJobID          string `json:"sourceJobId"`
	DestinationID        string `json:"destinationId"`
	ExpectedSHA256       string `json:"expectedSHA256"`
	DestinationsRevision string `json:"destinationsRevision"`
	DiscoveryEntryID     string `json:"discoveryEntryId,omitempty"`
}

func (s backupRestoreSelection) valid() bool {
	digest, err := hex.DecodeString(s.ExpectedSHA256)
	return err == nil && len(digest) == sha256.Size && backupJobIDPattern.MatchString(s.SourceJobID) && s.DestinationID != "" && s.DestinationsRevision != ""
}

// The snapshots below are only used for transactional comparisons by admission.
// Preflight must never serialize this structure or reserve the worker lease.
type backupRestorePlan struct {
	drive                                       backupDriveGuard
	registry                                    backupRegistry
	source                                      backupJob
	target                                      backupTarget
	artifact                                    catalog.Entry
	registryRaw, sourceRaw, vaultRaw            string
	object, sourceDestinationID, sourceFolderID string
	discoveryGuard                              *backupDiscoveryPageGuard
	workspaceSlots                              int
}

func (a *App) checkBackupRestore(ctx context.Context, root string, req backupRestoreSelection) (*backupRestorePlan, error) {
	registry, registryRaw, err := a.backupRegistry(ctx)
	if err != nil {
		return nil, err
	}
	if registry.Active != nil || len(registry.Pending) > 0 || len(a.backupRestoreRequests) > 0 {
		return nil, errBackupRestoreBusy
	}
	source, sourceRaw, err := a.backupReadJob(ctx, req.SourceJobID)
	if err != nil {
		return nil, err
	}
	if source.Kind == "restore" || source.Status != "succeeded" && source.Status != "partial" || source.Pruned[req.DestinationID].State != "" {
		return nil, errBackupRestoreSource
	}
	var target *backupTarget
	for _, t := range source.Targets {
		if t.ID == req.DestinationID {
			copy := t
			target = &copy
		}
	}
	object := ""
	artifact := source.Artifact
	sourceDestinationID, sourceFolderID := "", ""
	var discoveryGuard *backupDiscoveryPageGuard
	if source.Kind == "discover" {
		entry, page, err := a.readBackupDiscoveryEntry(ctx, source, req.DiscoveryEntryID)
		if err != nil {
			return nil, err
		}
		if entry.Bytes > backupMaxBytes {
			return nil, errBackupLimit
		}
		if entry.Bytes < 1 || !strings.EqualFold(entry.SHA256, req.ExpectedSHA256) {
			return nil, errBackupRestoreSource
		}
		artifactDigest := sha256.Sum256([]byte("discovered-artifact\x00" + source.ID + "\x00" + req.DiscoveryEntryID))
		artifact = catalog.Entry{Version: 1, ID: "bac_" + hex.EncodeToString(artifactDigest[:16]), SHA256: entry.SHA256, Bytes: entry.Bytes, PublishedAt: entry.CompletedAt}
		object, sourceDestinationID = entry.ObjectKey, entry.DestinationID
		sourceFolderID = source.Discovery.SourceFolderID
		discoveryGuard = &page
	} else {
		if req.DiscoveryEntryID != "" || !strings.EqualFold(source.Artifact.SHA256, req.ExpectedSHA256) || source.Artifact.Bytes < 1 || source.Artifact.Bytes > backupMaxBytes {
			return nil, errBackupRestoreSource
		}
		for _, result := range source.Results {
			if result.DestinationID == req.DestinationID && result.State == "succeeded" && result.CompletedAt != nil {
				object = result.ObjectKey
			}
		}
	}
	if target == nil || object == "" {
		return nil, errBackupRestoreSource
	}
	vault, vaultRaw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return nil, err
	}
	if req.DestinationsRevision != backupRevision(vaultRaw) {
		return nil, errBackupConflict
	}
	var drive backupDriveGuard
	valid := false
	for _, record := range vault.Items {
		if record.Config.ID == target.ID && !record.Config.Disabled && backupTargetFingerprint(record) == target.Fingerprint {
			valid = drive.accepts(ctx, a, record)
		}
	}
	if !valid {
		return nil, errBackupRestoreSource
	}
	slots, err := backupRestoreWorkspaceSlots(root)
	if err != nil {
		return nil, err
	}
	if slots <= 0 {
		return nil, errBackupRestoreWorkspaceLimit
	}
	return &backupRestorePlan{
		drive: drive, registry: registry, registryRaw: registryRaw, source: source, sourceRaw: sourceRaw, vaultRaw: vaultRaw,
		target: *target, artifact: artifact, object: object, sourceDestinationID: sourceDestinationID, sourceFolderID: sourceFolderID,
		discoveryGuard: discoveryGuard, workspaceSlots: slots,
	}, nil
}

// Count one extra entry so dispatch can distinguish the last available
// slot from an overfull directory after creating its own private workspace.
func backupRestoreWorkspaceSlots(root string) (int, error) {
	directory, err := os.Open(root)
	if err != nil {
		return 0, errBackupExecution
	}
	defer directory.Close()
	entries, err := directory.ReadDir(backupRestoreWorkspaceLimit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, errBackupExecution
	}
	return backupRestoreWorkspaceLimit - len(entries), nil
}

func (a *App) handleBackupRestorePreflight(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req backupRestoreSelection
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	if !req.valid() {
		a.backupError(w, errBackupInvalid)
		return
	}
	root, err := a.backupRestoreRoot()
	if err != nil {
		a.backupError(w, err)
		return
	}
	plan, err := a.checkBackupRestore(r.Context(), root, req)
	if err != nil {
		a.backupError(w, err)
		return
	}
	mode := "unknown"
	if plan.source.Kind != "discover" && plan.source.Recipient != "" {
		if passwordDescriptor(plan.source.Recipient) {
			mode = "password"
		} else {
			mode = "key"
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"sourceKind": backupJobKind(plan.source), "bytes": plan.artifact.Bytes, "encryptionMode": mode,
		"workspaceSlots": plan.workspaceSlots, "workspaceLimit": backupRestoreWorkspaceLimit, "remoteVerified": false,
	})
}

func (a *App) runBackupRestore(parent context.Context, execution backupRestoreExecution) {
	defer execution.clearSecrets()
	lease := execution.Lease
	ctx, reason, stopHeartbeat := a.startBackupHeartbeat(parent, lease)
	defer stopHeartbeat()
	code := a.executeBackupRestore(ctx, execution)
	stopHeartbeat()
	// Successful publication already committed the final result and released
	// the lease. A late heartbeat or shutdown cannot undo it.
	if code == "" {
		return
	}
	select {
	case why := <-reason:
		code = why
	default:
	}
	if parent.Err() != nil {
		code = "server_shutdown"
	}
	finishCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := a.finishBackupUpload(finishCtx, lease, nil, code); err != nil && !errors.Is(err, errBackupConflict) {
		a.log.Warn("backup restore result persistence failed")
	}
}

// Publish readiness, the verified receipt and lease release in one transaction.
// Only a failed Commit leaves publication uncertain. Keep the workspace in
// that case because a maintenance reader may already have seen success.
func (a *App) publishBackupRestore(ctx context.Context, lease backupLease, directory string, manifest backup.Manifest, reportSHA256 string) (retain bool, err error) {
	for range 5 {
		state, err := a.activeBackupJob(ctx, lease, false)
		if err != nil {
			return false, err
		}
		job, registry := state.job, state.registry
		if job.Kind != "restore" || job.Phase != "decrypting" || job.Restore.Directory != directory {
			return false, errBackupConflict
		}
		now := a.now().UTC()
		job.Restore.Manifest, job.Restore.Ready, job.Restore.ReportSHA256 = &manifest, true, reportSHA256
		job.Results = []storage.Result{{DestinationID: job.Restore.DestinationID, State: "succeeded", CompletedAt: &now}}
		job.Status, job.Phase, job.CompletedAt, job.WorkerToken = "succeeded", "completed", &now, ""
		until := registry.Active.Until
		registry.Active = nil
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return false, err
		}
		err = a.backupCAS(ctx, tx, backupRegistryKey, state.rows[backupRegistryKey], registry)
		if err == nil {
			key := backupJobPrefix + job.ID
			err = a.backupCAS(ctx, tx, key, state.rows[key], job)
		}
		if err == nil && !until.After(a.now()) {
			err = errBackupConflict
		}
		if err == nil {
			return true, tx.Commit()
		}
		tx.Rollback()
		if !errors.Is(err, errBackupConflict) {
			return false, err
		}
	}
	return false, errBackupConflict
}

func (a *App) pruneBackupRestoreWorkspaces(ctx context.Context, root, current string, keep int) {
	if root == "" || current == "" || keep < 1 {
		return
	}
	parent, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer parent.Close()
	dir, err := parent.Open(".")
	if err != nil {
		return
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return
	}
	// An installer may be consuming a READY tree. Exclude it up front, then
	// recheck before counting and deleting in case it became ready during SQL.
	readyOrUnknown := func(name string) bool {
		_, err := parent.Lstat(filepath.Join(name, "recovered", "READY"))
		return !errors.Is(err, os.ErrNotExist)
	}
	candidates := make(map[string]string)
	ids := make(map[string]bool)
	var keys []string
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		name := entry.Name()
		id, _, _ := strings.Cut(name, "-")
		if !entry.IsDir() || name == current || !backupJobIDPattern.MatchString(id) || readyOrUnknown(name) {
			continue
		}
		candidates[name] = id
		if !ids[id] {
			ids[id] = true
			keys = append(keys, backupJobPrefix+id)
		}
	}
	// Each authenticated job owns at most one directory. The current workspace
	// occupies one slot, so no database read is needed below this bound.
	if len(keys) < keep {
		return
	}
	var items []os.FileInfo
	for len(keys) > 0 {
		n := min(len(keys), backupJobScanSize)
		rows, err := a.readSettingValues(ctx, keys[:n])
		if err != nil {
			return
		}
		for _, key := range keys[:n] {
			raw, ok := rows[key]
			if !ok {
				continue
			}
			id := strings.TrimPrefix(key, backupJobPrefix)
			job, _, err := a.openBackupJob(id, raw)
			if err != nil || job.Kind != "restore" || !backupJobTerminal(job.Status) || job.Status == "succeeded" || job.Restore.Ready || job.Restore.Root != root {
				continue
			}
			name := job.Restore.Directory
			if candidates[name] != id || readyOrUnknown(name) {
				continue
			}
			if info, err := parent.Lstat(name); err == nil && info.IsDir() {
				items = append(items, info)
			}
		}
		keys = keys[n:]
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ModTime().After(items[j].ModTime()) })
	for _, item := range items[min(keep-1, len(items)):] {
		if ctx.Err() != nil {
			return
		}
		name := item.Name()
		if info, err := parent.Lstat(name); err != nil || !os.SameFile(item, info) {
			continue
		}
		if readyOrUnknown(name) {
			continue
		}
		if err := parent.RemoveAll(name); err != nil {
			a.log.Warn("failed to prune stale restore workspace")
		}
	}
}

func (a *App) executeBackupRestore(ctx context.Context, execution backupRestoreExecution) (code string) {
	state, err := a.activeBackupJob(ctx, execution.Lease, false)
	job := state.job
	if err != nil || job.Kind != "restore" || job.Restore == nil {
		return "restore_interrupted"
	}
	root, err := a.backupRestoreRoot()
	if err != nil || root != job.Restore.Root {
		return "restore_configuration_changed"
	}
	parent, err := os.OpenRoot(root)
	if err != nil {
		return "restore_workspace_unavailable"
	}
	defer parent.Close()
	path, err := os.MkdirTemp(root, job.ID+"-")
	if err != nil {
		return "restore_workspace_unavailable"
	}
	name := filepath.Base(path)
	created, err := os.Stat(path)
	if err != nil {
		// 此时 cleanup defer 还没注册，必须在这里显式清掉刚创建的工作区，
		// 否则残留的 bkj_* 目录会占满准入名额。
		if removeErr := parent.RemoveAll(name); removeErr != nil {
			a.log.Warn("backup restore workspace cleanup failed", "job", job.ID, "errorCode", "restore_workspace_unavailable")
		}
		return "restore_workspace_unavailable"
	}
	// A panic leaves the named result at its zero value. Keep the workspace
	// only once publication has reached Commit.
	retain := false
	defer func() {
		if retain {
			return
		}
		current, err := parent.Lstat(name)
		if err != nil || !os.SameFile(created, current) {
			a.log.Warn("backup restore workspace cleanup skipped", "job", job.ID, "errorCode", code)
			return
		}
		if err := parent.RemoveAll(name); err != nil {
			// 清理失败也不再覆盖原始失败码；明文工作区未删干净需要运维核查，
			// 但下载/校验失败等根因对用户和审计更有价值。
			a.log.Warn("backup restore workspace cleanup failed", "job", job.ID, "errorCode", code)
		}
	}()
	// Admission does not reserve disk space. Other retained data may have
	// appeared during reauthentication or while the worker was queued.
	slots, err := backupRestoreWorkspaceSlots(root)
	if err != nil {
		return "restore_workspace_unavailable"
	}
	if slots < 0 {
		return errBackupRestoreWorkspaceLimit.Error()
	}
	if err := a.mutateBackupRetention(ctx, execution.Lease, job.ID, func(job *backupJob) error { job.Restore.Directory = name; return nil }); err != nil {
		return "restore_interrupted"
	}
	vault, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return "credentials_unavailable"
	}
	var record *backupDestinationRecord
	for _, item := range vault.Items {
		if item.Config.ID == job.Targets[0].ID && !item.Config.Disabled && backupTargetFingerprint(item) == job.Targets[0].Fingerprint {
			copy := item
			record = &copy
		}
	}
	if record == nil {
		return "destination_changed"
	}
	c := record.Credentials
	credentials := storage.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Username: c.Username, Password: c.Password}
	if record.Config.Type == "drive" {
		credentials.DriveAccessToken, err = a.backupDriveToken(ctx, record.Config.ID, job.Targets[0].Fingerprint)
		if err != nil {
			if errors.Is(err, errBackupDriveOAuth) {
				return "reauthorization_required"
			}
			return "credentials_unavailable"
		}
	}
	download := a.backupDownloadFile
	if download == nil {
		download = storage.Download
	}
	output := filepath.Join(path, "ciphertext.age")
	opts := storage.DefaultOptions()
	opts.MaxBytes = job.Artifact.Bytes
	opts.ExpectedDownloadBytes = job.Artifact.Bytes
	config := record.Config
	if job.Restore.SourceDestinationID != "" {
		config.ID = job.Restore.SourceDestinationID
	}
	if job.Restore.SourceFolderID != "" {
		if config.Type != "drive" || config.Drive == nil {
			return "restore_configuration_changed"
		}
		copy := *config.Drive
		copy.FolderID = job.Restore.SourceFolderID
		config.Drive = &copy
	}
	// Credential refresh can outlive cancellation or the worker lease. Verify
	// the current grant against the selected destination, even when the object
	// belongs to a historical Drive folder discovered on another instance.
	current, err := a.activeBackupJob(ctx, execution.Lease, false, backupDestinationSetting, backupDriveClientSetting)
	if err != nil || current.job.Kind != "restore" || a.checkBackupTransferTarget(ctx, current, job.Targets[0]) != nil {
		return "restore_interrupted"
	}
	receipt, err := download(ctx, config, job.Restore.ObjectKey, job.Artifact.SHA256, output, opts, credentials)
	if err != nil || receipt.Bytes != job.Artifact.Bytes || !strings.EqualFold(receipt.SHA256, job.Artifact.SHA256) {
		return "restore_download_failed"
	}
	if err := a.mutateBackupRetention(ctx, execution.Lease, job.ID, func(job *backupJob) error { job.Phase = "decrypting"; return nil }); err != nil {
		return "restore_interrupted"
	}
	file, err := os.Open(output)
	if err != nil {
		return "restore_download_failed"
	}
	var manifest backup.Manifest
	var restoreErr error
	if execution.EncryptionMode == "password" {
		manifest, restoreErr = backup.RestorePassword(ctx, file, filepath.Join(path, "recovered"), string(execution.Secret), job.Artifact.SHA256, backup.Limits{MaxBytes: backupMaxBytes, MaxEntries: 100000})
	} else {
		manifest, restoreErr = backup.Restore(ctx, file, filepath.Join(path, "recovered"), string(execution.Identity), job.Artifact.SHA256, backup.Limits{MaxBytes: backupMaxBytes, MaxEntries: 100000})
	}
	closeErr := file.Close()
	if restoreErr != nil || closeErr != nil {
		return "restore_verification_failed"
	}
	reportSHA256 := ""
	if manifest.Scope == "online-data" {
		reportSHA256, err = backup.StagedOnlineReportSHA256(ctx, filepath.Join(path, "recovered"))
		if err != nil {
			return "restore_verification_failed"
		}
		validation := filepath.Join(path, "validation")
		if err := os.Mkdir(validation, 0o700); err != nil {
			return "restore_workspace_unavailable"
		}
		// Reuse installer validation for every referenced payload and digest,
		// schema, path, DKIM and runtime-state compatibility. This disposable copy
		// uses inert validation roots; recovered remains untouched for install.
		prepared, err := install.Prepare(ctx, filepath.Join(path, "recovered"), validation, "/validation-data", "/validation-mail", backup.Limits{MaxBytes: backupMaxBytes, MaxEntries: 100000}, reportSHA256)
		if err != nil {
			return "restore_verification_failed"
		}
		if err := prepared.Close(); err != nil {
			return "restore_cleanup_failed"
		}
		if err := os.Remove(validation); err != nil {
			return "restore_cleanup_failed"
		}
	} else if manifest.Scope == "online-native-data" {
		reportSHA256, err = backup.StagedOnlineReportSHA256(ctx, filepath.Join(path, "recovered"), manifest.Driver)
		if err != nil {
			return "restore_verification_failed"
		}
		if _, err := install.VerifyNativeStaged(ctx, filepath.Join(path, "recovered"), manifest.Driver, reportSHA256, backup.Limits{MaxBytes: backupMaxBytes, MaxEntries: 100000}); err != nil {
			return "restore_verification_failed"
		}
	}
	if err := os.Remove(output); err != nil {
		// 密文残留无害，且已在上一阶段完成校验；共享冲突或杀软占用不能让
		// 这次成功恢复变成失败，也不能触发 defer 删除已验证工作区。
		a.log.Warn("backup restore ciphertext cleanup failed", "job", job.ID)
	}
	retain, err = a.publishBackupRestore(ctx, execution.Lease, name, manifest, reportSHA256)
	if err != nil {
		if retain {
			a.log.Warn("backup restore commit outcome uncertain", "job", job.ID)
		}
		return "restore_interrupted"
	}
	pruneCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	a.pruneBackupRestoreWorkspaces(pruneCtx, root, name, 3)
	return ""
}
