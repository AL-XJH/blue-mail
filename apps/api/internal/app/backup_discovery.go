package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"blue-mail-api/internal/backup/storage"
	"github.com/go-chi/chi/v5"
)

const backupDiscoveryPrefix = "backup.discovery.v1."
const backupDiscoveryPageSize = 32
const backupDiscoveryMaxEntries = 128

var backupDiscoveryEntryPattern = regexp.MustCompile(`^bdi_[a-f0-9]{64}$`)
var backupDiscoveryDestinationPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type backupDiscoveryRequest struct {
	DestinationID        string `json:"destinationId"`
	DestinationsRevision string `json:"destinationsRevision"`
	RequestID            string `json:"requestId"`
	SourceFolderID       string `json:"sourceFolderId,omitempty"`
}

type backupDiscoveryState struct {
	// A deleted request can be recreated with the same deterministic job ID.
	// Older jobs and their pages both omit this publication identifier.
	InventoryID    string `json:"inventoryId,omitempty"`
	Count          int    `json:"count"`
	Ready          bool   `json:"ready"`
	SourceFolderID string `json:"sourceFolderId,omitempty"`
	Pages          int    `json:"pages"`
}

type backupDiscoveryView struct {
	Count          int    `json:"count"`
	Ready          bool   `json:"ready"`
	SourceFolderID string `json:"sourceFolderId,omitempty"`
}

type backupDiscoveryItem struct {
	ID                    string    `json:"id"`
	OriginalDestinationID string    `json:"originalDestinationId"`
	ObjectKey             string    `json:"objectKey"`
	SHA256                string    `json:"sha256"`
	Bytes                 int64     `json:"bytes"`
	CompletedAt           time.Time `json:"completedAt"`
}

type backupDiscoverySource struct {
	OriginalDestinationID string    `json:"originalDestinationId"`
	Count                 int       `json:"count"`
	Bytes                 int64     `json:"bytes"`
	LatestCompletedAt     time.Time `json:"latestCompletedAt"`
}

type backupDiscoveryPage struct {
	InventoryID string                       `json:"inventoryId,omitempty"`
	Version     int                          `json:"version"`
	JobID       string                       `json:"jobId"`
	Page        int                          `json:"page"`
	Entries     []storage.RecoveryIndexEntry `json:"entries"`
}

type backupDiscoveryPageGuard struct {
	key, raw string
	value    backupDiscoveryPage
}

func validBackupDiscoveryJob(job backupJob) bool {
	state := job.Discovery
	if len(job.Targets) != 1 || state == nil || job.Artifact.ID != "" || state.Count < 0 || state.Count > backupDiscoveryMaxEntries || state.Pages < 0 || state.Pages > backupDiscoveryMaxEntries/backupDiscoveryPageSize || state.Pages != (state.Count+backupDiscoveryPageSize-1)/backupDiscoveryPageSize || job.Phase != "queued" && job.Phase != "discovering" && job.Phase != "completed" {
		return false
	}
	if job.Targets[0].Config.Type == "drive" {
		return storage.ValidDriveID(state.SourceFolderID) && job.Targets[0].Config.Drive != nil && state.SourceFolderID == job.Targets[0].Config.Drive.FolderID
	}
	return state.SourceFolderID == ""
}

func (a *App) handleCreateBackupDiscovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req backupDiscoveryRequest
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	job, err := a.enqueueBackupDiscovery(r.Context(), currentUser(r).ID, req)
	if err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, backupJobResponse(job))
}

