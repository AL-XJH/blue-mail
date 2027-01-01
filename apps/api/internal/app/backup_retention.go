package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/storage"
	"github.com/go-chi/chi/v5"
)

type backupRetentionResult struct {
	DestinationID string `json:"destinationId"`
	Deleted       int    `json:"deleted"`
	ErrorCode     string `json:"errorCode,omitempty"`
}

// A pending delete has an uncertain remote outcome after a crash. It is never
// counted toward the protected minimum, nor presented as a known recoverable copy.
type backupPruned struct {
	State string    `json:"state"`
	At    time.Time `json:"at"`
	JobID string    `json:"jobId"`
}

// A manual delete covers the whole job. Retention may reconcile an uncertain
// copy but must preserve that intent (canResumeBackupUpload relies on it).
// A stale retry must never turn a confirmed deletion back into pending.
func (job *backupJob) recordPrune(id string, next backupPruned) error {
	previous := job.Pruned[id]
	if backupPrunedTerminal(previous.State) {
		if next.State == "pending" {
			return errBackupConflict
		}
		return nil
	}
	if previous.JobID == job.ID {
		next.JobID = job.ID
	}
	if job.Pruned == nil {
		job.Pruned = map[string]backupPruned{}
	}
	job.Pruned[id] = next
	return nil
}

type backupRetentionRequest struct {
	Revision string `json:"revision"`
	KeepLast int    `json:"keepLast"`
	Confirm  bool   `json:"confirm"`
}

const maxBackupKeepLast = 100
const backupRetentionBatchSize = 16

func (a *App) saveBackupRetention(ctx context.Context, id string, req backupRetentionRequest) error {
	if req.KeepLast < 0 || req.KeepLast > maxBackupKeepLast || req.KeepLast > 0 && !req.Confirm {
		return errBackupInvalid
	}
	state, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return err
	}
	if req.Revision != backupRevision(raw) {
		return errBackupConflict
	}
	for i := range state.Items {
		if state.Items[i].Config.ID == id {
			state.Items[i].KeepLast = req.KeepLast
			return a.saveBackupDestinationState(ctx, raw, state)
		}
	}
	return errBackupMissing
}

