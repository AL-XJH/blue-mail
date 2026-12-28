package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/storage"
)

func backupJobFixture(t testing.TB, a *App) (catalog.Entry, []backupDestinationRecord, []byte) {
	t.Helper()
	a.config().BackupSecretKey = backupTestKey
	a.config().BackupArtifactDir = t.TempDir()
	key, err := a.backupMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("age-encryption.org/v1\nsynthetic job fixture, not a real mailbox")
	file := filepath.Join(t.TempDir(), "fixture.age")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(data)
	entry, err := catalog.Publish(t.Context(), a.config().BackupArtifactDir, file, hex.EncodeToString(hash[:]), key, backupMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	records := []backupDestinationRecord{}
	for _, kind := range []string{"s3", "webdav"} {
		record, err := buildBackupDestination("bkd_"+kind, backupTestRequest(kind, kind, "0"), nil)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	_, raw, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.saveBackupDestinationState(t.Context(), raw, backupDestinationState{Version: 1, Items: records}); err != nil {
		t.Fatal(err)
	}
	return entry, records, data
}

func assertBackupUploadDatabaseContract(t *testing.T, a *App) {
	t.Helper()
	entry, records, _ := backupJobFixture(t, a)
	job, err := a.enqueueBackupUpload(t.Context(), "contract-actor", "contract-queue-request-001", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil || lease.ID != job.ID {
		t.Fatal("cross-database claim failed", err)
	}
	now := a.now().UTC()
	results := []storage.Result{{DestinationID: records[0].Config.ID, State: "succeeded", CompletedAt: &now, ObjectKey: "synthetic/fixture.age"}}
	if err := a.finishBackupUpload(t.Context(), *lease, results, ""); err != nil {
		t.Fatal("cross-database finish failed", err)
	}
	stored, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || stored.Status != "succeeded" {
		t.Fatal("cross-database job state not persisted", err)
	}
	registry, _, err := a.backupRegistry(t.Context())
	if err != nil || registry.Active != nil || registry.Success[records[0].Config.ID].JobID != job.ID {
		t.Fatal("cross-database result registry incorrect", err)
	}
}

func TestBackupUploadSQLiteDatabaseContract(t *testing.T) {
	assertBackupUploadDatabaseContract(t, newTestApp(t))
}

func TestBackupClaimRecoversStalePendingReferences(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	queue := func(request string) backupJob {
		t.Helper()
		job, err := a.enqueueBackupUpload(ctx, "actor", request, entry.ID, []string{records[0].Config.ID})
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	head := queue("synthetic-queue-missing")
	terminal := queue("synthetic-queue-terminal")
	next := queue("synthetic-queue-next")
	_, before, err := a.backupRegistry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := backupJobPrefix + head.ID
	if _, err := a.db.Exec("UPDATE system_settings SET value='unreadable' WHERE key=?", key); err != nil {
		t.Fatal(err)
	}
	if lease, err := a.claimBackupUpload(ctx); lease != nil || !errors.Is(err, errBackupKey) {
		t.Fatal("unreadable job must not be discarded", lease, err)
	}
	if _, after, err := a.backupRegistry(ctx); err != nil || before != after {
		t.Fatal("registry changed on decryption failure", err)
	}
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", key); err != nil {
		t.Fatal(err)
	}
	job, raw, err := a.backupReadJob(ctx, terminal.ID)
	if err != nil {
		t.Fatal(err)
	}
	job.Status, job.Phase = "interrupted", "completed"
	if err := a.backupCAS(ctx, a.db, backupJobPrefix+job.ID, raw, job); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if lease, err := a.claimBackupUpload(ctx); err != nil || lease != nil {
			t.Fatal("stale reference blocked queue or replayed work", lease, err)
		}
	}
	if lease, err := a.claimBackupUpload(ctx); err != nil || lease == nil || lease.ID != next.ID {
		t.Fatal("next job not claimed", lease, err)
	}
	if stored, _, err := a.backupReadJob(ctx, terminal.ID); err != nil || stored.Status != "interrupted" {
		t.Fatal("terminal job changed", err)
	}
}

func TestBackupUploadCancelAfterCompletionIsIdempotent(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
	job, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-cancel-terminal", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	if err := a.finishBackupUpload(t.Context(), *lease, nil, "upload_failed"); err != nil {
		t.Fatal(err)
	}
	before, raw, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.cancelBackupUpload(t.Context(), job.ID); err != nil {
			t.Fatal("completion race returned a false configuration conflict", err)
		}
	}
	after, updated, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || raw != updated || before.Status != "failed" || after.Status != "failed" || after.CancelRequested {
		t.Fatal("late cancel rewrote a terminal result", err)
	}
}

