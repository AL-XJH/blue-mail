package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/storage"
	"github.com/go-chi/chi/v5"
)

func (a *App) handleBackupArtifacts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	items := []catalog.Entry{}
	if a.config().BackupArtifactDir == "" {
		respondJSON(w, http.StatusOK, map[string]any{"available": false, "items": items, "maxBytes": backupMaxBytes, "skippedCount": 0})
		return
	}
	key, err := a.backupMasterKey()
	if err != nil {
		a.backupError(w, err)
		return
	}
	var skipped int
	items, skipped, err = catalog.ListWithSkipped(r.Context(), a.config().BackupArtifactDir, key, backupMaxBytes)
	if err != nil {
		a.backupError(w, fmt.Errorf("%w: %w", errBackupExecution, err))
		return
	}
	if skipped > 0 {
		a.log.Warn("backup catalog descriptors skipped", "count", skipped)
	}
	respondJSON(w, http.StatusOK, map[string]any{"available": true, "items": items, "maxBytes": backupMaxBytes, "skippedCount": skipped})
}

func (a *App) handleCreateBackupUpload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		ArtifactID           string   `json:"artifactId"`
		DestinationIDs       []string `json:"destinationIds"`
		RequestID            string   `json:"requestId"`
		DestinationsRevision string   `json:"destinationsRevision"`
	}
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	if req.DestinationsRevision == "" {
		a.backupError(w, errBackupInvalid)
		return
	}
	job, err := a.enqueueBackupUpload(r.Context(), currentUser(r).ID, req.RequestID, req.ArtifactID, req.DestinationIDs, req.DestinationsRevision)
	if err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, backupJobResponse(job))
}

func (a *App) handleCreateBackupSnapshot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		DestinationIDs       []string `json:"destinationIds"`
		RequestID            string   `json:"requestId"`
		DestinationsRevision string   `json:"destinationsRevision"`
		ExpectedRecipient    string   `json:"expectedRecipient"`
	}
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	if req.DestinationsRevision == "" || req.ExpectedRecipient == "" {
		a.backupError(w, errBackupInvalid)
		return
	}
	job, err := a.enqueueBackupSnapshot(r.Context(), currentUser(r).ID, req.RequestID, req.DestinationIDs, req.DestinationsRevision, req.ExpectedRecipient)
	if err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, backupJobResponse(job))
}