func (a *App) handleSaveBackupRetention(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req backupRetentionRequest
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	if err := a.saveBackupRetention(r.Context(), chi.URLParam(r, "id"), req); err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// Both the active lease and changed job are CAS-guarded in one short transaction.
// Filesystem/network work is deliberately outside this transaction.
func (a *App) mutateBackupRetention(ctx context.Context, lease backupLease, id string, change func(*backupJob) error, protected ...backupRetentionCandidate) error {
	return a.writeBackupRetention(ctx, lease, id, protected, nil, false, change)
}

type backupRetentionPolicy struct {
	target backupTarget
	keep   int
}

var errRetentionPolicyChanged = errors.New("backup retention policy changed")

func (a *App) writeBackupRetention(ctx context.Context, lease backupLease, id string, protected []backupRetentionCandidate, policy *backupRetentionPolicy, allowCancellation bool, change func(*backupJob) error) error {
	for range 5 {
		state, job, err := a.readRetentionSnapshot(ctx, lease, id, protected, policy, allowCancellation)
		if err != nil {
			return err
		}
		registry, registryRaw := state.registry, state.rows[backupRegistryKey]
		// Cancellation changes the active row without rotating the registry.
		raw := state.rows[backupJobPrefix+id]
		if err := change(&job); err != nil {
			return err
		}
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		err = a.backupCAS(ctx, tx, backupRegistryKey, registryRaw, registry)
		if err == nil && (id != lease.ID || policy != nil) {
			// Manual deletion only locks the registry, so its ciphertext can
			// remain unchanged while a protected copy becomes unavailable.
			keys := []string{backupJobPrefix + lease.ID}
			for _, item := range protected {
				keys = append(keys, backupJobPrefix+item.JobID)
			}
			if policy != nil {
				keys = append(keys, backupDestinationSetting)
				if state.rows[backupDriveClientSetting] != "" {
					keys = append(keys, backupDriveClientSetting)
				}
			}
			var locked map[string]string
			locked, err = a.lockedSettingValues(ctx, tx, keys)
			if err == nil {
				for _, key := range keys {
					if locked[key] != state.rows[key] {
						err = errBackupConflict
						break
					}
				}
			}
		}
		if err == nil && !registry.Active.Until.After(a.now()) {
			err = errBackupConflict
		}
		if err == nil {
			err = a.backupCAS(ctx, tx, backupJobPrefix+id, raw, job)
		}
		err = a.endBackupLeaseWrite(tx, registry.Active.Until, err)
		if !errors.Is(err, errBackupConflict) {
			return err
		}
	}
	return errBackupConflict
}

type backupRetentionCandidate struct {
	RowDigest [sha256.Size]byte
	backupAttempt
	Object, SHA256     string
	RecoveryIndexState string
	Bytes              int64
	ArtifactID         string
	PublishedAt        time.Time
	CompletedAt        time.Time
	LastAttemptAt      time.Time
	Pending            bool
}

func backupRetentionEligible(job backupJob) bool {
	return job.Status == "succeeded" || job.Status == "partial"
}

// Stream authenticated history with a hard bound. If history is incomplete or
// corrupt, do not prune. No cloud listing is used to infer ownership.
func (a *App) backupRetentionCandidates(ctx context.Context, current backupJob, target backupTarget) ([]backupRetentionCandidate, error) {
	items := []backupRetentionCandidate{}
	seen := map[string]bool{}
	count := 0
	cursor := ""
	for more := true; more; {
		page, err := a.readSealedBackupJobs(ctx, cursor, backupJobScanSize)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		more = len(page) == backupJobScanSize
		cursor = page[len(page)-1].key
		for _, record := range page {
			count++
			if count > 10000 {
				return nil, errBackupLimit
			}
			key, raw := record.key, record.raw
			var job backupJob
			if err := a.backupOpen(key, raw, &job); err != nil {
				return nil, err
			}
			if key != backupJobPrefix+job.ID || !validBackupJob(job) {
				return nil, errBackupInvalid
			}
			if kind := backupJobKind(job); kind != "upload" && kind != "snapshot" {
				continue
			}
			if job.ID == current.ID || !backupRetentionEligible(job) {
				continue
			}
			bound := false
			for _, t := range job.Targets {
				if t.ID == target.ID && t.Fingerprint == target.Fingerprint {
					bound = true
				}
			}
			if !bound {
				continue
			}
			pruned := job.Pruned[target.ID]
			if backupPrunedTerminal(pruned.State) {
				continue
			}
			for _, r := range job.Results {
				if r.DestinationID != target.ID || r.State != "succeeded" || r.CompletedAt == nil || r.ObjectKey == "" {
					continue
				}
				if seen[r.ObjectKey] {
					return nil, errBackupInvalid // Ambiguous receipt; never guess ownership.
				}
				seen[r.ObjectKey] = true
				items = append(items, backupRetentionCandidate{
					RowDigest: sha256.Sum256([]byte(raw)), backupAttempt: job.attempt(), Object: r.ObjectKey, SHA256: job.Artifact.SHA256,
					ArtifactID: job.Artifact.ID, PublishedAt: job.Artifact.PublishedAt, Bytes: job.Artifact.Bytes,
					CompletedAt: *r.CompletedAt, LastAttemptAt: pruned.At, Pending: pruned.State != "",
					RecoveryIndexState: r.RecoveryIndexState,
				})
			}
		}
	}
	sort.Slice(items, func(i, j int) bool {
		x, y := &items[i], &items[j]
		if !x.PublishedAt.Equal(y.PublishedAt) {
			return x.PublishedAt.After(y.PublishedAt)
		}
		if !x.CompletedAt.Equal(y.CompletedAt) {
			return x.CompletedAt.After(y.CompletedAt)
		}
		return x.JobID > y.JobID
	})
	return items, nil
}

const backupHistoryRetention = 30 * 24 * time.Hour

func backupJobTerminal(status string) bool {
	switch status {
	case "succeeded", "partial", "failed", "cancelled", "interrupted":
		return true
	}
	return false
}

func backupPrunedTerminal(state string) bool {
	return state == "deleted" || state == "missing"
}

// pruneBackupHistory 删除超过保留期的终态备份任务及其发现分页和传输检查点。
//
// registry 里仍被引用的 ID（进行中、排队、幂等回执）一律保留；解密失败的行
// 无法判定时间，也保留给人工处理。删除时连带清掉该任务的发现分页和传输检查点，
// 否则 system_settings 会随着每次备份无界增长。
func (a *App) pruneBackupHistory(ctx context.Context, cutoff time.Time) {
	type staleBackupJob struct{ id, raw string }
	stale := []staleBackupJob{}
	cursor := ""
	for more := true; more; {
		page, err := a.readSealedBackupJobs(ctx, cursor, backupJobScanSize)
		if err != nil {
			a.log.Warn("skip backup history prune: cannot list jobs", "error", err)
			return
		}
		if len(page) == 0 {
			break
		}
		more = len(page) == backupJobScanSize
		cursor = page[len(page)-1].key
		for _, record := range page {
			key, raw := record.key, record.raw
			id := strings.TrimPrefix(key, backupJobPrefix)
			if !backupJobIDPattern.MatchString(id) {
				continue
			}
			var job backupJob
			if err := a.backupOpen(key, raw, &job); err != nil {
				continue
			}
			if job.ID != id || !validBackupJob(job) || job.Kind == "restore" || !backupJobTerminal(job.Status) {
				continue
			}
			at := job.CreatedAt
			if job.CompletedAt != nil {
				at = *job.CompletedAt
			}
			if at.IsZero() || at.After(cutoff) {
				continue
			}
			// 远端对象还在删（pending/unknown）的 job 不能删记录：这条 job 是唯一
			// 记得「哪些远端工件还留着」的地方，记录一没，那些对象就再也找不回来。
			prunePending := false
			for _, receipt := range job.Pruned {
				if !backupPrunedTerminal(receipt.State) {
					prunePending = true
					break
				}
			}
			if prunePending {
				continue
			}
			// 成功结果里的对象键和工件哈希是远端副本的唯一指针。只有每个成功
			// 结果都拿到了终态删除回执，任务行才能随历史一起清理。
			for _, result := range job.Results {
				if job.Kind != "discover" && result.State == "succeeded" && !backupPrunedTerminal(job.Pruned[result.DestinationID].State) {
					prunePending = true
					break
				}
			}
			if prunePending {
				continue
			}
			stale = append(stale, staleBackupJob{id: id, raw: raw})
		}
	}
	if len(stale) == 0 {
		return
	}
	// Read references after scanning. Restore admission also reseals the source
	// row, so a later admission invalidates the scanned ciphertext on DELETE.
	registry, _, err := a.backupRegistry(ctx)
	if err != nil {
		a.log.Warn("skip backup history prune: registry unavailable", "error", err)
		return
	}
	keep := map[string]bool{}
	if registry.Active != nil {
		keep[registry.Active.ID] = true
		active, _, err := a.backupReadJob(ctx, registry.Active.ID)
		if err != nil {
			a.log.Warn("skip backup history prune: active job unavailable", "error", err)
			return
		}
		if active.Restore != nil {
			keep[active.Restore.SourceJobID] = true
		}
	}
	for _, id := range registry.Pending {
		keep[id] = true
	}
	for _, success := range registry.Success {
		keep[success.JobID] = true
	}
	removed := 0
	for _, old := range stale {
		if keep[old.id] {
			continue
		}
		err := a.deleteBackupJobRows(ctx, old.id, old.raw)
		if errors.Is(err, errBackupConflict) {
			continue
		}
		if err != nil {
			a.log.Warn("failed to prune backup job", "job", old.id, "error", err)
			return
		}
		removed++
	}
	if removed > 0 {
		a.log.Info("pruned expired backup jobs", "count", removed)
	}
}

func (a *App) backupRetentionRecord(rows map[string]string, target backupTarget, keep int) (backupDestinationRecord, error) {
	policy, err := a.backupNetworkPolicy()
	if err != nil {
		return backupDestinationRecord{}, err
	}
	state, err := a.decodeBackupDestinationState(rows[backupDestinationSetting], policy)
	if err != nil {
		return backupDestinationRecord{}, err
	}
	for _, record := range state.Items {
		if record.Config.ID == target.ID && !record.Config.Disabled && record.KeepLast >= 1 && record.KeepLast <= maxBackupKeepLast && (keep == 0 || record.KeepLast == keep) && backupTargetFingerprint(record) == target.Fingerprint {
			// A Drive client rotation during remote readback invalidates even an
			// unchanged destination. Check the current binding at each delete guard.
			var drive backupDriveGuard
			if !drive.acceptsWith(a, record, func() (effectiveDriveClient, error) {
				return a.backupDriveClientWith(func(config *backupDriveClientSecret) (string, error) {
					raw := rows[backupDriveClientSetting]
					if raw == "" {
						return "", sql.ErrNoRows
					}
					return raw, a.backupOpen(backupDriveClientSetting, raw, config)
				})
			}) {
				return backupDestinationRecord{}, errBackupConflict
			}
			return record, nil
		}
	}
	return backupDestinationRecord{}, errBackupConflict
}

func (a *App) runBackupRetention(ctx context.Context, lease backupLease, job backupJob, results []storage.Result) []backupRetentionResult {
	// A resumed archive may predate newer snapshots completed in the meantime.
	// Complete its transfer, but let a normal NEW backup drive retention; do not
	// treat a late verification timestamp as permission to prune newer data.
	if job.ResumeCount > 0 {
		return nil
	}
	// Default-off policy: no history scan or network readback when not enabled.
	state, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return nil
	}
	enabled := map[string]bool{}
	for _, record := range state.Items {
		enabled[record.Config.ID] = record.KeepLast > 0
	}
	// Successful targets carried across an explicit resume were not newly
	// uploaded in this run; a failure elsewhere must not trigger their cleanup.
	for _, previous := range job.Results {
		if previous.State == "succeeded" {
			enabled[previous.DestinationID] = false
		}
	}
	work := false
	for _, r := range results {
		// A durable ciphertext with an unconfirmed discovery index must not
		// evict the last independently discoverable older backup. Persist ALL
		// ciphertext receipts below, including those whose index failed.
		if r.RecoveryIndexState != "" && r.RecoveryIndexState != "succeeded" {
			enabled[r.DestinationID] = false
		}
		work = work || r.State == "succeeded" && enabled[r.DestinationID]
	}
	if !work {
		return nil
	}
	// Save the new receipt BEFORE any old object can be touched. On restart the
	// existing lease recovery marks this job interrupted; no automatic delete replay.
	if err := a.mutateBackupRetention(ctx, lease, job.ID, func(current *backupJob) error {
		current.Results, current.Phase = results, "retaining"
		return nil
	}); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	summary := []backupRetentionResult{}
	for _, target := range job.Targets {
		for _, result := range results {
			if result.DestinationID != target.ID || result.State != "succeeded" || !enabled[target.ID] {
				continue
			}
			outcome := backupRetentionResult{DestinationID: target.ID}
			outcome.Deleted, outcome.ErrorCode = a.pruneBackupDestination(ctx, lease, job, target, result)
			summary = append(summary, outcome)
		}
	}
	// The caller persists this with the terminal upload result using a fresh
	// bounded context, including when readback/cleanup reached its deadline.
	return summary
}