func TestBackupUploadShutdownPersistsInterruptedWithoutReplay(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
	job, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-shutdown-001", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	a.backupUploadFile = func(ctx context.Context, _ *os.File, _ string, _ storage.Config, _ storage.Options, _ func(string) (storage.Credentials, error)) (storage.Report, error) {
		close(started)
		<-ctx.Done()
		return storage.Report{}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { a.runBackupUpload(ctx, *lease); close(done) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown failed to cancel upload")
	}
	stored, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || stored.Status != "interrupted" || stored.ErrorCode != "server_shutdown" {
		t.Fatal("shutdown lost its terminal state", stored.Status, stored.ErrorCode, err)
	}
	if lease, err := a.claimBackupUpload(t.Context()); err != nil || lease != nil {
		t.Fatal("uncertain remote upload automatically replayed", err)
	}
}

func TestBackupUploadRejectsArtifactModifiedAfterPublication(t *testing.T) {
	a := newTestApp(t)
	entry, records, data := backupJobFixture(t, a)
	job, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-tampered-001", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1 // Same size and format prefix: the actual hash must catch it.
	if err := os.WriteFile(filepath.Join(a.config().BackupArtifactDir, entry.ID+".age"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	a.backupUploadFile = storage.UploadFile // Real preflight, not a mocked success.
	a.runBackupUpload(t.Context(), *lease)
	stored, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || stored.Status != "failed" || len(stored.Results) != 1 || stored.Results[0].Attempts != 0 || stored.Results[0].ObjectKey != "" {
		t.Fatal("modified bytes reached a remote attempt or became successful", err)
	}
	registry, _, err := a.backupRegistry(t.Context())
	if err != nil || len(registry.Success) != 0 {
		t.Fatal("tampered artifact updated last-success state", err)
	}
}

func TestBackupUploadQueuePartialResultsIdempotencyAndRedaction(t *testing.T) {
	a := newTestApp(t)
	entry, records, data := backupJobFixture(t, a)
	job, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-request-0001", entry.ID, []string{records[0].Config.ID, records[1].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-request-0001", entry.ID, []string{records[1].Config.ID, records[0].Config.ID})
	if err != nil || duplicate.ID != job.ID {
		t.Fatal("retry created a second job", err)
	}
	if _, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-request-0001", entry.ID, []string{records[0].Config.ID}); !errors.Is(err, errBackupConflict) {
		t.Fatal("idempotency token reused with a different request")
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal("claim failed", err)
	}
	other := cloneTestApp(a)
	if second, err := other.claimBackupUpload(t.Context()); err != nil || second != nil {
		t.Fatal("second instance claimed active work", err)
	}
	a.backupUploadFile = func(ctx context.Context, file *os.File, receipt string, cfg storage.Config, opts storage.Options, resolve func(string) (storage.Credentials, error)) (storage.Report, error) {
		got, err := io.ReadAll(file)
		if err != nil || !bytes.Equal(got, data) || receipt != entry.SHA256 {
			t.Error("wrong pinned artifact")
		}
		if a.db.Stats().InUse != 0 {
			t.Error("upload held a database connection")
		}
		now := a.now().UTC()
		report := storage.Report{SHA256: receipt, Bytes: int64(len(data)), Destinations: []storage.Result{}}
		for _, d := range cfg.Destinations {
			c, err := resolve(d.ID)
			if err != nil {
				t.Fatal(err)
			}
			result := storage.Result{DestinationID: d.ID, State: "failed", Attempts: 1, ErrorCode: "access_denied"}
			if d.Type == "s3" {
				if c.SecretAccessKey != "s3-synthetic-secret" {
					t.Error("S3 credentials crossed targets")
				}
				result.State, result.ErrorCode, result.ObjectKey, result.CompletedAt = "succeeded", "", "s3/fixture.age", &now
			} else if c.Password != "webdav-synthetic-password" {
				t.Error("DAV credentials crossed targets")
			}
			report.Destinations = append(report.Destinations, result)
		}
		return report, storage.ErrPartialFailure
	}
	a.runBackupUpload(t.Context(), *lease)
	finished, raw, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || finished.Status != "partial" || len(finished.Results) != 2 {
		t.Fatalf("partial results lost: %#v %v", finished, err)
	}
	if strings.Contains(raw, "synthetic-secret") || strings.Contains(raw, "example.invalid") {
		t.Fatal("job row not encrypted")
	}
	encoded := jsonEncode(backupJobResponse(finished))
	for _, s := range []string{"synthetic-secret", "synthetic-password", "fingerprint", "workerToken", lease.Token} {
		if strings.Contains(encoded, s) {
			t.Fatal("private job fields leaked")
		}
	}
	registry, _, err := a.backupRegistry(t.Context())
	if err != nil || registry.Active != nil || len(registry.Success) != 1 || registry.Success["bkd_s3"].At.IsZero() {
		t.Fatal("incorrect independent last-success state", err)
	}
	client := backupLoggedInAdmin(t, a)
	list := backupList(t, client)
	for _, d := range list.Items {
		if (d.ID == "bkd_s3") != (d.LastSuccessAt != nil) {
			t.Fatal("failed destination received a last-success timestamp")
		}
	}
}

