package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"lanqin-email-api/internal/backup/catalog"
)

func (a *App) handleBackupArtifacts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	items := []catalog.Entry{}
	if a.config().BackupArtifactDir == "" {
		respondJSON(w, http.StatusOK, map[string]any{"available": false, "items": items, "maxBytes": backupMaxBytes})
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
	respondJSON(w, http.StatusOK, map[string]any{"available": true, "items": items, "maxBytes": backupMaxBytes})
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
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="`+job.ID+`.json"`)
	}
	respondJSON(w, http.StatusOK, backupJobResponse(job))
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
	Time string `json:"time"`
	Key  string `json:"key"`
}

func (a *App) handleListBackupUploads(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	column := keyColumnSQL(a.config().DBDriver)
	var cursor backupJobCursor
	hasCursor := false
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		if len(raw) > 256 {
			a.backupError(w, errBackupInvalid)
			return
		}
		data, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || json.Unmarshal(data, &cursor) != nil || !strings.HasPrefix(cursor.Key, backupJobPrefix) || !backupJobIDPattern.MatchString(strings.TrimPrefix(cursor.Key, backupJobPrefix)) {
			a.backupError(w, errBackupInvalid)
			return
		}
		stamp, err := time.Parse(time.RFC3339Nano, cursor.Time)
		if err != nil || stamp.UTC().Format(backupSQLTime) != cursor.Time {
			a.backupError(w, errBackupInvalid)
			return
		}
		hasCursor = true
	}
	// 按任务自身的 createdAt 排序，不用行的 updated_at：进度写入会不停刷新
	// updated_at，拿它排序会让进行中的任务在列表里来回跳，翻页游标也会随
	// 时间漂移，同一任务在两页里重复或漏掉。createdAt 在加密的 value 里，
	// 只能读出来在内存里排；任务行受 30 天保留期约束，数量有界。
	rows, err := a.db.QueryContext(r.Context(), `SELECT `+column+`,value FROM system_settings WHERE `+column+` LIKE ? ORDER BY `+column+` DESC`, backupJobPrefix+"%")
	if err != nil {
		a.backupError(w, err)
		return
	}
	type sealedJob struct{ key, raw string }
	saved := []sealedJob{}
	for rows.Next() {
		var v sealedJob
		if err := rows.Scan(&v.key, &v.raw); err != nil {
			rows.Close()
			a.backupError(w, err)
			return
		}
		saved = append(saved, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		a.backupError(w, err)
		return
	}
	// SQLite 只有一条连接：先读完并关掉游标，再逐行解密，避免解密期间占住
	// 连接阻断业务写入与租约心跳。
	type jobEntry struct {
		key string
		job backupJob
	}
	entries := []jobEntry{}
	for _, v := range saved {
		var job backupJob
		if err := a.backupOpen(v.key, v.raw, &job); err != nil {
			continue
		}
		if v.key != backupJobPrefix+job.ID || !validBackupJob(job) {
			continue
		}
		entries = append(entries, jobEntry{key: v.key, job: job})
	}
	sort.Slice(entries, func(i, j int) bool {
		ti, tj := entries[i].job.CreatedAt, entries[j].job.CreatedAt
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return entries[i].key > entries[j].key
	})
	page := entries
	if hasCursor {
		cutoff, _ := time.Parse(time.RFC3339Nano, cursor.Time)
		filtered := make([]jobEntry, 0, len(entries))
		for _, entry := range entries {
			stamp := entry.job.CreatedAt.UTC()
			if stamp.After(cutoff) || (stamp.Equal(cutoff) && entry.key >= cursor.Key) {
				continue
			}
			filtered = append(filtered, entry)
		}
		page = filtered
	}
	next := ""
	if len(page) > 10 {
		last := page[9]
		data, _ := json.Marshal(backupJobCursor{Time: last.job.CreatedAt.UTC().Format(backupSQLTime), Key: last.key})
		next = base64.RawURLEncoding.EncodeToString(data)
		page = page[:10]
	}
	items := []backupJobView{}
	for _, entry := range page {
		items = append(items, backupJobResponse(entry.job))
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
}