// 取消和超时不是「配置变化」，单独上报，否则 10 分钟预算到期会被当成管理员
// 改了配置，真实原因被掩盖。
func backupRetentionContextCode(ctx context.Context) string {
	switch ctx.Err() {
	case context.Canceled:
		return "retention_cancelled"
	case context.DeadlineExceeded:
		return "retention_timeout"
	}
	return ""
}

func backupRetentionFailureCode(ctx context.Context, fallback string) string {
	if code := backupRetentionContextCode(ctx); code != "" {
		return code
	}
	return fallback
}

// 读回使用独立的有界上下文；外层任务仍存活时，也要按内部超时/取消分类。
func backupRetentionErrorCode(ctx context.Context, err error) string {
	if code := backupRetentionContextCode(ctx); code != "" {
		return code
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "retention_cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "retention_timeout"
	}
	return ""
}

func planBackupRetention(items []backupRetentionCandidate, keep int, artifact catalog.Entry, result storage.Result) (candidates, protected []backupRetentionCandidate) {
	if keep <= 0 || artifact.PublishedAt.IsZero() || result.CompletedAt == nil {
		return nil, nil
	}
	// Uploading an older archive again must not evict a newer snapshot. At
	// equal publication times only order successive copies of the same artifact.
	older := func(item backupRetentionCandidate) bool {
		if item.Object == result.ObjectKey || !item.CompletedAt.Before(*result.CompletedAt) || item.PublishedAt.IsZero() {
			return false
		}
		return item.PublishedAt.Before(artifact.PublishedAt) ||
			item.PublishedAt.Equal(artifact.PublishedAt) && item.ArtifactID == artifact.ID
	}
	// Prefer receipts with a confirmed discovery index. Legacy receipts with
	// no index state may fill the remaining slots for backward compatibility.
	indexedSlots := 0
	for _, item := range items {
		if indexedSlots == keep-1 {
			break
		}
		if older(item) && !item.Pending && item.RecoveryIndexState == "succeeded" {
			indexedSlots++
		}
	}
	legacySlots := keep - 1 - indexedSlots

	for _, item := range items {
		if !older(item) {
			continue
		}
		if !item.Pending {
			switch {
			case item.RecoveryIndexState == "succeeded" && indexedSlots > 0:
				indexedSlots--
				protected = append(protected, item)
				continue
			case item.RecoveryIndexState == "" && legacySlots > 0:
				legacySlots--
				protected = append(protected, item)
				continue
			}
		}
		candidates = append(candidates, item)
	}
	if legacySlots > 0 {
		// Retain all objects when there are too few eligible copies to meet keepLast.
		return nil, protected
	}

	// Prefer fresh deletion work, then retry pending items least recently
	// attempted first. Legacy receipts without an attempt time come first.
	sort.SliceStable(candidates, func(i, j int) bool {
		x, y := &candidates[i], &candidates[j]
		if x.Pending != y.Pending {
			return !x.Pending
		}
		return x.Pending && x.LastAttemptAt.Before(y.LastAttemptAt)
	})
	// Reserve one slot in the bounded batch for retries even when fresh
	// candidates alone fill the batch. Preserve the order of the other items.
	retrySlot := backupRetentionBatchSize - 1
	firstPending := sort.Search(len(candidates), func(i int) bool { return candidates[i].Pending })
	if firstPending > retrySlot && firstPending < len(candidates) {
		retry := candidates[firstPending]
		copy(candidates[retrySlot+1:firstPending+1], candidates[retrySlot:firstPending])
		candidates[retrySlot] = retry
	}
	return candidates, protected
}

