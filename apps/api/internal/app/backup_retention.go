package app

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"lanqin-email-api/internal/backup/storage"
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

type backupRetentionRequest struct {
	Revision string `json:"revision"`
	KeepLast int    `json:"keepLast"`
	Confirm  bool   `json:"confirm"`
}

const maxBackupKeepLast = 100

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
func (a *App) mutateBackupRetention(ctx context.Context, lease backupLease, id string, change func(*backupJob) error) error {
	for range 5 {
		registry, registryRaw, err := a.backupRegistry(ctx)
		if err != nil {
			return err
		}
		if registry.Active == nil || registry.Active.ID != lease.ID || registry.Active.Token != lease.Token || !registry.Active.Until.After(a.now()) {
			return errBackupConflict
		}
		active, _, err := a.backupReadJob(ctx, lease.ID)
		if err != nil || active.Status != "running" || active.WorkerToken != lease.Token || active.CancelRequested {
			return errBackupConflict
		}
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
		err = a.backupCAS(ctx, tx, backupRegistryKey, registryRaw, registry)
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

type backupRetentionCandidate struct {
	JobID, Object, SHA256 string
	Bytes                 int64
	At                    time.Time
	Pending               bool
}

// Stream authenticated history with a hard bound. If history is incomplete or
// corrupt, do not prune. No cloud listing is used to infer ownership.
func (a *App) backupRetentionCandidates(ctx context.Context, current backupJob, target backupTarget) ([]backupRetentionCandidate, error) {
	column := keyColumnSQL(a.config().DBDriver)
	items := []backupRetentionCandidate{}
	seen := map[string]bool{}
	count := 0
	cursor := ""
	for {
		// Release SQLite's single connection before decrypting each bounded page,
		// so history scans cannot starve business writes or our lease heartbeat.
		rows, err := a.db.QueryContext(ctx, `SELECT `+column+`,value FROM system_settings WHERE `+column+` LIKE ? AND `+column+`>? ORDER BY `+column+` LIMIT 100`, backupJobPrefix+"%", cursor)
		if err != nil {
			return nil, err
		}
		type record struct{ key, raw string }
		page := []record{}
		for rows.Next() {
			var record record
			if err := rows.Scan(&record.key, &record.raw); err != nil {
				rows.Close()
				return nil, err
			}
			page = append(page, record)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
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
			if job.ID == current.ID || job.Status != "succeeded" && job.Status != "partial" {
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
				items = append(items, backupRetentionCandidate{JobID: job.ID, Object: r.ObjectKey, SHA256: job.Artifact.SHA256, Bytes: job.Artifact.Bytes, At: *r.CompletedAt, Pending: pruned.State != ""})
			}
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].At.Equal(items[j].At) {
			return items[i].JobID > items[j].JobID
		}
		return items[i].At.After(items[j].At)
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

// pruneBackupHistory 删除超过保留期的终态备份任务及其 discovery 分页。
//
// registry 里仍被引用的 ID（进行中、排队、幂等回执）一律保留；解密失败的行
// 无法判定时间，也保留给人工处理。删除时连带清掉该任务的 discovery 分页，
// 否则 system_settings 会随着每次备份无界增长。
func (a *App) pruneBackupHistory(ctx context.Context, cutoff time.Time) {
	registry, _, err := a.backupRegistry(ctx)
	if err != nil {
		a.log.Warn("skip backup history prune: registry unavailable", "error", err)
		return
	}
	keep := map[string]bool{}
	if registry.Active != nil {
		keep[registry.Active.ID] = true
	}
	for _, id := range registry.Pending {
		keep[id] = true
	}
	for id := range registry.Success {
		keep[id] = true
	}
	column := keyColumnSQL(a.config().DBDriver)
	type staleBackupJob struct{ id, raw string }
	stale := []staleBackupJob{}
	cursor := ""
	for {
		// 先读完有界的一页并关闭游标，再逐行解密：SQLite 只有一条连接，边扫边
		// 调用 backupOpen（可能含主密钥 KDF）会整轮占住连接，阻断业务写入与租约
		// 心跳，和 backupRetentionCandidates 的分页是同一个原因。
		rows, err := a.db.QueryContext(ctx, `SELECT `+column+`,value FROM system_settings WHERE `+column+` LIKE ? AND `+column+`>? ORDER BY `+column+` LIMIT 100`, backupJobPrefix+"%", cursor)
		if err != nil {
			a.log.Warn("skip backup history prune: cannot list jobs", "error", err)
			return
		}
		type record struct{ key, raw string }
		page := []record{}
		for rows.Next() {
			var record record
			if err := rows.Scan(&record.key, &record.raw); err != nil {
				rows.Close()
				a.log.Warn("skip backup history prune: cannot read jobs", "error", err)
				return
			}
			page = append(page, record)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			a.log.Warn("skip backup history prune: cannot iterate jobs", "error", err)
			return
		}
		if len(page) == 0 {
			break
		}
		cursor = page[len(page)-1].key
		for _, record := range page {
			key, raw := record.key, record.raw
			id := strings.TrimPrefix(key, backupJobPrefix)
			if keep[id] || !backupJobIDPattern.MatchString(id) {
				continue
			}
			var job backupJob
			if err := a.backupOpen(key, raw, &job); err != nil {
				continue
			}
			if job.Kind == "restore" || !backupJobTerminal(job.Status) {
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
				if result.State == "succeeded" && !backupPrunedTerminal(job.Pruned[result.DestinationID].State) {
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
	for _, old := range stale {
		// discovery 分页先删、job 行按扫描时的值做 CAS，二者同事务提交。页删除
		// 失败或进程中断时 job 行仍在，后续扫描还能重新找到并清理这些分页；
		// 并发写入的 Pruned 回执也不会被无条件下删除。
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			a.log.Warn("failed to prune backup job", "job", old.id, "error", err)
			return
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM system_settings WHERE `+column+` LIKE ?`, backupDiscoveryPrefix+old.id+".%")
		if err == nil {
			result, execErr := tx.ExecContext(ctx, `DELETE FROM system_settings WHERE `+column+`=? AND value=?`, backupJobPrefix+old.id, old.raw)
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
		if err != nil {
			a.log.Warn("failed to prune backup job", "job", old.id, "error", err)
			return
		}
	}
	if len(stale) > 0 {
		a.log.Info("pruned expired backup jobs", "count", len(stale))
	}
}

func (a *App) backupRetentionRecord(ctx context.Context, target backupTarget, keep int) (backupDestinationRecord, error) {
	state, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return backupDestinationRecord{}, err
	}
	for _, record := range state.Items {
		if record.Config.ID == target.ID && !record.Config.Disabled && record.KeepLast >= 1 && record.KeepLast <= maxBackupKeepLast && (keep == 0 || record.KeepLast == keep) && backupTargetFingerprint(record) == target.Fingerprint {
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

func (a *App) pruneBackupDestination(ctx context.Context, lease backupLease, job backupJob, target backupTarget, result storage.Result) (int, string) {
	if code := backupRetentionContextCode(ctx); code != "" {
		return 0, code
	}
	record, err := a.backupRetentionRecord(ctx, target, 0)
	if err != nil {
		return 0, backupRetentionFailureCode(ctx, "retention_configuration_changed")
	}
	keep := record.KeepLast
	items, err := a.backupRetentionCandidates(ctx, job, target)
	if err != nil {
		if code := backupRetentionContextCode(ctx); code != "" {
			return 0, code
		}
		return 0, "retention_history_unavailable"
	}
	// New object is always protected, irrespective of provider clock or ordering.
	protected := 1
	candidates := []backupRetentionCandidate{}
	for _, item := range items {
		if item.Object == result.ObjectKey || result.CompletedAt == nil || !item.At.Before(*result.CompletedAt) {
			continue
		}
		if !item.Pending && protected < keep {
			protected++
			continue
		}
		candidates = append(candidates, item)
	}
	if len(candidates) == 0 {
		return 0, ""
	}
	// 先处理没有历史删除意图的候选，pending 复核排在最后：否则一个永久失败的
	// 候选每轮都排在最前，更旧的副本永远轮不到，保留策略不收敛。
	sort.SliceStable(candidates, func(i, j int) bool { return !candidates[i].Pending && candidates[j].Pending })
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
	guard := func(ctx context.Context) error {
		if _, err := a.backupRetentionRecord(ctx, target, keep); err != nil {
			return err
		}
		registry, _, err := a.backupRegistry(ctx)
		if err != nil {
			return err
		}
		if registry.Active == nil || registry.Active.ID != lease.ID || registry.Active.Token != lease.Token || !registry.Active.Until.After(a.now()) {
			return errBackupConflict
		}
		current, _, err := a.backupReadJob(ctx, lease.ID)
		if err != nil || current.Status != "running" || current.WorkerToken != lease.Token || current.CancelRequested {
			return errBackupConflict
		}
		return ctx.Err()
	}
	for _, item := range candidates {
		if attempts >= 16 { // Bounded work; the next successful backup continues.
			if failed {
				return deleted, "retention_delete_failed"
			}
			return deleted, "retention_more_pending"
		}
		if code := backupRetentionContextCode(ctx); code != "" {
			return deleted, code
		}
		if _, err := a.backupRetentionRecord(ctx, target, keep); err != nil {
			return deleted, backupRetentionFailureCode(ctx, "retention_configuration_changed")
		}
		mark := func(state string) error {
			return a.mutateBackupRetention(ctx, lease, item.JobID, func(old *backupJob) error {
				if old.Pruned == nil {
					old.Pruned = map[string]backupPruned{}
				}
				old.Pruned[target.ID] = backupPruned{State: state, At: a.now().UTC(), JobID: job.ID}
				return nil
			})
		}
		if err := mark("pending"); err != nil {
			return deleted, backupRetentionFailureCode(ctx, "retention_history_unavailable")
		}
		attempts++
		if err := remove(ctx, record.Config, item.Object, item.SHA256, item.Bytes, credentials, guard); err != nil {
			// A prior delete may have succeeded before its response/DB update was
			// lost. A missing object is unavailable, not a confirmed new deletion.
			if errors.Is(err, storage.ErrRemoteObjectMissing) {
				if err := mark("missing"); err != nil {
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
			if errors.Is(err, errBackupConflict) {
				return deleted, "retention_configuration_changed"
			}
			// 单个对象永久失败（校验、凭据、回读）不能结束整轮：候选按新到旧排序，
			// 停在第一个失败项会让所有更旧的副本永远处理不到。保留 pending 意图，
			// 继续下一个，下一轮再复核这一项。
			failed = true
			continue
		}
		if err := mark("deleted"); err != nil {
			return deleted, backupRetentionFailureCode(ctx, "retention_history_unavailable")
		}
		deleted++
	}
	if failed {
		return deleted, "retention_delete_failed"
	}
	return deleted, ""
}
