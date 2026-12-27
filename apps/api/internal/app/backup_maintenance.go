package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"blue-mail-api/internal/backup/maintenancehost"
	"github.com/go-chi/chi/v5"
)

type backupMaintenanceClient interface {
	Plans(context.Context) ([]maintenancehost.Plan, error)
	Submit(context.Context, maintenancehost.Request) (maintenancehost.Status, error)
	Status(context.Context, string) (maintenancehost.Status, error)
}

type backupMaintenanceRequest struct {
	SourceJobID    string `json:"sourceJobId"`
	PlanID         string `json:"planId"`
	TemplateSHA256 string `json:"templateSHA256"`
	RequestID      string `json:"requestId"`
	Password       string `json:"password"`
	TwoFactorCode  string `json:"twoFactorCode,omitempty"`
	Confirm        bool   `json:"confirm"`
}

var backupMaintenancePlanPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
var backupMaintenanceHostIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func (a *App) backupMaintenanceClient() (backupMaintenanceClient, error) {
	socket := a.config().BackupMaintenanceSocket
	if socket == "" || !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || len(socket) > 4096 || strings.IndexFunc(socket, unicode.IsControl) >= 0 {
		return nil, maintenancehost.ErrUnavailable
	}
	a.backupMaintenanceClientMu.Lock()
	defer a.backupMaintenanceClientMu.Unlock()
	if a.backupMaintenanceCached != nil && a.backupMaintenanceSocket == socket {
		return a.backupMaintenanceCached, nil
	}
	var client backupMaintenanceClient
	if a.backupMaintenanceClientFactory != nil {
		client = a.backupMaintenanceClientFactory(socket)
	} else {
		client = maintenancehost.NewClient(socket)
	}
	if client == nil {
		return nil, maintenancehost.ErrUnavailable
	}
	a.backupMaintenanceSocket = socket
	a.backupMaintenanceCached = client
	return client, nil
}

func validBackupMaintenancePlan(plan maintenancehost.Plan) bool {
	digest, err := hex.DecodeString(plan.TemplateSHA256)
	return backupMaintenancePlanPattern.MatchString(plan.ID) && err == nil && len(digest) == 32 && plan.TemplateSHA256 == strings.ToLower(plan.TemplateSHA256) && (plan.Driver == "sqlite" || plan.Driver == "mysql" || plan.Driver == "postgres")
}

func validBackupMaintenancePlans(plans []maintenancehost.Plan) bool {
	if len(plans) > 64 {
		return false
	}
	seen := map[string]bool{}
	for _, plan := range plans {
		if !validBackupMaintenancePlan(plan) || seen[plan.ID] {
			return false
		}
		seen[plan.ID] = true
	}
	return true
}

func (a *App) handleBackupMaintenancePlans(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	items := []maintenancehost.Plan{}
	client, err := a.backupMaintenanceClient()
	if err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		items, err = client.Plans(ctx)
		cancel()
	}
	if err != nil || !validBackupMaintenancePlans(items) {
		respondJSON(w, http.StatusOK, map[string]any{"available": false, "items": []maintenancehost.Plan{}})
		return
	}
	if items == nil {
		items = []maintenancehost.Plan{}
	}
	respondJSON(w, http.StatusOK, map[string]any{"available": true, "items": items})
}

func backupMaintenanceRequestID(actor, nonce string) string {
	digest := sha256.Sum256([]byte(actor + ":" + nonce))
	return hex.EncodeToString(digest[:16])
}

// The preflight DTO deliberately cannot accept administrator credentials.
type backupMaintenanceSelection struct {
	SourceJobID    string `json:"sourceJobId"`
	PlanID         string `json:"planId"`
	TemplateSHA256 string `json:"templateSHA256"`
	RequestID      string `json:"requestId"`
}

func (s backupMaintenanceSelection) valid() bool {
	return backupJobIDPattern.MatchString(s.SourceJobID) && backupMaintenancePlanPattern.MatchString(s.PlanID) && backupRequestPattern.MatchString(s.RequestID) && maintenanceSourceDigest(s.TemplateSHA256)
}

type backupMaintenanceIntent struct {
	client    backupMaintenanceClient
	plan      maintenancehost.Plan
	request   maintenancehost.Request
	sourceRaw string
	created   time.Time
}

// Inspect only authenticated metadata and the read-only approved plan list.
// The host independently verifies staged files and the report during execution.
func (a *App) prepareBackupMaintenance(ctx context.Context, actor string, s backupMaintenanceSelection) (backupMaintenanceIntent, error) {
	var empty backupMaintenanceIntent
	job, raw, err := a.backupReadJob(ctx, s.SourceJobID)
	if err != nil {
		return empty, err
	}
	if job.Kind != "restore" || !job.resultReady() || job.Restore.Manifest == nil || !maintenanceSourceDigest(job.Restore.ReportSHA256) || !maintenanceSourceDigest(job.Artifact.SHA256) {
		return empty, errBackupRestoreSource
	}
	manifest := job.Restore.Manifest
	switch manifest.Driver {
	case "sqlite":
		if manifest.Scope != "online-data" || manifest.Version != 1 {
			return empty, errBackupRestoreSource
		}
	case "postgres", "mysql":
		if manifest.Scope != "online-native-data" || manifest.Version != 2 {
			return empty, errBackupRestoreSource
		}
	default:
		return empty, errBackupRestoreSource
	}
	client, err := a.backupMaintenanceClient()
	if err != nil {
		return empty, maintenancehost.ErrUnavailable
	}
	plans, err := client.Plans(ctx)
	if err != nil || !validBackupMaintenancePlans(plans) {
		return empty, maintenancehost.ErrUnavailable
	}
	for _, plan := range plans {
		if plan.ID != s.PlanID {
			continue
		}
		if plan.TemplateSHA256 != s.TemplateSHA256 {
			return empty, maintenancehost.ErrConflict
		}
		if plan.Driver != manifest.Driver {
			return empty, errBackupRestoreSource
		}
		request := maintenancehost.Request{ID: backupMaintenanceRequestID(actor, s.RequestID), PlanID: plan.ID, TemplateSHA256: plan.TemplateSHA256, WebJob: job.ID, ReportSHA256: job.Restore.ReportSHA256, Actor: actor}
		return backupMaintenanceIntent{client: client, plan: plan, request: request, sourceRaw: raw, created: manifest.Created}, nil
	}
	return empty, maintenancehost.ErrNotFound
}

