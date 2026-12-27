package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"blue-mail-api/internal/backup/storage"
)

func TestBackupDeleteRollsBackRegistryWithChildRows(t *testing.T) {
	a, job, _ := partialTransferFixture(t)
	ctx := t.Context()
	dest := job.Results[0].DestinationID
	checkpoint := backupTransferPrefix + job.ID + "." + job.Results[1].DestinationID
	registry, _, err := a.backupRegistry(ctx)
	if err != nil || registry.Success[dest].JobID != job.ID {
		t.Fatal("missing initial success receipt", err)
	}
	calls := 0
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		calls++
		return guard(ctx)
	}
	if _, err := a.db.ExecContext(ctx, "CREATE TRIGGER fail_backup_checkpoint_delete BEFORE DELETE ON system_settings WHEN OLD.key LIKE 'backup.transfer.v1.%' BEGIN SELECT RAISE(ABORT, 'checkpoint deletion failed'); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.deleteBackupUpload(ctx, job.ID); err == nil {
		t.Fatal("expected checkpoint deletion to fail")
	}
	stored, _, err := a.backupReadJob(ctx, job.ID)
	if err != nil || stored.Pruned[dest].State != "deleted" {
		t.Fatal("confirmed remote receipt was lost", err)
	}
	var cp storage.Checkpoint
	if _, err := a.backupRead(ctx, checkpoint, &cp); err != nil || cp.Offset != 1 {
		t.Fatal("checkpoint did not survive failed delete", err)
	}
	after, _, err := a.backupRegistry(ctx)
	if err != nil || after.Success[dest] != registry.Success[dest] {
		t.Fatal("failed delete changed success registry", err)
	}
	if _, err := a.db.ExecContext(ctx, "DROP TRIGGER fail_backup_checkpoint_delete"); err != nil {
		t.Fatal(err)
	}
	if err := a.deleteBackupUpload(ctx, job.ID); err != nil || calls != 1 {
		t.Fatalf("retry: calls=%d err=%v", calls, err)
	}
	after, _, err = a.backupRegistry(ctx)
	if _, exists := after.Success[dest]; err != nil || exists {
		t.Fatal("successful delete left a registry reference", err)
	}
	if _, _, err := a.backupReadJob(ctx, job.ID); !errors.Is(err, errBackupMissing) {
		t.Fatal("task row survived successful retry", err)
	}
}

// clearBackupSuccessForTest seeds history without a latest-success reference.
func (a *App) clearBackupSuccessForTest(ctx context.Context, id string) error {
	registry, raw, err := a.backupRegistry(ctx)
	if err != nil {
		return err
	}
	for destID, success := range registry.Success {
		if success.JobID == id {
			delete(registry.Success, destID)
		}
	}
	return a.backupCAS(ctx, a.db, backupRegistryKey, raw, registry)
}