var errRetentionIntentChanged = errors.New("backup retention intent changed during readback")

// Pin the lease, candidate, protected receipts and policy to the same SQL snapshot.
func (a *App) readRetentionSnapshot(ctx context.Context, lease backupLease, id string, protected []backupRetentionCandidate, policy *backupRetentionPolicy, allowCancellation bool) (backupWorkerState, backupJob, error) {
	keys := make([]string, 0, len(protected)+3)
	if policy != nil {
		keys = append(keys, backupDestinationSetting, backupDriveClientSetting)
	}
	if id != lease.ID {
		keys = append(keys, backupJobPrefix+id)
	}
	for _, item := range protected {
		keys = append(keys, backupJobPrefix+item.JobID)
	}
	state, err := a.activeBackupJob(ctx, lease, allowCancellation, keys...)
	if err != nil {
		return state, backupJob{}, err
	}
	if policy != nil {
		if _, err := a.backupRetentionRecord(state.rows, policy.target, policy.keep); err != nil {
			return state, backupJob{}, errRetentionPolicyChanged
		}
	}
	job := state.job
	if id != lease.ID {
		raw, ok := state.rows[backupJobPrefix+id]
		if !ok {
			return state, backupJob{}, errRetentionIntentChanged
		}
		job, _, err = a.openBackupJob(id, raw)
		if err != nil {
			return state, backupJob{}, errRetentionIntentChanged
		}
	}
	for _, item := range protected {
		raw, ok := state.rows[backupJobPrefix+item.JobID]
		if !ok || sha256.Sum256([]byte(raw)) != item.RowDigest {
			return state, backupJob{}, errRetentionIntentChanged
		}
	}
	if !state.registry.Active.Until.After(a.now()) {
		return state, backupJob{}, errBackupConflict
	}
	return state, job, nil
}