func (a *App) backupMaintenanceIntentError(w http.ResponseWriter, err error) {
	switch err {
	case maintenancehost.ErrUnavailable, maintenancehost.ErrConflict, maintenancehost.ErrNotFound:
		backupMaintenanceError(w, err)
	default:
		a.backupError(w, err)
	}
}

func (a *App) handleBackupMaintenancePreflight(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var selection backupMaintenanceSelection
	if decodeBackupRequest(r, &selection) != nil || !selection.valid() {
		a.backupError(w, errBackupInvalid)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	intent, err := a.prepareBackupMaintenance(ctx, currentUser(r).ID, selection)
	if err != nil {
		a.backupMaintenanceIntentError(w, err)
		return
	}
	// Save this deterministic ID before submitting, so a lost response can
	// be resolved via GET without a second host operation.
	respondJSON(w, http.StatusOK, map[string]any{"id": intent.request.ID, "sourceJobId": selection.SourceJobID, "archiveCreatedAt": intent.created, "plan": intent.plan, "workspaceVerified": false})
}

func (a *App) handleCreateBackupMaintenanceRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req backupMaintenanceRequest
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	selection := backupMaintenanceSelection{SourceJobID: req.SourceJobID, PlanID: req.PlanID, TemplateSHA256: req.TemplateSHA256, RequestID: req.RequestID}
	if !req.Confirm || !selection.valid() {
		a.backupError(w, errBackupInvalid)
		return
	}
	user := currentUser(r)
	var intent backupMaintenanceIntent
	var prepErr error
	prepare := func() {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		intent, prepErr = a.prepareBackupMaintenance(ctx, user.ID, selection)
	}
	// No host calls while holding database locks. The authenticated source,
	// actor and session must still match after the plan lookup completes.
	check := func(tx *sql.Tx) bool {
		if prepErr != nil {
			a.backupMaintenanceIntentError(w, prepErr)
			return false
		}
		if err := a.backupCASCompare(r.Context(), tx, backupJobPrefix+selection.SourceJobID, intent.sourceRaw); err != nil {
			a.backupError(w, err)
			return false
		}
		return true
	}
	if !a.writeWithBackupReauth(w, r, req.Password, req.TwoFactorCode, prepare, check) {
		return
	}
	req.Password, req.TwoFactorCode = "", ""
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	client, request := intent.client, intent.request
	status, err := client.Submit(ctx, request)
	if err != nil {
		backupMaintenanceError(w, err)
		return
	}
	if !validBackupMaintenanceStatus(status) || status.ID != request.ID || status.PlanID != request.PlanID || status.WebJob != request.WebJob {
		backupMaintenanceError(w, maintenancehost.ErrUnavailable)
		return
	}
	respondJSON(w, http.StatusAccepted, status)
}

func (a *App) handleBackupMaintenanceStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := chi.URLParam(r, "id")
	if !backupMaintenanceHostIDPattern.MatchString(id) {
		a.backupError(w, errBackupInvalid)
		return
	}
	client, err := a.backupMaintenanceClient()
	if err != nil {
		backupMaintenanceError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	status, err := client.Status(ctx, id)
	if err != nil {
		backupMaintenanceError(w, err)
		return
	}
	if !validBackupMaintenanceStatus(status) || status.ID != id {
		backupMaintenanceError(w, maintenancehost.ErrUnavailable)
		return
	}
	respondJSON(w, http.StatusOK, status)
}

func validBackupMaintenanceStatus(status maintenancehost.Status) bool {
	if status.Version != 1 || !backupMaintenanceHostIDPattern.MatchString(status.ID) || !backupMaintenancePlanPattern.MatchString(status.PlanID) || !backupJobIDPattern.MatchString(status.WebJob) || status.CreatedAt.IsZero() || status.UpdatedAt.IsZero() || status.UpdatedAt.Before(status.CreatedAt) || !maintenancehost.ValidProgress(status) {
		return false
	}
	switch status.State {
	case "queued", "preparing", "maintaining", "succeeded", "failed", "needsRecovery":
	default:
		return false
	}
	switch status.Phase {
	case "queued", "preparing", "importing", "maintenance", "completed", "interrupted":
	default:
		return false
	}
	switch status.ErrorCode {
	case "", "unavailable", "source_unavailable", "preparation_failed", "import_failed", "maintenance_failed", "interrupted":
	default:
		return false
	}
	return true
}

func backupMaintenanceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, maintenancehost.ErrConflict):
		respondError(w, http.StatusConflict, "backup_maintenance_conflict")
	case errors.Is(err, maintenancehost.ErrNotFound):
		respondError(w, http.StatusNotFound, "backup_maintenance_not_found")
	default:
		respondError(w, http.StatusServiceUnavailable, "backup_maintenance_unavailable")
	}
}