func (a *App) enqueueBackupDiscovery(ctx context.Context, actor string, req backupDiscoveryRequest) (backupJob, error) {
	var empty backupJob
	if actor == "" || len(actor) > 128 || !backupRequestPattern.MatchString(req.RequestID) || !backupDiscoveryDestinationPattern.MatchString(req.DestinationID) || req.DestinationsRevision == "" || req.SourceFolderID != "" && !storage.ValidDriveID(req.SourceFolderID) {
		return empty, errBackupInvalid
	}
	key, err := a.backupMasterKey()
	if err != nil {
		return empty, err
	}
	clear(key)
	if _, err := a.backupNetworkPolicy(); err != nil {
		return empty, err
	}
	digest := sha256.Sum256([]byte("discover\x00" + actor + "\x00" + req.RequestID))
	id := "bkj_" + hex.EncodeToString(digest[:16])
	fingerprint := sha256.Sum256([]byte("discover\x00" + req.DestinationID + "\x00" + req.SourceFolderID))
	requestFingerprint := hex.EncodeToString(fingerprint[:])
	replay := func(absent error) (backupJob, error) {
		return a.replayBackupRequest(ctx, id, "discover", requestFingerprint, absent)
	}
	if existing, err := replay(errBackupMissing); !errors.Is(err, errBackupMissing) {
		return existing, err
	}
	registry, registryRaw, err := a.backupRegistry(ctx)
	if err != nil {
		return empty, err
	}
	if len(registry.Pending) >= backupQueueLimit {
		return replay(errBackupQueue)
	}
	vault, vaultRaw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return empty, err
	}
	if backupRevision(vaultRaw) != req.DestinationsRevision {
		return empty, errBackupConflict
	}
	var selected *backupDestinationRecord
	for _, record := range vault.Items {
		if record.Config.ID == req.DestinationID && !record.Config.Disabled {
			copy := record
			selected = &copy
			break
		}
	}
	if selected == nil {
		return empty, errBackupMissing
	}
	if selected.Config.Type != "drive" && req.SourceFolderID != "" {
		return empty, errBackupInvalid
	}
	config := selected.Config
	folder := ""
	var drive backupDriveGuard
	if config.Type == "drive" {
		if !drive.accepts(ctx, a, *selected) {
			return empty, errBackupAuth
		}
		copy := *config.Drive
		if req.SourceFolderID != "" {
			copy.FolderID = req.SourceFolderID
		}
		config.Drive = &copy
		folder = copy.FolderID
	}
	job := backupJob{Kind: "discover", Phase: "queued", Version: 1, ID: id, Status: "queued", CreatedAt: a.now().UTC(), Targets: []backupTarget{{ID: config.ID, Name: config.Name, Fingerprint: backupTargetFingerprint(*selected), Config: config}}, Results: []storage.Result{}, RequestFingerprint: requestFingerprint, Discovery: &backupDiscoveryState{SourceFolderID: folder}}
	sealed, err := a.backupSeal(backupJobPrefix+job.ID, job)
	if err != nil {
		// 加密封装失败（密钥不可用、marshal 出错）与「对象太大」是两回事：
		// 折成 413 backup_limit 会让人一直去删备份，而真正的原因是密钥/封装。
		return empty, fmt.Errorf("seal backup discovery job: %w", err)
	}
	if len(sealed) > 32<<10 {
		return empty, errBackupLimit
	}
	registry.Pending = append(registry.Pending, job.ID)
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	err = a.backupCAS(ctx, tx, backupRegistryKey, registryRaw, registry)
	if err == nil {
		err = a.backupCASCompare(ctx, tx, backupDestinationSetting, vaultRaw)
	}
	if err == nil {
		err = drive.checkTx(ctx, a, tx)
	}
	if err == nil {
		err = a.insertSealedBackupRows(ctx, tx, sealedBackupRow{backupJobPrefix + id, sealed})
	}
	if errors.Is(err, errBackupConflict) {
		// Release SQLite's single connection before looking up the winner.
		tx.Rollback()
		return replay(err)
	}
	if err != nil {
		return empty, err
	}
	if err := tx.Commit(); err != nil {
		return empty, err
	}
	if a.backupWake != nil {
		select {
		case a.backupWake <- struct{}{}:
		default:
		}
	}
	return job, nil
}

func discoveryEntryID(entry storage.RecoveryIndexEntry) string {
	entry.CompletedAt = entry.CompletedAt.UTC()
	data, _ := json.Marshal(entry)
	digest := sha256.Sum256(data)
	return "bdi_" + hex.EncodeToString(digest[:])
}

func discoveryEntryView(entry storage.RecoveryIndexEntry) backupDiscoveryItem {
	return backupDiscoveryItem{ID: discoveryEntryID(entry), OriginalDestinationID: entry.DestinationID, ObjectKey: entry.ObjectKey, SHA256: entry.SHA256, Bytes: entry.Bytes, CompletedAt: entry.CompletedAt}
}