// A confirmed provider outcome still needs a receipt if the current worker
// was cancelled or the historical job was requeued after the last guard.
// A resume carries successful objects forward unchanged. Check the actual
// receipt and its pending intent before updating that newer attempt.
func (a *App) finishBackupPrune(ctx context.Context, lease backupLease, item backupRetentionCandidate, target string, state string) error {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return a.writeBackupRetention(finish, lease, item.JobID, nil, nil, true, func(old *backupJob) error {
		if !old.CreatedAt.Equal(item.CreatedAt) || old.Kind != item.Kind || old.RequestFingerprint != item.RequestFingerprint || old.ResumeCount < item.ResumeCount || old.Artifact.SHA256 != item.SHA256 || old.Artifact.Bytes != item.Bytes {
			return errRetentionIntentChanged
		}
		previous := old.Pruned[target]
		if backupPrunedTerminal(previous.State) {
			return nil
		}
		if previous.State != "pending" || previous.JobID != lease.ID && previous.JobID != old.ID {
			return errRetentionIntentChanged
		}
		for _, receipt := range old.Results {
			if receipt.DestinationID == target && receipt.State == "succeeded" && receipt.ObjectKey == item.Object && receipt.CompletedAt != nil && receipt.CompletedAt.Equal(item.CompletedAt) {
				return old.recordPrune(target, backupPruned{State: state, At: a.now().UTC(), JobID: lease.ID})
			}
		}
		return errRetentionIntentChanged
	})
}