func TestBackupUploadCancelAndMailboxAPIRemainsResponsive(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
	job, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-running-0001", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	finished := make(chan struct{})
	a.backupUploadFile = func(ctx context.Context, _ *os.File, _ string, _ storage.Config, _ storage.Options, _ func(string) (storage.Credentials, error)) (storage.Report, error) {
		close(started)
		<-ctx.Done()
		return storage.Report{}, ctx.Err()
	}
	go func() { defer close(finished); a.runBackupUpload(t.Context(), *lease) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not start")
	}
	if a.db.Stats().InUse != 0 {
		t.Fatal("slow upload occupied SQLite connection")
	}
	// Real authenticated HTTP calls while the upload is blocked on network.
	client := backupLoggedInAdmin(t, a)
	var body map[string]any
	if code := client.do("GET", "/api/me", nil, &body); code != http.StatusOK {
		t.Fatalf("mail user request blocked: %d", code)
	}
	if code := client.do("POST", "/api/admin/backups/jobs/"+job.ID+"/cancel", nil, &body); code != http.StatusAccepted {
		t.Fatalf("cancel code=%d", code)
	}
	select {
	case <-finished:
	case <-time.After(4 * time.Second):
		t.Fatal("cancel failed to abort active upload")
	}
	value, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || value.Status != "cancelled" {
		t.Fatal("cancel status not persisted", err)
	}
	queued, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-queued-0002", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.cancelBackupUpload(t.Context(), queued.ID); err != nil {
		t.Fatal(err)
	}
	registry, _, err := a.backupRegistry(t.Context())
	if err != nil || len(registry.Pending) != 0 {
		t.Fatal("cancelled queued work remained pending")
	}
}

func TestBackupUploadChangedDestinationAndExpiredLease(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
	job, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-changed-0001", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	state, raw, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	state.Items[0].Config.S3.Endpoint = "https://changed.example.invalid"
	if err := a.saveBackupDestinationState(t.Context(), raw, state); err != nil {
		t.Fatal(err)
	}
	a.backupUploadFile = func(context.Context, *os.File, string, storage.Config, storage.Options, func(string) (storage.Credentials, error)) (storage.Report, error) {
		t.Error("changed destination uploaded with stale credentials")
		return storage.Report{}, errors.New("unexpected")
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	a.runBackupUpload(t.Context(), *lease)
	value, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || value.Status != "failed" || value.Results[0].ErrorCode != "destination_changed" {
		t.Fatal("changed target not fenced")
	}
	job, err = a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-expired-0002", entry.ID, []string{records[1].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err = a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	registry, registryRaw, err := a.backupRegistry(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	registry.Active.Until = a.now().Add(-time.Second)
	if err := a.backupCAS(t.Context(), a.db, backupRegistryKey, registryRaw, registry); err != nil {
		t.Fatal(err)
	}
	if next, err := a.claimBackupUpload(t.Context()); err != nil || next != nil {
		t.Fatal("uncertain expired task replayed")
	}
	value, _, err = a.backupReadJob(t.Context(), job.ID)
	if err != nil || value.Status != "interrupted" {
		t.Fatal("expired upload not marked uncertain")
	}
	if err := a.finishBackupUpload(t.Context(), *lease, nil, ""); !errors.Is(err, errBackupConflict) {
		t.Fatal("stale worker could overwrite recovered job")
	}
}

func TestBackupUploadHTTPDeleteTerminalJob(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	var response backupJobView
	_, vaultRaw, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"artifactId": entry.ID, "destinationIds": []string{records[0].Config.ID}, "requestId": "synthetic-delete-0001", "destinationsRevision": backupRevision(vaultRaw)}
	if code := client.do("POST", "/api/admin/backups/jobs", payload, &response); code != http.StatusAccepted {
		t.Fatalf("enqueue code=%d", code)
	}
	if code := client.do("DELETE", "/api/admin/backups/jobs/"+response.ID, nil, nil); code != http.StatusConflict {
		t.Fatalf("queued delete code=%d", code)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil || lease.ID != response.ID {
		t.Fatalf("claim lease=%v err=%v", lease, err)
	}
	now := a.now().UTC()
	object := "synthetic/delete.age"
	if err := a.finishBackupUpload(t.Context(), *lease, []storage.Result{{DestinationID: records[0].Config.ID, State: "succeeded", CompletedAt: &now, ObjectKey: object, Attempts: 1}}, ""); err != nil {
		t.Fatal(err)
	}
	removed := 0
	a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
		t.Error("manual delete read the object back twice")
		return nil
	}
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, got, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		if got != object {
			t.Errorf("deleted object=%q", got)
		}
		if err := guard(ctx); err != nil {
			return err
		}
		removed++
		return nil
	}
	if code := client.do("DELETE", "/api/admin/backups/jobs/"+response.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete code=%d", code)
	}
	if removed != 1 {
		t.Fatalf("remote work removed=%d", removed)
	}
	if code := client.do("GET", "/api/admin/backups/jobs/"+response.ID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("deleted job still visible code=%d", code)
	}
	registry, _, err := a.backupRegistry(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if success, ok := registry.Success[records[0].Config.ID]; ok && success.JobID == response.ID {
		t.Fatal("deleted job still reported as last success")
	}
}