func (a *App) executeBackupDiscovery(ctx context.Context, lease backupLease, job backupJob) ([]storage.Result, string) {
	if job.Kind != "discover" || !validBackupDiscoveryJob(job) {
		return nil, "discovery_interrupted"
	}
	key, err := a.backupMasterKey()
	if err != nil {
		return nil, "key_unavailable"
	}
	defer clear(key)
	vault, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return nil, "credentials_unavailable"
	}
	var selected *backupDestinationRecord
	for _, record := range vault.Items {
		if record.Config.ID == job.Targets[0].ID && !record.Config.Disabled && backupTargetFingerprint(record) == job.Targets[0].Fingerprint {
			copy := record
			selected = &copy
			break
		}
	}
	if selected == nil {
		return nil, "destination_changed"
	}
	config := selected.Config
	c := selected.Credentials
	credentials := storage.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Username: c.Username, Password: c.Password}
	if config.Type == "drive" {
		credentials.DriveAccessToken, err = a.backupDriveToken(ctx, selected.Config.ID, job.Targets[0].Fingerprint)
		if err != nil {
			if errors.Is(err, errBackupDriveOAuth) {
				return nil, "reauthorization_required"
			}
			return nil, "credentials_unavailable"
		}
		copy := *config.Drive
		copy.FolderID = job.Discovery.SourceFolderID
		config.Drive = &copy
	}
	if err := a.guardBackupRecoveryIndex(ctx, lease, job.Targets[0]); err != nil {
		return nil, "discovery_interrupted"
	}
	discover := a.backupDiscoverIndexes
	if discover == nil {
		discover = storage.DiscoverRecoveryIndexes
	}
	entries, err := discover(ctx, config, key, credentials)
	if err != nil || len(entries) > backupDiscoveryMaxEntries {
		return nil, "discovery_failed"
	}
	seen := map[string]bool{}
	for i, entry := range entries {
		// The transport returns authenticated entries. Validate their complete
		// shape/location once more before persisting them under task encryption.
		original := config
		original.ID = entry.DestinationID
		document, err := storage.SealRecoveryIndex(original, entry.ObjectKey, entry.SHA256, entry.Bytes, entry.CompletedAt, key)
		if err != nil {
			return nil, "discovery_failed"
		}
		verified, err := storage.OpenRecoveryIndex(config, document, key)
		if err != nil || verified.Location != entry.Location || verified.Type != entry.Type || verified.Version != entry.Version || verified.SHA256 != entry.SHA256 {
			return nil, "discovery_failed"
		}
		identity := entry.DestinationID + "\x00" + entry.ObjectKey
		if seen[identity] {
			return nil, "discovery_failed"
		}
		seen[identity] = true
		entries[i] = verified
	}
	if err := a.publishBackupDiscovery(ctx, lease, entries); err != nil {
		return nil, "discovery_interrupted"
	}
	now := a.now().UTC()
	return []storage.Result{{DestinationID: job.Targets[0].ID, State: "succeeded", CompletedAt: &now}}, ""
}

func (a *App) publishBackupDiscovery(ctx context.Context, lease backupLease, entries []storage.RecoveryIndexEntry) error {
	if len(entries) > backupDiscoveryMaxEntries {
		return errBackupLimit
	}
	for range 5 {
		if err := ctx.Err(); err != nil {
			return err
		}
		state, err := a.activeBackupJob(ctx, lease, false)
		if err != nil {
			return err
		}
		job, registry := state.job, state.registry
		jobRaw, registryRaw := state.rows[backupJobPrefix+job.ID], state.rows[backupRegistryKey]
		if job.Kind != "discover" || job.Discovery.Ready {
			return errBackupConflict
		}
		vault, vaultRaw, err := a.loadBackupDestinationState(ctx)
		if err != nil {
			return err
		}
		var drive backupDriveGuard
		bound := false
		for _, record := range vault.Items {
			if record.Config.ID == job.Targets[0].ID && !record.Config.Disabled && backupTargetFingerprint(record) == job.Targets[0].Fingerprint {
				bound = drive.accepts(ctx, a, record)
				break
			}
		}
		if !bound {
			return errBackupConflict
		}
		job.Discovery.InventoryID = newID("inv")
		pages := make([]sealedBackupRow, 0, backupDiscoveryMaxEntries/backupDiscoveryPageSize)
		for start := 0; start < len(entries); start += backupDiscoveryPageSize {
			page := backupDiscoveryPage{Version: 1, JobID: job.ID, InventoryID: job.Discovery.InventoryID, Page: len(pages), Entries: entries[start:min(start+backupDiscoveryPageSize, len(entries))]}
			key := backupDiscoveryPageKey(job.ID, page.Page)
			raw, err := a.backupSeal(key, page)
			if err != nil {
				return err
			}
			pages = append(pages, sealedBackupRow{key, raw})
		}
		job.Discovery.Count, job.Discovery.Pages, job.Discovery.Ready = len(entries), len(pages), true
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		err = a.backupCAS(ctx, tx, backupRegistryKey, registryRaw, registry)
		if err == nil {
			err = a.backupCASCompare(ctx, tx, backupDestinationSetting, vaultRaw)
		}
		// Drive client rotation does not rewrite the destination vault.
		if err == nil {
			err = drive.checkTx(ctx, a, tx)
		}
		if err == nil {
			err = a.insertSealedBackupRows(ctx, tx, pages...)
		}
		if err == nil {
			err = a.backupCAS(ctx, tx, backupJobPrefix+job.ID, jobRaw, job)
		}
		err = a.endBackupLeaseWrite(tx, registry.Active.Until, err)
		if !errors.Is(err, errBackupConflict) {
			return err
		}
	}
	return errBackupConflict
}