func (a *App) pruneBackupDestination(ctx context.Context, lease backupLease, job backupJob, target backupTarget, result storage.Result) (int, string) {
	if code := backupRetentionContextCode(ctx); code != "" {
		return 0, code
	}
	rows, err := a.readSettingValues(ctx, []string{backupDestinationSetting, backupDriveClientSetting})
	if err != nil {
		return 0, backupRetentionFailureCode(ctx, "retention_configuration_changed")
	}
	record, err := a.backupRetentionRecord(rows, target, 0)
	if err != nil {
		return 0, backupRetentionFailureCode(ctx, "retention_configuration_changed")
	}
	keep := record.KeepLast
	policy := backupRetentionPolicy{target: target, keep: keep}
	items, err := a.backupRetentionCandidates(ctx, job, target)
	if err != nil {
		if code := backupRetentionContextCode(ctx); code != "" {
			return 0, code
		}
		return 0, "retention_history_unavailable"
	}
	candidates, protected := planBackupRetention(items, keep, job.Artifact, result)
	if len(candidates) == 0 {
		return 0, ""
	}
	c := record.Credentials
	credentials := storage.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Username: c.Username, Password: c.Password}
	if record.Config.Type == "drive" {
		credentials.DriveAccessToken, err = a.backupDriveToken(ctx, target.ID, target.Fingerprint)
		if err != nil {
			return 0, "retention_verification_failed"
		}
	}
	verify, remove := a.backupVerifyRemote, a.backupDeleteRemote
	if verify == nil {
		verify = storage.VerifyRemote
	}
	if remove == nil {
		remove = storage.DeleteVerifiedGuarded
	}
	if err := verify(ctx, record.Config, result.ObjectKey, job.Artifact.SHA256, job.Artifact.Bytes, credentials); err != nil {
		if code := backupRetentionErrorCode(ctx, err); code != "" {
			return 0, code
		}
		return 0, "retention_verification_failed"
	}
	deleted := 0
	attempts := 0
	failed := false
	for _, item := range candidates {
		if attempts >= backupRetentionBatchSize { // Bounded work; the next successful backup continues.
			if failed {
				return deleted, "retention_delete_failed"
			}
			return deleted, "retention_more_pending"
		}
		if code := backupRetentionContextCode(ctx); code != "" {
			return deleted, code
		}
		var intent backupPruned
		err := a.writeBackupRetention(ctx, lease, item.JobID, protected, &policy, false, func(old *backupJob) error {
			// A resume followed by queued cancellation is terminal again.
			if !item.matches(*old) || !backupRetentionEligible(*old) {
				return errBackupConflict
			}
			if err := old.recordPrune(target.ID, backupPruned{State: "pending", At: a.now().UTC(), JobID: job.ID}); err != nil {
				return err
			}
			// A retry can inherit a manual delete. Pin the intent actually stored.
			intent = old.Pruned[target.ID]
			return nil
		})
		if errors.Is(err, errRetentionPolicyChanged) {
			return deleted, backupRetentionFailureCode(ctx, "retention_configuration_changed")
		}
		if err != nil {
			return deleted, backupRetentionFailureCode(ctx, "retention_history_unavailable")
		}
		guard := func(ctx context.Context) error {
			// A manual deletion or resume can supersede the historical row during
			// remote verification without invalidating the active worker's lease.
			state, old, err := a.readRetentionSnapshot(ctx, lease, item.JobID, protected, &policy, false)
			if err != nil {
				return err
			}
			if state.job.Kind == "restore" {
				return errBackupConflict
			}
			if !item.matches(old) || !backupRetentionEligible(old) || old.Pruned[target.ID] != intent {
				return errRetentionIntentChanged
			}
			return ctx.Err()
		}
		attempts++
		if err := remove(ctx, record.Config, item.Object, item.SHA256, item.Bytes, credentials, guard); err != nil {
			// A prior delete may have succeeded before its response/DB update was
			// lost. A missing object is unavailable, not a confirmed new deletion.
			if errors.Is(err, storage.ErrRemoteObjectMissing) {
				if err := a.finishBackupPrune(ctx, lease, item, target.ID, "missing"); err != nil {
					return deleted, backupRetentionFailureCode(ctx, "retention_history_unavailable")
				}
				continue
			}
			if a.log != nil {
				a.log.Warn("backup retention delete failed", "job", item.JobID, "destination", target.ID, "error", err)
			}
			if code := backupRetentionErrorCode(ctx, err); code != "" {
				return deleted, code
			}
			if errors.Is(err, errRetentionIntentChanged) {
				return deleted, "retention_history_unavailable"
			}
			if errors.Is(err, errBackupConflict) || errors.Is(err, errRetentionPolicyChanged) {
				return deleted, "retention_configuration_changed"
			}
			// 单个对象永久失败（校验、凭据、回读）不能结束整轮：候选按新到旧排序，
			// 停在第一个失败项会让所有更旧的副本永远处理不到。保留 pending 意图，
			// 继续下一个，下一轮再复核这一项。
			failed = true
			continue
		}
		if err := a.finishBackupPrune(ctx, lease, item, target.ID, "deleted"); err != nil {
			return deleted, backupRetentionFailureCode(ctx, "retention_history_unavailable")
		}
		deleted++
	}
	if failed {
		return deleted, "retention_delete_failed"
	}
	return deleted, ""
}