func TestBackupUploadHTTPDeleteKeepsRecordWhenRemoteDeleteFails(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	var response backupJobView
	_, vaultRaw, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"artifactId": entry.ID, "destinationIds": []string{records[0].Config.ID}, "requestId": "synthetic-delete-0002", "destinationsRevision": backupRevision(vaultRaw)}
	if code := client.do("POST", "/api/admin/backups/jobs", payload, &response); code != http.StatusAccepted {
		t.Fatalf("enqueue code=%d", code)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatalf("claim lease=%v err=%v", lease, err)
	}
	now := a.now().UTC()
	if err := a.finishBackupUpload(t.Context(), *lease, []storage.Result{{DestinationID: records[0].Config.ID, State: "succeeded", CompletedAt: &now, ObjectKey: "synthetic/delete-kept.age", Attempts: 1}}, ""); err != nil {
		t.Fatal(err)
	}
	a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
		return nil
	}
	a.backupDeleteRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials, func(context.Context) error) error {
		return errors.New("synthetic remote delete failure")
	}
	if code := client.do("DELETE", "/api/admin/backups/jobs/"+response.ID, nil, nil); code != http.StatusBadGateway {
		t.Fatalf("failed remote delete code=%d", code)
	}
	job, _, err := a.backupReadJob(t.Context(), response.ID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Pruned[records[0].Config.ID].State != "pending" {
		t.Fatalf("failed delete lost its pending receipt: %+v", job.Pruned)
	}
}