func backupDiscoveryPageKey(jobID string, page int) string {
	return backupDiscoveryPrefix + jobID + "." + strconv.Itoa(page)
}

func (value backupDiscoveryPage) matches(job backupJob, page int) bool {
	wantCount := min(backupDiscoveryPageSize, job.Discovery.Count-page*backupDiscoveryPageSize)
	return value.Version == 1 && value.JobID == job.ID && value.InventoryID == job.Discovery.InventoryID && value.Page == page && len(value.Entries) == wantCount
}

func (a *App) readBackupDiscoveryPages(ctx context.Context, job backupJob) ([]backupDiscoveryPageGuard, error) {
	if job.Kind != "discover" || job.Status != "succeeded" || job.CancelRequested || job.Discovery == nil || !job.Discovery.Ready || job.Discovery.Pages < 1 || job.Discovery.Pages > backupDiscoveryMaxEntries/backupDiscoveryPageSize {
		return nil, errBackupRestoreSource
	}
	keys := make([]string, job.Discovery.Pages)
	placeholders := make([]string, len(keys))
	args := make([]any, len(keys))
	for page := range keys {
		keys[page] = backupDiscoveryPageKey(job.ID, page)
		placeholders[page] = "?"
		args[page] = keys[page]
	}
	rows, err := a.db.QueryContext(ctx, "SELECT "+keyColumnSQL(a.config().DBDriver)+",value FROM system_settings WHERE "+keyColumnSQL(a.config().DBDriver)+" IN ("+strings.Join(placeholders, ",")+")", args...)
	if err != nil {
		return nil, errBackupRestoreSource
	}
	defer rows.Close()
	pages := make([]backupDiscoveryPageGuard, len(keys))
	found := make([]bool, len(keys))
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, errBackupRestoreSource
		}
		page := -1
		for index, expected := range keys {
			if key == expected {
				page = index
				break
			}
		}
		if page < 0 || found[page] {
			return nil, errBackupRestoreSource
		}
		var value backupDiscoveryPage
		if err := a.backupOpen(key, raw, &value); err != nil {
			return nil, errBackupRestoreSource
		}
		if !value.matches(job, page) {
			return nil, errBackupRestoreSource
		}
		pages[page] = backupDiscoveryPageGuard{key: key, raw: raw, value: value}
		found[page] = true
	}
	if err := rows.Err(); err != nil {
		return nil, errBackupRestoreSource
	}
	for _, ok := range found {
		if !ok {
			return nil, errBackupRestoreSource
		}
	}
	return pages, nil
}

func (a *App) readBackupDiscoveryPage(ctx context.Context, job backupJob, page int) (backupDiscoveryPageGuard, error) {
	if job.Kind != "discover" || job.Status != "succeeded" || job.CancelRequested || job.Discovery == nil || !job.Discovery.Ready || job.Discovery.Pages < 1 || job.Discovery.Pages > backupDiscoveryMaxEntries/backupDiscoveryPageSize || page < 0 || page >= job.Discovery.Pages {
		return backupDiscoveryPageGuard{}, errBackupRestoreSource
	}
	key := backupDiscoveryPageKey(job.ID, page)
	var value backupDiscoveryPage
	raw, err := a.backupRead(ctx, key, &value)
	if err != nil {
		return backupDiscoveryPageGuard{}, errBackupRestoreSource
	}
	if !value.matches(job, page) {
		return backupDiscoveryPageGuard{}, errBackupRestoreSource
	}
	return backupDiscoveryPageGuard{key: key, raw: raw, value: value}, nil
}