func (a *App) handleGetBackupUpload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	job, _, err := a.backupReadJob(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		a.backupError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="`+job.ID+`.json"`)
		enc.SetIndent("", "  ")
	}
	_ = enc.Encode(backupJobResponse(job))
}

func (a *App) handleCancelBackupUpload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := a.cancelBackupUpload(r.Context(), chi.URLParam(r, "id")); err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

type backupJobCursor struct {
	Time   string `json:"time"`
	Key    string `json:"key"`
	Filter string `json:"filter,omitempty"`
}

var backupHistoryDestinationID = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")

// History uses job creation time. Discovery uses the remote receipt time.
// Both bounds are inclusive. A date without a timezone denotes a UTC day.
type backupArchiveFilter struct {
	From, To time.Time
	SHA256   string
	// Omit absent bounds to preserve existing history cursor hashes.
	MinBytes *int64 `json:"minBytes,omitempty"`
	MaxBytes *int64 `json:"maxBytes,omitempty"`
}

func parseBackupArchiveFilter(q url.Values) (backupArchiveFilter, error) {
	var f backupArchiveFilter
	for _, name := range []string{"from", "to", "sha256"} {
		if len(q[name]) > 1 {
			return f, errBackupInvalid
		}
	}
	for _, bound := range []struct {
		name string
		dst  **int64
	}{{"minBytes", &f.MinBytes}, {"maxBytes", &f.MaxBytes}} {
		if !q.Has(bound.name) {
			continue
		}
		n, err := strconv.ParseUint(q.Get(bound.name), 10, 63)
		if err != nil || len(q[bound.name]) != 1 {
			return f, errBackupInvalid
		}
		size := int64(n)
		*bound.dst = &size
	}
	if f.MinBytes != nil && f.MaxBytes != nil && *f.MinBytes > *f.MaxBytes {
		return f, errBackupInvalid
	}
	f.SHA256 = strings.ToLower(q.Get("sha256"))
	if f.SHA256 != "" && (len(f.SHA256) != 64 || !maintenanceSourceDigest(f.SHA256)) {
		return f, errBackupInvalid
	}
	for _, bound := range []struct {
		name  string
		upper bool
		dst   *time.Time
	}{{"from", false, &f.From}, {"to", true, &f.To}} {
		value := strings.TrimSpace(q.Get(bound.name))
		if value == "" {
			continue
		}
		stamp, ok := storage.ParseRecoveryIndexTime(value, bound.upper)
		stamp = stamp.UTC()
		if !ok || stamp.Year() < 0 || stamp.Year() > 9999 {
			return f, errBackupInvalid
		}
		// Preserve the UTC representation used in existing cursor hashes.
		*bound.dst = stamp
	}
	if !f.To.IsZero() && f.From.After(f.To) {
		return f, errBackupInvalid
	}
	return f, nil
}

func (f backupArchiveFilter) includes(stamp time.Time, digest string, size int64) bool {
	// Jobs without a finished archive have no known ciphertext size.
	if (f.MinBytes != nil || f.MaxBytes != nil) && size <= 0 {
		return false
	}
	if (f.MinBytes != nil && size < *f.MinBytes) || (f.MaxBytes != nil && size > *f.MaxBytes) {
		return false
	}
	return (f.From.IsZero() || !stamp.Before(f.From)) && (f.To.IsZero() || !stamp.After(f.To)) && (f.SHA256 == "" || strings.EqualFold(digest, f.SHA256))
}

var backupHistoryStatuses = []string{"queued", "running", "succeeded", "partial", "failed", "interrupted", "cancelled"}

type backupHistoryFilter struct {
	discoveryEntryID, ready                             string
	archive                                             backupArchiveFilter
	artifactID                                          string
	kind, status, destinationID, sourceJobID, canResume string
	copyState, indexState, retentionState               string
}

func parseBackupHistoryFilter(r *http.Request) (backupHistoryFilter, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return backupHistoryFilter{}, errBackupInvalid
	}
	archive, err := parseBackupArchiveFilter(q)
	if err != nil {
		return backupHistoryFilter{}, err
	}
	for _, param := range []string{"artifactId", "kind", "status", "destinationId", "sourceJobId", "canResume", "copyState", "indexState", "retentionState", "discoveryEntryId", "ready", "cursor"} {
		if len(q[param]) > 1 {
			return backupHistoryFilter{}, errBackupInvalid
		}
	}
	f := backupHistoryFilter{
		discoveryEntryID: q.Get("discoveryEntryId"), ready: q.Get("ready"),
		archive: archive, artifactID: q.Get("artifactId"), kind: q.Get("kind"), status: q.Get("status"),
		destinationID: q.Get("destinationId"), sourceJobID: q.Get("sourceJobId"), canResume: q.Get("canResume"),
		copyState: q.Get("copyState"), indexState: q.Get("indexState"), retentionState: q.Get("retentionState"),
	}
	switch f.copyState {
	case "", "retained", "pending", "deleted", "missing", "failed", "skipped":
	default:
		return f, errBackupInvalid
	}
	switch f.indexState {
	case "", "succeeded", "failed":
	default:
		return f, errBackupInvalid
	}
	switch f.retentionState {
	case "", "warning", "succeeded":
	default:
		return f, errBackupInvalid
	}
	switch f.kind {
	case "", "upload", "snapshot", "restore", "discover":
	default:
		return f, errBackupInvalid
	}
	if f.status != "" && !slices.Contains(backupHistoryStatuses, f.status) {
		return f, errBackupInvalid
	}
	if (f.discoveryEntryID != "" && !backupDiscoveryEntryPattern.MatchString(f.discoveryEntryID)) ||
		(f.ready != "" && f.ready != "true" && f.ready != "false") ||
		(f.artifactID != "" && !catalog.ValidID(f.artifactID)) || (f.destinationID != "" && !backupHistoryDestinationID.MatchString(f.destinationID)) ||
		(f.sourceJobID != "" && !backupJobIDPattern.MatchString(f.sourceJobID)) ||
		(f.canResume != "" && f.canResume != "true" && f.canResume != "false") {
		return f, errBackupInvalid
	}
	return f, nil
}

func (f backupHistoryFilter) matchesExceptStatus(job backupJob) bool {
	if (f.artifactID != "" && job.Artifact.ID != f.artifactID) || !f.archive.includes(job.CreatedAt, job.Artifact.SHA256, job.Artifact.Bytes) {
		return false
	}
	if f.kind != "" && backupJobKind(job) != f.kind {
		return false
	}
	if f.sourceJobID != "" && (job.Restore == nil || job.Restore.SourceJobID != f.sourceJobID) {
		return false
	}
	if f.discoveryEntryID != "" && (job.Kind != "restore" || job.Restore == nil || job.Restore.DiscoveryEntryID != f.discoveryEntryID) {
		return false
	}
	if f.ready != "" && (job.Kind != "restore" && job.Kind != "discover" || job.resultReady() != (f.ready == "true")) {
		return false
	}
	if f.canResume != "" && canResumeBackupUpload(job) != (f.canResume == "true") {
		return false
	}
	if f.copyState == "" && f.indexState == "" && f.retentionState == "" {
		return f.destinationID == "" || slices.ContainsFunc(job.Targets, func(t backupTarget) bool { return t.ID == f.destinationID })
	}
	if kind := backupJobKind(job); kind != "upload" && kind != "snapshot" {
		return false
	}
	// A partial job can have different outcomes on each destination. Match
	// all receipt filters on the same destination.
	for _, result := range job.Results {
		id := result.DestinationID
		if f.destinationID != "" && id != f.destinationID || f.indexState != "" && result.RecoveryIndexState != f.indexState {
			continue
		}
		if !slices.ContainsFunc(job.Targets, func(t backupTarget) bool { return t.ID == id }) {
			continue
		}
		// No retention receipt means cleanup did not report an outcome.
		// A partial cleanup can record both deletions and a warning.
		if f.retentionState != "" && !slices.ContainsFunc(job.Retention, func(outcome backupRetentionResult) bool {
			return outcome.DestinationID == id && (outcome.ErrorCode != "") == (f.retentionState == "warning")
		}) {
			continue
		}
		state := result.State
		if prune := job.Pruned[id].State; prune != "" {
			state = prune
		} else if state == "succeeded" && result.CompletedAt != nil && result.ObjectKey != "" {
			// Local receipt only. Restore still checks the current destination,
			// credentials, archive size and digest before use.
			state = "retained"
		}
		if f.copyState == "" || state == f.copyState {
			return true
		}
	}
	return false
}

func (f backupHistoryFilter) cursorKey() string {
	// Keep existing filter-bound cursors valid when the new fields are absent.
	parts := []any{f.archive, f.artifactID, f.kind, f.status, f.destinationID, f.sourceJobID, f.canResume, f.copyState, f.indexState}
	if f.discoveryEntryID != "" || f.ready != "" {
		parts = append(parts, f.discoveryEntryID, f.ready)
	}
	if f.retentionState != "" {
		parts = append(parts, "retentionState", f.retentionState)
	}
	return hashToken(jsonEncode(parts))
}

const backupHistoryPageSize = 10

func (a *App) handleListBackupUploads(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var cursor backupJobCursor
	filter, err := parseBackupHistoryFilter(r)
	if err != nil {
		a.backupError(w, err)
		return
	}
	filterKey := filter.cursorKey()
	var cutoff time.Time
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		if len(raw) > 256 {
			a.backupError(w, errBackupInvalid)
			return
		}
		data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
		if err != nil || json.Unmarshal(data, &cursor) != nil || !strings.HasPrefix(cursor.Key, backupJobPrefix) || !backupJobIDPattern.MatchString(strings.TrimPrefix(cursor.Key, backupJobPrefix)) {
			a.backupError(w, errBackupInvalid)
			return
		}
		// Accept cursors issued before filters were bound to the page position.
		if cursor.Filter != "" && cursor.Filter != filterKey {
			a.backupError(w, errBackupInvalid)
			return
		}
		stamp, err := time.Parse(time.RFC3339Nano, cursor.Time)
		if err != nil || stamp.UTC().Format(backupSQLTime) != cursor.Time {
			a.backupError(w, errBackupInvalid)
			return
		}
		cutoff = stamp
	}
	// 按任务自身的 createdAt 排序，不用行的 updated_at：进度写入会不停刷新
	// updated_at，拿它排序会让进行中的任务在列表里来回跳，翻页游标也会随
	// 时间漂移，同一任务在两页里重复或漏掉。createdAt 在加密的 value 里，
	// 只能读出来在内存里排；任务行受 30 天保留期约束，数量有界。
	saved, err := a.readSealedBackupJobs(r.Context(), "", 0)
	if err != nil {
		a.backupError(w, err)
		return
	}
	// 只保留本页及用来判断下一页的一条记录。筛选无结果和全部解密失败单独判断。
	page := make([]*backupJob, 0, backupHistoryPageSize+1)
	readable, unreadable, invalid, total := 0, 0, 0, 0
	// Count all status tabs under the other filters before applying the cursor.
	statusCounts := make(map[string]int, len(backupHistoryStatuses))
	for _, status := range backupHistoryStatuses {
		statusCounts[status] = 0
	}
	var decoder backupRowDecoder
	for _, v := range saved {
		var job backupJob
		if err := decoder.open(a, v.key, v.raw, &job); err != nil {
			unreadable++
			continue
		}
		if v.key != backupJobPrefix+job.ID || !validBackupJob(job) {
			invalid++
			continue
		}
		readable++
		if !filter.matchesExceptStatus(job) {
			continue
		}
		if _, known := statusCounts[job.Status]; known {
			statusCounts[job.Status]++
		}
		if filter.status != "" && job.Status != filter.status {
			continue
		}
		total++
		if cursor.Key != "" && (job.CreatedAt.After(cutoff) || job.CreatedAt.Equal(cutoff) && v.key >= cursor.Key) {
			continue
		}
		pos := sort.Search(len(page), func(i int) bool {
			if job.CreatedAt.Equal(page[i].CreatedAt) {
				return job.ID > page[i].ID
			}
			return job.CreatedAt.After(page[i].CreatedAt)
		})
		if pos > backupHistoryPageSize {
			continue
		}
		if len(page) > backupHistoryPageSize {
			page = page[:backupHistoryPageSize]
		}
		page = slices.Insert(page, pos, &job)
	}
	if unreadable > 0 && readable == 0 {
		a.backupError(w, errBackupKey)
		return
	}
	// 无法读取的记录不能可靠地应用筛选条件，返回整个历史的跳过数。
	skipped := unreadable + invalid
	if skipped > 0 {
		a.log.Warn("unreadable backup jobs skipped", "count", skipped)
	}
	next := ""
	if len(page) > backupHistoryPageSize {
		page = page[:backupHistoryPageSize]
		last := page[len(page)-1]
		data, _ := json.Marshal(backupJobCursor{Filter: filterKey, Time: last.CreatedAt.UTC().Format(backupSQLTime), Key: backupJobPrefix + last.ID})
		next = base64.RawURLEncoding.EncodeToString(data)
	}
	items := make([]backupJobView, 0, len(page))
	for _, job := range page {
		items = append(items, backupJobResponse(*job))
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next, "skippedCount": skipped, "total": total, "statusCounts": statusCounts})
}