func TestBackupJobReportDownload(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	job, err := a.enqueueBackupUpload(t.Context(), "report-actor", "report-download-001", entry.ID, []string{records[0].Config.ID, records[1].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	read := func(query, disposition string) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, client.server.URL+"/api/admin/backups/jobs/"+job.ID+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(client.cookie)
		res, err := client.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" ||
			res.Header.Get("Content-Disposition") != disposition || res.Header.Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("unexpected report response for query %q, status %d", query, res.StatusCode)
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	detail := read("", "")
	report := read("?download=1", `attachment; filename="`+job.ID+`.json"`)
	if bytes.Count(detail, []byte("\n")) != 1 || !bytes.Contains(report, []byte("\n  \"locations\": [\n    {")) {
		t.Fatal("expected compact job details and indented download locations")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, report); err != nil || !bytes.Equal(compact.Bytes(), bytes.TrimSpace(detail)) {
		t.Fatal("download must match the redacted job details")
	}
}

func TestBackupUploadHTTPQueueHistoryAndLimits(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	var response backupJobView
	_, vaultRaw, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	lastID := ""
	for i := range 23 {
		payload := map[string]any{"artifactId": entry.ID, "destinationIds": []string{records[0].Config.ID}, "requestId": fmt.Sprintf("synthetic-page-%04d", i), "destinationsRevision": backupRevision(vaultRaw)}
		if code := client.do("POST", "/api/admin/backups/jobs", payload, &response); code != http.StatusAccepted {
			t.Fatalf("enqueue code=%d", code)
		}
		lastID = response.ID
		if err := a.cancelBackupUpload(t.Context(), response.ID); err != nil {
			t.Fatal(err)
		}
	}
	var page struct {
		Items      []backupJobView `json:"items"`
		NextCursor string          `json:"nextCursor"`
	}
	if code := client.do("GET", "/api/admin/backups/jobs", nil, &page); code != http.StatusOK || len(page.Items) != 10 || page.NextCursor == "" {
		t.Fatal("history first page invalid")
	}
	if page.Items[0].ID != lastID {
		t.Fatalf("history is not newest first: got %s want %s", page.Items[0].ID, lastID)
	}
	for i := 1; i < len(page.Items); i++ {
		if page.Items[i].CreatedAt.After(page.Items[i-1].CreatedAt) {
			t.Fatal("history is not ordered by createdAt desc")
		}
	}
	seen := map[string]bool{}
	for _, job := range page.Items {
		seen[job.ID] = true
	}
	if code := client.do("GET", "/api/admin/backups/jobs?cursor="+page.NextCursor, nil, &page); code != http.StatusOK || len(page.Items) != 10 || page.NextCursor == "" {
		t.Fatal("history second page invalid")
	}
	for _, job := range page.Items {
		if seen[job.ID] {
			t.Fatal("pagination repeated a job")
		}
		seen[job.ID] = true
	}
	if code := client.do("GET", "/api/admin/backups/jobs?cursor="+page.NextCursor, nil, &page); code != http.StatusOK || len(page.Items) != 3 || page.NextCursor != "" {
		t.Fatal("history last page invalid")
	}
	for _, job := range page.Items {
		if seen[job.ID] {
			t.Fatal("pagination repeated a job")
		}
	}
	for i := range 16 {
		if _, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", fmt.Sprintf("synthetic-limit-%04d", i), entry.ID, []string{records[0].Config.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.enqueueBackupUpload(t.Context(), "synthetic-actor", "synthetic-limit-over", entry.ID, []string{records[0].Config.ID}); !errors.Is(err, errBackupQueue) {
		t.Fatal("queue limit not enforced")
	}
}

func TestBackupHistoryUnavailableWithWrongKey(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
	job, err := a.enqueueBackupUpload(t.Context(), "history-admin", "synthetic-history-key", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	client := backupLoggedInAdmin(t, a)
	for _, key := range []string{"", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="} {
		a.config().BackupSecretKey = key
		if code := client.do("GET", "/api/admin/backups/jobs", nil, nil); code != http.StatusServiceUnavailable {
			t.Errorf("unreadable history returned %d, want 503", code)
		}
	}
	a.config().BackupSecretKey = backupTestKey
	var page struct{ Items []backupJobView }
	if code := client.do("GET", "/api/admin/backups/jobs", nil, &page); code != http.StatusOK || len(page.Items) != 1 || page.Items[0].ID != job.ID {
		t.Fatalf("restored key: status=%d items=%d", code, len(page.Items))
	}
}

func TestBackupHistoryCombinedFilters(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	stamp := a.now().UTC()
	dest := records[0].Config.ID
	source := "bkj_" + strings.Repeat("a", 32)
	for i := range 15 {
		job := backupJob{Version: 1, ID: fmt.Sprintf("bkj_%032x", i), Artifact: entry, CreatedAt: stamp, Status: "failed", Targets: []backupTarget{{ID: dest}}}
		switch i {
		case 14:
			job.Kind = "restore"
			job.Phase = "completed"
			job.Restore = &backupRestoreState{SourceJobID: source, DestinationID: dest}
		case 13:
			job.Targets[0].ID = records[1].Config.ID
		case 12:
			job.Status = "cancelled"
		case 11:
			job.Transfers = map[string]backupTransferProgress{dest: {}}
		}
		if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+job.ID, "", job); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/admin/backups/jobs?"
	get := func(query string, want ...int) string {
		t.Helper()
		var page struct {
			Items      []backupJobView
			NextCursor string
		}
		if code := client.do("GET", path+query, nil, &page); code != 200 || len(page.Items) != len(want) {
			t.Fatalf("%s: status=%d count=%d want=%d", query, code, len(page.Items), len(want))
		}
		for i, n := range want {
			if page.Items[i].ID != fmt.Sprintf("bkj_%032x", n) {
				t.Fatalf("%s item %d got %s want %d", query, i, page.Items[i].ID, n)
			}
		}
		return page.NextCursor
	}
	q := "kind=upload&status=failed&canResume=false&destinationId=" + dest
	cursor := get(q, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1)
	if cursor == "" || get(q+"&cursor="+cursor, 0) != "" {
		t.Fatal("invalid filtered cursor")
	}
	get("canResume=true", 11)
	get("sourceJobId="+source, 14)
	get("kind=discover")
	for _, bad := range []string{"kind=invalid", "status=unknown", "canResume=yes", "sourceJobId=bad", "destinationId=a/b"} {
		if code := client.do("GET", path+bad, nil, nil); code != 400 {
			t.Fatalf("%s status=%d", bad, code)
		}
	}
}

func TestBackupListingsReportSkippedRecords(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	ctx := t.Context()
	job, err := a.enqueueBackupUpload(ctx, "admin", "synthetic-skipped-job", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	badDescriptor := "bac_" + strings.Repeat("f", 32) + ".json"
	if err := os.WriteFile(filepath.Join(a.config().BackupArtifactDir, badDescriptor), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	// A valid ciphertext under the wrong job ID must also count as skipped.
	if err := a.backupCAS(ctx, a.db, backupJobPrefix+"bkj_"+strings.Repeat("e", 32), "", job); err != nil {
		t.Fatal(err)
	}
	column := keyColumnSQL(a.config().DBDriver)
	if _, err := a.db.Exec("INSERT INTO system_settings("+column+",value,updated_at) VALUES(?,?,?)", backupJobPrefix+"bkj_"+strings.Repeat("f", 32), "bad", a.now().UTC().Format(backupSQLTime)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path           string
		count, skipped int
		id             string
	}{{"artifacts", 1, 1, entry.ID}, {"jobs", 1, 2, job.ID}, {"jobs?kind=restore", 0, 2, ""}} {
		var out struct {
			Items        []struct{ ID string }
			SkippedCount int
		}
		if code := client.do("GET", "/api/admin/backups/"+tc.path, nil, &out); code != 200 || len(out.Items) != tc.count || out.SkippedCount != tc.skipped || tc.count > 0 && out.Items[0].ID != tc.id {
			t.Fatalf("%s status=%d response=%+v", tc.path, code, out)
		}
	}
}

func TestBackupHistoryArchiveFiltersAndCounts(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	entry, _, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for i := -1; i <= 12; i++ {
		job := backupJob{Version: 1, ID: fmt.Sprintf("bkj_%032x", i+1), Artifact: entry, CreatedAt: day.Add(time.Duration(i) * time.Nanosecond), Status: "succeeded"}
		if i == 10 {
			job.CreatedAt = day.Add(24*time.Hour - time.Nanosecond)
		}
		if i == 11 {
			job.CreatedAt = day.Add(24 * time.Hour)
		}
		if i == 12 {
			job.Artifact.ID = "bac_" + strings.Repeat("f", 32)
			job.Artifact.SHA256 = strings.Repeat("d", 64)
		}
		if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+job.ID, "", job); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/admin/backups/jobs?"
	get := func(query string, count, total int) string {
		t.Helper()
		var page struct {
			Items      []backupJobView
			NextCursor string
			Total      int
		}
		if status := client.do("GET", path+query, nil, &page); status != 200 || len(page.Items) != count || page.Total != total {
			t.Fatalf("%s status=%d count=%d total=%d", query, status, len(page.Items), page.Total)
		}
		return page.NextCursor
	}
	q := "from=2026-01-02&to=2026-01-02&sha256=" + strings.ToUpper(entry.SHA256)
	cursor := get(q, 10, 11)
	if cursor == "" || get(q+"&cursor="+cursor, 1, 11) != "" {
		t.Fatal("pagination")
	}
	equivalent := url.Values{
		"from":   {"2026-01-02T01:00:00+01:00"},
		"to":     {"2026-01-03T00:59:59.999999999+01:00"},
		"sha256": {entry.SHA256},
		"cursor": {cursor},
	}
	get(equivalent.Encode(), 1, 11)
	get("artifactId="+entry.ID, 10, 13)
	get("artifactId="+entry.ID+"&sha256="+strings.Repeat("d", 64), 0, 0)
	get("from=2026-01-02T01:00:00%2B01:00&to=2026-01-02T00:00:00.000000001Z", 2, 2)
	get("from=2026-01-02T00:00:00.0000000010Z&to=2026-01-02T00:00:00.00000000100Z", 1, 1)
	for _, q := range []string{"sha256=bad", "artifactId=bad", "from=2026-02-29", "from=2026-01-03&to=2026-01-02", "from=yesterday", "to=bad", "sha256=&sha256=", "from=%ff",
		"from=" + url.QueryEscape("2026-01-02T0:00:00Z"),
		"from=2026-01-02T00:00:00.0000000011Z",
		"to=" + url.QueryEscape("2026-01-02T00:00:00,5Z"),
		"to=" + url.QueryEscape("2026-01-02T00:00:00+00:60"),
	} {
		if status := client.do("GET", path+q, nil, nil); status != 400 {
			t.Errorf("%s status=%d", q, status)
		}
	}
}

// Fail only the job lookup. Registry reads and writes still reach SQLite,
// so an erroneous release of the lease would actually commit.
type backupReadFaultConnector struct {
	adminCountingConnector
	key   string
	fault error
}

func (c backupReadFaultConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.adminCountingConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &backupReadFaultConn{conn, c.key, c.fault}, nil
}

type backupReadFaultConn struct {
	driver.Conn
	key   string
	fault error
}

func (c *backupReadFaultConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if len(args) == 1 && args[0].Value == c.key {
		return nil, c.fault
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func TestBackupExpiredLeaseRetriesJobReadFailure(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	job, err := a.enqueueBackupUpload(ctx, "actor", "synthetic-queue-read-failure", entry.ID, []string{records[0].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal("claim", err)
	}
	a.setNow(func() time.Time { return lease.Until.Add(time.Second) })
	_, before, err := a.backupRegistry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fault := errors.New("temporary storage failure")
	instance := cloneTestApp(a)
	instance.db = sql.OpenDB(backupReadFaultConnector{adminCountingConnector{a.db.Driver(), sqliteDSN(a.config().DBPath), &adminSQLCounts{}}, backupJobPrefix + job.ID, fault})
	defer instance.db.Close()
	instance.setNow(func() time.Time { return lease.Until.Add(time.Second) })
	next, claimErr := instance.claimBackupUpload(ctx)
	registry, after, err := a.backupRegistry(ctx)
	if err != nil || next != nil || !errors.Is(claimErr, fault) || registry.Active == nil || before != after {
		t.Fatalf("claim error=%v registry changed=%t read error=%v", claimErr, before != after, err)
	}
	if next, err := a.claimBackupUpload(ctx); err != nil || next != nil {
		t.Fatal("retry replayed stale job", err)
	}
	stored, _, err := a.backupReadJob(ctx, job.ID)
	if err != nil || stored.Status != "interrupted" || stored.WorkerToken != "" || stored.ErrorCode != "lease_expired" {
		t.Fatal("running job orphaned", stored.Status, err)
	}
	registry, _, err = a.backupRegistry(ctx)
	if err != nil || registry.Active != nil {
		t.Fatal("lease not released", err)
	}
}

func TestBackupExpiredLeaseReleasesUnrecoverableJob(t *testing.T) {
	for _, mode := range []string{"missing", "corrupt"} {
		t.Run(mode, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			entry, records, _ := backupJobFixture(t, a)
			queue := func(request string) backupJob {
				t.Helper()
				job, err := a.enqueueBackupUpload(ctx, "actor", request, entry.ID, []string{records[0].Config.ID})
				if err != nil {
					t.Fatal(err)
				}
				return job
			}
			first := queue("expired-unreadable-head")
			next := queue("expired-readable-next")
			lease, err := a.claimBackupUpload(ctx)
			if err != nil || lease == nil || lease.ID != first.ID {
				t.Fatal("claim", err)
			}
			a.setNow(func() time.Time { return lease.Until })
			query := "DELETE FROM system_settings WHERE key=?"
			if mode == "corrupt" {
				query = "UPDATE system_settings SET value='corrupt' WHERE key=?"
			}
			if _, err := a.db.Exec(query, backupJobPrefix+first.ID); err != nil {
				t.Fatal(err)
			}
			if got, err := a.claimBackupUpload(ctx); err != nil || got != nil {
				t.Fatal("recovery", err)
			}
			if got, err := a.claimBackupUpload(ctx); err != nil || got == nil || got.ID != next.ID {
				t.Fatal("next job blocked", err)
			}
			if mode == "corrupt" {
				if _, _, err := a.backupReadJob(ctx, first.ID); !errors.Is(err, errBackupKey) {
					t.Fatal("corrupt row was discarded", err)
				}
			}
		})
	}
}

func TestBackupWorkerChecksClaimBeforeDispatch(t *testing.T) {
	for _, scenario := range []string{"cancelled", "expired", "recovered"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			entry, records, _ := backupJobFixture(t, a)
			job, err := a.enqueueBackupUpload(ctx, "actor", "delayed-worker-request", entry.ID, []string{records[1].Config.ID})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(ctx)
			if err != nil || lease == nil {
				t.Fatal("claim", err)
			}
			want := "cancelled"
			if scenario == "cancelled" {
				if err := a.cancelBackupUpload(ctx, job.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				a.setNow(func() time.Time { return lease.Until })
				want = "running"
				if scenario == "recovered" {
					if next, err := a.claimBackupUpload(ctx); err != nil || next != nil {
						t.Fatal("recover", err)
					}
					want = "interrupted"
				}
			}
			a.backupUploadFile = func(context.Context, *os.File, string, storage.Config, storage.Options, func(string) (storage.Credentials, error)) (storage.Report, error) {
				t.Error("delayed worker started a remote transfer")
				return storage.Report{}, storage.ErrPartialFailure
			}
			a.runBackupUpload(ctx, *lease)
			stored, _, err := a.backupReadJob(ctx, job.ID)
			if err != nil || stored.Status != want || len(stored.Results) != 0 {
				t.Fatal("unexpected job result", stored.Status, err)
			}
			registry, _, err := a.backupRegistry(ctx)
			if err != nil || (registry.Active != nil) != (scenario == "expired") {
				t.Fatal("unexpected active lease", err)
			}
		})
	}
}

func TestBackupCancelRetryPinsAttempt(t *testing.T) {
	for _, scenario := range []string{"claimed", "resumed", "recreated"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			entry, records, _ := backupJobFixture(t, a)
			const request = "cancel-across-attempts"
			enqueue := func(dest string) backupJob {
				t.Helper()
				job, err := a.enqueueBackupUpload(ctx, "actor", request, entry.ID, []string{dest})
				if err != nil {
					t.Fatal(err)
				}
				return job
			}
			id := records[0].Config.ID
			original := enqueue(id)
			other := interleaveBeforeTransaction(t, a, func() {
				lease, err := a.claimBackupUpload(ctx)
				if err != nil || lease == nil || lease.ID != original.ID {
					t.Fatal("claim", err)
				}
				if scenario == "claimed" {
					return
				}
				if scenario == "resumed" {
					store := backupTransferStore{app: a, lease: *lease}
					if err := store.Save(ctx, id, storage.Checkpoint{Version: 1, Type: "s3", SHA256: entry.SHA256, Bytes: entry.Bytes, Name: "blue-mail-0123456789abcdef0123456789abcdef.age", Phase: "uploading", UploadID: "synthetic", Offset: 1}); err != nil {
						t.Fatal(err)
					}
				}
				if err := a.finishBackupUpload(ctx, *lease, nil, "upload_failed"); err != nil {
					t.Fatal(err)
				}
				if scenario == "resumed" {
					_, raw, err := a.loadBackupDestinationState(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := a.resumeBackupUpload(ctx, original.ID, "actor", backupRevision(raw)); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := a.deleteBackupUpload(ctx, original.ID); err != nil {
						t.Fatal(err)
					}
					if replacement := enqueue(records[1].Config.ID); replacement.ID != original.ID {
						t.Fatal("different job ID")
					}
				}
			})
			cancelErr := other.cancelBackupUpload(ctx, original.ID)
			current, _, err := a.backupReadJob(ctx, original.ID)
			if err != nil {
				t.Fatal(err)
			}
			registry, _, err := a.backupRegistry(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "claimed" {
				if cancelErr != nil || current.Status != "running" || !current.CancelRequested || registry.Active == nil || registry.Active.ID != original.ID {
					t.Fatal("cancel lost after claim", cancelErr, current.Status)
				}
				return
			}
			if !errors.Is(cancelErr, errBackupConflict) || current.CancelRequested || current.Status != "queued" || len(registry.Pending) != 1 || registry.Pending[0] != original.ID {
				t.Fatalf("stale cancel err=%v status=%s pending=%v", cancelErr, current.Status, registry.Pending)
			}
		})
	}
}

func TestBackupExpiredLeasePreservesUnrelatedJobState(t *testing.T) {
	for _, mode := range []string{"completed", "other-worker"} {
		t.Run(mode, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			entry, records, _ := backupJobFixture(t, a)
			job, err := a.enqueueBackupUpload(ctx, "actor", "expired-stale-reference", entry.ID, []string{records[0].Config.ID})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(ctx)
			if err != nil || lease == nil {
				t.Fatal("claim", err)
			}
			registry, stale, err := a.backupRegistry(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "completed" {
				now := a.now().UTC()
				results := []storage.Result{{DestinationID: records[0].Config.ID, State: "succeeded", ObjectKey: "receipt.age", CompletedAt: &now}}
				if err := a.finishBackupUpload(ctx, *lease, results, ""); err != nil {
					t.Fatal(err)
				}
				current, raw, err := a.backupRegistry(ctx)
				if err != nil {
					t.Fatal(err)
				}
				current.Active = registry.Active
				registry, stale = current, raw
			} else {
				registry.Active.Token = "stale-worker"
			}
			if err := a.backupCAS(ctx, a.db, backupRegistryKey, stale, registry); err != nil {
				t.Fatal(err)
			}
			_, before, err := a.backupReadJob(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			a.setNow(func() time.Time { return lease.Until })
			if got, err := a.claimBackupUpload(ctx); err != nil || got != nil {
				t.Fatal("recover", err)
			}
			if stored, after, err := a.backupReadJob(ctx, job.ID); err != nil || before != after {
				t.Fatal("stale lease overwrote job", stored.Status, err)
			}
			if got, _, err := a.backupRegistry(ctx); err != nil || got.Active != nil {
				t.Fatal("stale lease still active", err)
			}
		})
	}
}
