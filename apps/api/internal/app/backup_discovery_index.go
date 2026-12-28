package app

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"blue-mail-api/internal/backup/storage"
	"github.com/go-chi/chi/v5"
)

// Export the same offline bundle as the discover CLI. Only encrypted job
// records supply receipt fields and the original physical storage location.
func (a *App) handleBackupDiscoveryIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		a.backupError(w, errBackupInvalid)
		return
	}
	id := q.Get("discoveryEntryId")
	var source string
	var cutoff time.Time
	if q.Has("asOf") {
		source, cutoff, err = parseBackupDiscoveryCutoff(q)
		if err != nil {
			a.backupError(w, err)
			return
		}
	} else if len(q) > 0 && (len(q) != 1 || len(q["discoveryEntryId"]) != 1 || !backupDiscoveryEntryPattern.MatchString(id)) {
		a.backupError(w, errBackupInvalid)
		return
	}
	job, _, err := a.backupReadJob(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		a.backupError(w, err)
		return
	}
	if job.Kind != "discover" || !job.resultReady() {
		a.backupError(w, errBackupConflict)
		return
	}
	var data []byte
	if cutoff.IsZero() {
		data, err = a.backupDiscoveryIndex(r.Context(), job, id)
	} else {
		entry, found, lookupErr := a.backupDiscoveryAt(r.Context(), job, source, cutoff)
		if lookupErr != nil {
			a.backupError(w, lookupErr)
			return
		}
		if !found {
			respondError(w, http.StatusNotFound, "backup_recovery_point_not_found")
			return
		}
		id = discoveryEntryID(entry)
		data, err = a.marshalBackupDiscoveryIndex(job, []storage.RecoveryIndexEntry{entry})
	}
	if err != nil {
		a.backupError(w, err)
		return
	}
	name := job.ID
	if id != "" {
		name += "-" + id
	}
	w.Header().Set("Content-Disposition", "attachment; filename=\""+name+".index.json\"")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(append(data, '\n'))
}

func (a *App) backupDiscoveryIndex(ctx context.Context, job backupJob, entryID string) ([]byte, error) {
	var entries []storage.RecoveryIndexEntry
	if entryID != "" {
		entry, _, err := a.readBackupDiscoveryEntry(ctx, job, entryID)
		if err != nil {
			return nil, err
		}
		entries = []storage.RecoveryIndexEntry{entry}
	} else if job.Discovery.Count > 0 {
		pages, err := a.readBackupDiscoveryPages(ctx, job)
		if err != nil {
			return nil, err
		}
		entries = make([]storage.RecoveryIndexEntry, 0, job.Discovery.Count)
		for _, page := range pages {
			entries = append(entries, page.value.Entries...)
		}
	}
	return a.marshalBackupDiscoveryIndex(job, entries)
}

func (a *App) marshalBackupDiscoveryIndex(job backupJob, entries []storage.RecoveryIndexEntry) ([]byte, error) {
	d := job.Targets[0].Config
	if d.Type == "s3" || d.Type == "webdav" {
		// Network policy is runtime-only and is omitted from persisted jobs.
		policy, err := a.backupNetworkPolicy()
		if err != nil {
			return nil, err
		}
		d.NetworkPolicy = policy
	}
	key, err := a.backupMasterKey()
	if err != nil {
		return nil, err
	}
	defer clear(key)
	data, err := storage.MarshalRecoveryIndexBundle(d, entries, key)
	if err != nil {
		return nil, errBackupRestoreSource
	}
	return data, nil
}