func (a *App) readBackupDiscoveryEntry(ctx context.Context, job backupJob, id string) (storage.RecoveryIndexEntry, backupDiscoveryPageGuard, error) {
	var empty storage.RecoveryIndexEntry
	if !backupDiscoveryEntryPattern.MatchString(id) {
		return empty, backupDiscoveryPageGuard{}, errBackupRestoreSource
	}
	pages, err := a.readBackupDiscoveryPages(ctx, job)
	if err != nil {
		return empty, backupDiscoveryPageGuard{}, err
	}
	var matched storage.RecoveryIndexEntry
	var guard backupDiscoveryPageGuard
	found := false
	seen := map[string]bool{}
	for _, current := range pages {
		for _, entry := range current.value.Entries {
			entryID := discoveryEntryID(entry)
			if seen[entryID] {
				return empty, backupDiscoveryPageGuard{}, errBackupRestoreSource
			}
			seen[entryID] = true
			if entryID == id {
				matched, guard, found = entry, current, true
			}
		}
	}
	if !found {
		return empty, backupDiscoveryPageGuard{}, errBackupRestoreSource
	}
	return matched, guard, nil
}

func (a *App) backupDiscoveryAt(ctx context.Context, job backupJob, source string, cutoff time.Time) (storage.RecoveryIndexEntry, bool, error) {
	if job.Discovery.Count == 0 {
		return storage.RecoveryIndexEntry{}, false, nil
	}
	pages, err := a.readBackupDiscoveryPages(ctx, job)
	if err != nil {
		return storage.RecoveryIndexEntry{}, false, err
	}
	entries := make([]storage.RecoveryIndexEntry, 0, job.Discovery.Count)
	for _, page := range pages {
		entries = append(entries, page.value.Entries...)
	}
	return storage.LatestRecoveryIndexAt(entries, source, cutoff)
}

func parseBackupDiscoveryCutoff(q url.Values) (string, time.Time, error) {
	// Require one original source and keep the cutoff separate from pagination
	// and other selectors. Otherwise the same cutoff could pick another receipt.
	source := q.Get("originalDestinationId")
	cutoff, ok := storage.ParseRecoveryIndexTime(q.Get("asOf"), true)
	if len(q) != 2 || len(q["asOf"]) != 1 || len(q["originalDestinationId"]) != 1 || !ok || !storage.ValidDestinationID(source) {
		return "", time.Time{}, errBackupInvalid
	}
	return source, cutoff, nil
}

