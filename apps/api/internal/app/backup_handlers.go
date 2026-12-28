package app

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"blue-mail-api/internal/backup/storage"
	"github.com/go-chi/chi/v5"
)

func (a *App) backupError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errBackupResume):
		respondError(w, http.StatusConflict, errBackupResume.Error())
	case errors.Is(err, errBackupRestoreConfiguration):
		a.log.Error("backup request failed", "error", err)
		respondError(w, http.StatusServiceUnavailable, errBackupRestoreConfiguration.Error())
	case errors.Is(err, errBackupRestoreBusy):
		respondError(w, http.StatusConflict, errBackupRestoreBusy.Error())
	case errors.Is(err, errBackupRestoreWorkspaceLimit):
		respondError(w, http.StatusRequestEntityTooLarge, errBackupRestoreWorkspaceLimit.Error())
	case errors.Is(err, errBackupRestoreFinished):
		respondError(w, http.StatusConflict, errBackupRestoreFinished.Error())
	case errors.Is(err, errBackupRestoreSource):
		respondError(w, http.StatusConflict, errBackupRestoreSource.Error())
	case errors.Is(err, storage.ErrRecoveryIndexTimeTie):
		respondError(w, http.StatusConflict, "backup_recovery_point_ambiguous")
	case errors.Is(err, errBackupExecution):
		a.log.Error("backup request failed", "error", err)
		respondError(w, http.StatusServiceUnavailable, errBackupExecution.Error())
	case errors.Is(err, errBackupQueue):
		respondError(w, http.StatusTooManyRequests, errBackupQueue.Error())
	case errors.Is(err, errBackupKey):
		a.log.Error("backup request failed", "error", err)
		respondError(w, http.StatusServiceUnavailable, errBackupKey.Error())
	case errors.Is(err, errBackupConflict):
		respondError(w, http.StatusConflict, errBackupConflict.Error())
	case errors.Is(err, errBackupLimit):
		respondError(w, http.StatusRequestEntityTooLarge, errBackupLimit.Error())
	case errors.Is(err, errBackupMissing):
		respondError(w, http.StatusNotFound, errBackupMissing.Error())
	case errors.Is(err, errBackupJobMissing):
		respondError(w, http.StatusNotFound, errBackupJobMissing.Error())
	case errors.Is(err, errBackupJobActive), errors.Is(err, errBackupRestoreKept), errors.Is(err, errBackupDeleteTarget):
		respondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errBackupDeleteRemote):
		a.log.Error("backup delete failed", "error", err)
		respondError(w, http.StatusBadGateway, errBackupDeleteRemote.Error())
	case errors.Is(err, errBackupInvalid), errors.Is(err, errBackupAuth):
		respondError(w, http.StatusBadRequest, err.Error())
	default:
		a.log.Error("backup request failed", "error", err)
		respondError(w, http.StatusInternalServerError, "backup_store_unavailable")
	}
}

func decodeBackupRequest(r *http.Request, dst any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return errBackupInvalid // Do not echo invalid fields that may contain credentials.
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errBackupInvalid
	}
	return nil
}

func (a *App) handleBackupDestinations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	state, raw, err := a.loadBackupDestinationState(r.Context())
	if err != nil {
		a.backupError(w, err)
		return
	}
	_, keyErr := a.backupCipher()
	response := backupDestinationResponse(state, raw, keyErr == nil)
	var drive backupDriveGuard
	for i, record := range state.Items {
		if record.Config.Type == "drive" {
			response.Items[i].CredentialsSet = drive.accepts(r.Context(), a, record)
		}
	}
	registry, _, registryErr := a.backupRegistry(r.Context())
	if registryErr != nil {
		a.log.Warn("failed to load backup success history; last success timestamps unavailable", "error", registryErr)
	} else {
		for i, record := range state.Items {
			if success, ok := registry.Success[record.Config.ID]; ok && success.Fingerprint == backupTargetFingerprint(record) {
				stamp := success.At
				response.Items[i].LastSuccessAt = &stamp
			}
		}
	}
	respondJSON(w, http.StatusOK, response)
}

func (a *App) handleCreateBackupDestination(w http.ResponseWriter, r *http.Request) {
	a.mutateBackupDestination(w, r, "create")
}

func (a *App) handleUpdateBackupDestination(w http.ResponseWriter, r *http.Request) {
	a.mutateBackupDestination(w, r, "update")
}

func (a *App) handleDeleteBackupDestination(w http.ResponseWriter, r *http.Request) {
	a.mutateBackupDestination(w, r, "delete")
}

func (a *App) mutateBackupDestination(w http.ResponseWriter, r *http.Request, operation string) {
	w.Header().Set("Cache-Control", "no-store")
	if _, err := a.backupCipher(); err != nil {
		a.backupError(w, err)
		return
	}
	var req backupDestinationRequest
	if operation == "delete" {
		var body struct {
			Revision string `json:"revision"`
		}
		if err := decodeBackupRequest(r, &body); err != nil {
			a.backupError(w, err)
			return
		}
		req.Revision = body.Revision
	} else if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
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
	id, index := chi.URLParam(r, "id"), -1
	for i, record := range state.Items {
		if record.Config.ID == id {
			index = i
			break
		}
	}
	if operation != "create" && index == -1 {
		a.backupError(w, errBackupMissing)
		return
	}
	status := http.StatusOK
	if operation == "delete" {
		state.Items = append(state.Items[:index], state.Items[index+1:]...)
	} else {
		var old *backupDestinationRecord
		if operation == "create" {
			id, status = newID("bkd"), http.StatusCreated
		} else {
			old = &state.Items[index]
		}
		policy, err := a.backupNetworkPolicy()
		if err != nil {
			a.backupError(w, err)
			return
		}
		record, err := buildBackupDestinationWithNetworkPolicy(id, req, old, policy)
		if err != nil {
			a.backupError(w, err)
			return
		}
		if old == nil {
			state.Items = append(state.Items, record)
		} else {
			state.Items[index] = record
		}
	}
	if err := a.saveBackupDestinationState(r.Context(), raw, state); err != nil {
		a.backupError(w, err)
		return
	}
	// Clients refetch the list and revision after a mutation. Never echo the
	// request, since it contains credentials, or return persisted ciphertext.
	respondJSON(w, status, map[string]bool{"ok": true})
}