// The forecast assumes a distinct, verified new archive at asOf. Only local
// authenticated receipts participate. Never refresh OAuth or contact storage.
func (a *App) handlePreviewBackupRetention(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		backupRetentionRequest
		Cursor string `json:"cursor"`
	}
	if err := decodeBackupRequest(r, &req); err != nil || req.KeepLast < 0 || req.KeepLast > maxBackupKeepLast {
		a.backupError(w, errBackupInvalid)
		return
	}
	offset := 0
	if req.Cursor != "" {
		pos, digest, ok := strings.Cut(req.Cursor, ".")
		n, err := strconv.Atoi(pos)
		if !ok || err != nil || n < 1 || n%backupRetentionBatchSize != 0 || strconv.Itoa(n) != pos || !maintenanceSourceDigest(digest) {
			a.backupError(w, errBackupInvalid)
			return
		}
		offset = n
	}
	state, raw, err := a.loadBackupDestinationState(r.Context())
	if err != nil {
		a.backupError(w, err)
		return
	}
	if req.Revision != backupRevision(raw) {
		a.backupError(w, errBackupConflict)
		return
	}
	id := chi.URLParam(r, "id")
	var record *backupDestinationRecord
	for i := range state.Items {
		if state.Items[i].Config.ID == id {
			record = &state.Items[i]
			break
		}
	}
	if record == nil {
		a.backupError(w, errBackupMissing)
		return
	}
	asOf := a.now().UTC()
	var candidates []backupRetentionCandidate
	if req.KeepLast > 0 && !record.Config.Disabled {
		target := backupTarget{ID: id, Fingerprint: backupTargetFingerprint(*record)}
		history, err := a.backupRetentionCandidates(r.Context(), backupJob{}, target)
		if err != nil {
			a.backupError(w, err)
			return
		}
		candidates, _ = planBackupRetention(history, req.KeepLast, catalog.Entry{PublishedAt: asOf}, storage.Result{CompletedAt: &asOf})
	}
	type previewItem struct {
		JobID       string    `json:"jobId"`
		CompletedAt time.Time `json:"completedAt"`
		Bytes       int64     `json:"bytes"`
		Pending     bool      `json:"pending"`
	}
	items := make([]previewItem, 0, backupRetentionBatchSize)
	// The configuration revision alone doesn't change when a worker prunes
	// a copy. Bind every page to the whole ordered, redacted candidate list.
	plan := sha256.New()
	encoder := json.NewEncoder(plan)
	_ = encoder.Encode([]any{id, req.Revision, req.KeepLast})
	var candidateBytes int64
	pending := 0
	for i, c := range candidates {
		if c.Bytes < 1 || c.Bytes > backupMaxBytes {
			a.backupError(w, errBackupInvalid)
			return
		}
		candidateBytes += c.Bytes
		if c.Pending {
			pending++
		}
		item := previewItem{c.JobID, c.CompletedAt, c.Bytes, c.Pending}
		if err := encoder.Encode(item); err != nil {
			a.backupError(w, errBackupInvalid)
			return
		}
		if i >= offset && len(items) < backupRetentionBatchSize {
			items = append(items, item)
		}
	}
	digest := hex.EncodeToString(plan.Sum(nil))
	cursor := func(pos int) string {
		position := strconv.Itoa(pos)
		return position + "." + hashToken(position+"."+digest)
	}
	if offset > 0 && (offset >= len(candidates) || req.Cursor != cursor(offset)) {
		a.backupError(w, errBackupConflict)
		return
	}
	next := ""
	if end := offset + len(items); end < len(candidates) {
		next = cursor(end)
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"asOf": asOf, "keepLast": req.KeepLast, "currentKeepLast": record.KeepLast, "destinationDisabled": record.Config.Disabled,
		"candidateCount": len(candidates), "candidateBytes": candidateBytes, "pendingCount": pending, "items": items, "hasMore": next != "", "nextCursor": next, "remoteVerified": false,
	})
}