func (a *App) handleBackupDiscoveryResults(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	job, _, err := a.backupReadJob(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		a.backupError(w, err)
		return
	}
	if job.Kind != "discover" || job.Status != "succeeded" || job.Discovery == nil || !job.Discovery.Ready || job.CancelRequested {
		a.backupError(w, errBackupConflict)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		a.backupError(w, errBackupInvalid)
		return
	}
	if q.Has("asOf") {
		source, cutoff, err := parseBackupDiscoveryCutoff(q)
		if err != nil {
			a.backupError(w, err)
			return
		}
		entry, found, err := a.backupDiscoveryAt(r.Context(), job, source, cutoff)
		if err != nil {
			a.backupError(w, err)
			return
		}
		items := []backupDiscoveryItem{}
		if found {
			items = append(items, discoveryEntryView(entry))
		}
		respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": "", "total": len(items)})
		return
	}
	sourceID := q.Get("originalDestinationId")
	includeSummary := q.Get("includeSummary") == "true"
	if len(q["cursor"]) > 1 || len(q["originalDestinationId"]) > 1 ||
		(q.Has("originalDestinationId") && !backupDiscoveryDestinationPattern.MatchString(sourceID)) ||
		len(q["includeSummary"]) > 1 || (q.Has("includeSummary") && !includeSummary && q.Get("includeSummary") != "false") {
		a.backupError(w, errBackupInvalid)
		return
	}
	filter, err := parseBackupArchiveFilter(q)
	if err != nil {
		a.backupError(w, err)
		return
	}
	// 无筛选沿用旧游标和单页读取。筛选后分页位置只对同一组查询条件有效。
	filtered := filter != (backupArchiveFilter{}) || sourceID != ""
	cursorKey := job.ID
	if job.Discovery.InventoryID != "" {
		cursorKey += "." + job.Discovery.InventoryID
	}
	if filtered {
		key := filter.From.UTC().Format(time.RFC3339Nano) + "/" + filter.To.UTC().Format(time.RFC3339Nano) + "/" + filter.SHA256
		if filter.MinBytes != nil || filter.MaxBytes != nil {
			key += "/" + jsonEncode([]any{filter.MinBytes, filter.MaxBytes})
		}
		if sourceID != "" {
			key += "/source/" + sourceID
		}
		digest := sha256.Sum256([]byte(key))
		cursorKey += "." + hex.EncodeToString(digest[:])
	}
	page := 0
	if cursor := q.Get("cursor"); cursor != "" {
		if len(cursor) > 256 {
			a.backupError(w, errBackupInvalid)
			return
		}
		decoded, decodeErr := base64.RawURLEncoding.Strict().DecodeString(cursor)
		parts := strings.Split(string(decoded), ":")
		if decodeErr != nil || len(parts) != 2 || parts[0] != cursorKey {
			a.backupError(w, errBackupInvalid)
			return
		}
		page, err = strconv.Atoi(parts[1])
		if err != nil || page < 1 || page >= job.Discovery.Pages {
			a.backupError(w, errBackupInvalid)
			return
		}
	}
	items := []backupDiscoveryItem{}
	total := job.Discovery.Count
	var totalBytes int64
	bySource := map[string]backupDiscoverySource{}
	if (filtered || includeSummary) && total > 0 {
		// 库存最多四页。先验证所有分页再返回结果，避免损坏的分页被当成零命中。
		total = 0
		seen := map[string]bool{}
		pages, err := a.readBackupDiscoveryPages(r.Context(), job)
		if err != nil {
			a.backupError(w, err)
			return
		}
		for _, result := range pages {
			for _, entry := range result.value.Entries {
				item := discoveryEntryView(entry)
				if seen[item.ID] {
					a.backupError(w, errBackupRestoreSource)
					return
				}
				seen[item.ID] = true
				if !filter.includes(item.CompletedAt, item.SHA256, item.Bytes) {
					continue
				}
				// Keep other sources visible when switching the selected source.
				// These are observed receipts, not a claim about remote availability.
				if includeSummary {
					s := bySource[item.OriginalDestinationID]
					s.OriginalDestinationID = item.OriginalDestinationID
					s.Bytes += item.Bytes
					if s.Count == 0 || item.CompletedAt.After(s.LatestCompletedAt) {
						s.LatestCompletedAt = item.CompletedAt
					}
					s.Count++
					bySource[item.OriginalDestinationID] = s
				}
				if sourceID != "" && item.OriginalDestinationID != sourceID {
					continue
				}
				totalBytes += item.Bytes
				if total/backupDiscoveryPageSize == page {
					items = append(items, item)
				}
				total++
			}
		}
		if page > 0 && page*backupDiscoveryPageSize >= total {
			a.backupError(w, errBackupInvalid)
			return
		}
	} else if total > 0 {
		result, err := a.readBackupDiscoveryPage(r.Context(), job, page)
		if err != nil {
			a.backupError(w, err)
			return
		}
		for _, entry := range result.value.Entries {
			items = append(items, discoveryEntryView(entry))
		}
	}
	next := ""
	if (page+1)*backupDiscoveryPageSize < total {
		next = base64.RawURLEncoding.EncodeToString([]byte(cursorKey + ":" + strconv.Itoa(page+1)))
	}
	out := map[string]any{"items": items, "nextCursor": next, "total": total}
	if includeSummary {
		sources := make([]backupDiscoverySource, 0, len(bySource))
		for _, source := range bySource {
			sources = append(sources, source)
		}
		slices.SortFunc(sources, func(a, b backupDiscoverySource) int {
			return strings.Compare(a.OriginalDestinationID, b.OriginalDestinationID)
		})
		out["sources"], out["totalBytes"] = sources, totalBytes
	}
	respondJSON(w, http.StatusOK, out)
}