func TestBackupDeletePreviewAndLocalGuard(t *testing.T) {
	a, job, _ := partialTransferFixture(t)
	ctx := t.Context()
	client := backupLoggedInAdmin(t, a)
	path := "/api/admin/backups/jobs/" + job.ID
	calls := 0
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		calls++
		return guard(ctx)
	}
	preview := func() backupDeletePreview {
		t.Helper()
		r := httptest.NewRequest("GET", path+"/delete/preview", nil)
		r.AddCookie(client.cookie)
		w := httptest.NewRecorder()
		a.Router().ServeHTTP(w, r)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code)
		}
		for _, private := range []string{job.Results[0].ObjectKey, job.Artifact.SHA256, job.Targets[0].Fingerprint, "credentials", "workerToken"} {
			if strings.Contains(w.Body.String(), private) {
				t.Fatal("leaked private metadata")
			}
		}
		var out backupDeletePreview
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if p := preview(); p.Blocked || p.RemoteVerified || p.JobID != job.ID || len(p.Copies) != 1 || p.CandidateBytes != job.Artifact.Bytes || !p.Copies[0].ClearsLastSuccess {
		t.Fatalf("unexpected preview %+v", p)
	}
	_, raw, err := a.backupReadJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	first, second := job.Results[0].DestinationID, job.Results[1].DestinationID
	job.Results[1] = storage.Result{DestinationID: second, State: "succeeded", CompletedAt: job.Results[0].CompletedAt, ObjectKey: "another/private.age"}
	if err := a.backupCAS(ctx, a.db, backupJobPrefix+job.ID, raw, job); err != nil {
		t.Fatal(err)
	}
	_, before, err := a.backupReadJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p := preview(); p.Blocked || len(p.Copies) != 2 || p.CandidateBytes != 2*job.Artifact.Bytes {
		t.Fatal(p)
	}
	// The second destination disappears after confirmation. Do not start
	// remote work or leave a pending receipt for the first destination.
	vault, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	vault.Items = vault.Items[:1]
	if err := a.saveBackupDestinationState(ctx, raw, vault); err != nil {
		t.Fatal(err)
	}
	if got := client.do("DELETE", path, nil, nil); got != 409 {
		t.Fatal(got)
	}
	if p := preview(); !p.Blocked || len(p.Copies) != 2 || p.Copies[1].Action != "blocked" || p.Copies[0].Action != "delete" {
		t.Fatal(p)
	}
	stored, after, err := a.backupReadJob(ctx, job.ID)
	if err != nil || after != before || calls != 0 {
		t.Fatal("mutated on preview or blocked delete", calls, err)
	}
	stored.Pruned = map[string]backupPruned{second: {State: "missing"}, first: {State: "pending", JobID: job.ID}}
	if err := a.backupCAS(ctx, a.db, backupJobPrefix+job.ID, after, stored); err != nil {
		t.Fatal(err)
	}
	if p := preview(); p.Blocked || p.CandidateBytes != job.Artifact.Bytes || !p.Copies[0].Pending || p.Copies[1].Action != "skip" {
		t.Fatal(p)
	}
	if got := client.do("DELETE", path, nil, nil); got != 200 || calls != 1 {
		t.Fatal(got, calls)
	}
	if got := client.do("GET", path+"/delete/preview", nil, nil); got != 404 {
		t.Fatal(got)
	}
}

func TestBackupDeleteRejectsRecreatedJob(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	create := func(dest string) backupJob {
		t.Helper()
		job, err := a.enqueueBackupUpload(ctx, "actor", "delete-recreate-request", entry.ID, []string{dest})
		if err != nil {
			t.Fatal(err)
		}
		if err := a.cancelBackupUpload(ctx, job.ID); err != nil {
			t.Fatal(err)
		}
		planned, _, err := a.planBackupDeletion(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		return planned
	}
	first := create(records[0].Config.ID)
	if err := a.deleteBackupUpload(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	second := create(records[1].Config.ID)
	if second.ID != first.ID {
		t.Fatal("request did not reuse job ID")
	}
	if err := a.deleteBackupJobRecord(ctx, first); !errors.Is(err, errBackupConflict) {
		t.Fatal("stale cleanup", err)
	}
	stored, _, err := a.backupReadJob(ctx, second.ID)
	if err != nil || stored.RequestFingerprint != second.RequestFingerprint {
		t.Fatal("replacement lost", err)
	}
}

func TestBackupDeleteRejectsCompletedResume(t *testing.T) {
	a, job, revision := partialTransferFixture(t)
	ctx := t.Context()
	if _, err := a.resumeBackupUpload(ctx, job.ID, "actor", revision); err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal("claim", err)
	}
	if err := a.finishBackupUpload(ctx, *lease, nil, "upload_failed"); err != nil {
		t.Fatal(err)
	}
	a.backupDeleteRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials, func(context.Context) error) error {
		t.Fatal("stale request started remote deletion")
		return nil
	}
	if err := a.deleteBackupJobObject(ctx, job, job.Results[0]); !errors.Is(err, errBackupConflict) {
		t.Fatal("stale delete", err)
	}
	stored, _, err := a.backupReadJob(ctx, job.ID)
	if err != nil || len(stored.Pruned) != 0 || !canResumeBackupUpload(stored) {
		t.Fatal("stale request changed resumed job", err)
	}
}

func TestBackupDeleteRechecksDestinationAfterReadback(t *testing.T) {
	a, job, _ := partialTransferFixture(t)
	ctx := t.Context()
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		vault, raw, err := a.loadBackupDestinationState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		vault.Items = vault.Items[1:]
		if err := a.saveBackupDestinationState(ctx, raw, vault); err != nil {
			t.Fatal(err)
		}
		return guard(ctx)
	}
	if err := a.deleteBackupUpload(ctx, job.ID); !errors.Is(err, errBackupDeleteTarget) {
		t.Fatal("changed destination", err)
	}
	stored, _, err := a.backupReadJob(ctx, job.ID)
	if err != nil || stored.Pruned[job.Results[0].DestinationID].State != "pending" {
		t.Fatal("lost pending receipt", err)
	}
}
