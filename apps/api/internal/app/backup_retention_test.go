package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/storage"
)

func assertBackupRetentionDatabaseContract(t *testing.T, a *App) {
	t.Helper()
	_, records, _ := backupJobFixture(t, a)
	_, raw, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	req := backupRetentionRequest{Revision: backupRevision(raw), KeepLast: 3, Confirm: true}
	if err := a.saveBackupRetention(t.Context(), records[0].Config.ID, req); err != nil {
		t.Fatal(err)
	}
	state, updated, err := a.loadBackupDestinationState(t.Context())
	if err != nil || state.Items[0].KeepLast != 3 || updated == raw || backupTargetFingerprint(state.Items[0]) != backupTargetFingerprint(records[0]) {
		t.Fatal("retention persistence/revision/fingerprint contract", err)
	}
	if err := a.saveBackupRetention(t.Context(), records[0].Config.ID, req); !errors.Is(err, errBackupConflict) {
		t.Fatal("stale retention settings accepted", err)
	}
	// Ordinary name/credential edits must not accidentally disable retention.
	edit := backupTestRequest("s3", "renamed", backupRevision(updated))
	copy, err := buildBackupDestination(records[0].Config.ID, edit, &state.Items[0])
	if err != nil || copy.KeepLast != 3 {
		t.Fatal("ordinary edit cleared retention", err)
	}
}

func TestBackupRetentionSQLiteDatabaseContract(t *testing.T) {
	assertBackupRetentionDatabaseContract(t, newTestApp(t))
}

func TestBackupRetentionHTTPValidationAndConfirmation(t *testing.T) {
	a := newTestApp(t)
	_, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	list := backupList(t, client)
	path := "/api/admin/backups/destinations/" + records[0].Config.ID + "/retention"
	var body map[string]any
	for _, req := range []backupRetentionRequest{
		{Revision: list.Revision, KeepLast: -1, Confirm: true},
		{Revision: list.Revision, KeepLast: 101, Confirm: true},
		{Revision: list.Revision, KeepLast: 3},
	} {
		if code := client.do("POST", path, req, &body); code != http.StatusBadRequest {
			t.Fatal("invalid/destructive unconfirmed config accepted", code)
		}
	}
	if code := client.do("POST", path, backupRetentionRequest{Revision: list.Revision, KeepLast: 2, Confirm: true}, &body); code != http.StatusOK {
		t.Fatal("confirmed setting rejected", code)
	}
	list = backupList(t, client)
	if list.Items[0].KeepLast != 2 || list.Items[1].KeepLast != 0 {
		t.Fatal("retention crossed destinations")
	}
	if code := client.do("POST", path, backupRetentionRequest{Revision: list.Revision}, &body); code != http.StatusOK {
		t.Fatal("disabling retention rejected", code)
	}
}

func retentionHistoryFixture(t testing.TB, a *App, entry catalog.Entry, records []backupDestinationRecord, index int) backupJob {
	t.Helper()
	job, err := a.enqueueBackupUpload(t.Context(), "retention-actor", fmt.Sprintf("retention-history-%04d", index), entry.ID, []string{records[0].Config.ID, records[1].Config.ID})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(t.Context())
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	at := a.now().UTC().Add(time.Duration(index-100) * time.Hour)
	results := []storage.Result{}
	for _, r := range records {
		object := fmt.Sprintf("blue-mail-%032x.age", index)
		if r.Config.S3 != nil {
			object = r.Config.S3.Prefix + "/" + object
		}
		results = append(results, storage.Result{DestinationID: r.Config.ID, State: "succeeded", CompletedAt: &at, ObjectKey: object})
	}
	if err := a.finishBackupUpload(t.Context(), *lease, results, ""); err != nil {
		t.Fatal(err)
	}
	stored, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestBackupRetentionOlderArtifactUploadedLater(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	first, records, data := backupJobFixture(t, a)
	key, err := a.backupMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	defer clear(key)
	publish := func(name string) catalog.Entry {
		t.Helper()
		path := filepath.Join(t.TempDir(), name+".age")
		body := append(data, name...)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		entry, err := catalog.Publish(ctx, a.config().BackupArtifactDir, path, fmt.Sprintf("%x", sha256.Sum256(body)), key, backupMaxBytes)
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	second := publish("second")
	one, two := records[0].Config.ID, records[1].Config.ID
	client := backupLoggedInAdmin(t, a)
	for i, id := range []string{one, two} {
		req := backupRetentionRequest{Revision: backupList(t, client).Revision, KeepLast: i + 1, Confirm: true}
		if err := a.saveBackupRetention(ctx, id, req); err != nil {
			t.Fatal(err)
		}
	}
	a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
		return nil
	}
	deleted := map[string][]string{}
	a.backupDeleteRemote = func(ctx context.Context, d storage.Destination, object, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		if err := guard(ctx); err != nil {
			return err
		}
		deleted[d.ID] = append(deleted[d.ID], object)
		return nil
	}
	upload := func(entry catalog.Entry, ids ...string) backupJob {
		t.Helper()
		job, err := a.enqueueBackupUpload(ctx, "actor", "upload-"+entry.ID, entry.ID, ids)
		if err != nil {
			t.Fatal(err)
		}
		lease, err := a.claimBackupUpload(ctx)
		if err != nil || lease == nil || lease.ID != job.ID {
			t.Fatal("claim", err)
		}
		a.backupUploadFile = func(_ context.Context, _ *os.File, _ string, cfg storage.Config, _ storage.Options, _ func(string) (storage.Credentials, error)) (storage.Report, error) {
			now := a.now().UTC()
			var report storage.Report
			for _, d := range cfg.Destinations {
				report.Destinations = append(report.Destinations, storage.Result{DestinationID: d.ID, State: "succeeded", ObjectKey: entry.ID + ".age", CompletedAt: &now, RecoveryIndexState: "succeeded"})
			}
			return report, nil
		}
		a.runBackupUpload(ctx, *lease)
		stored, _, err := a.backupReadJob(ctx, job.ID)
		if err != nil || stored.Status != "succeeded" || len(stored.Retention) != len(ids) {
			t.Fatalf("upload status=%s retention=%v err=%v", stored.Status, stored.Retention, err)
		}
		for _, result := range stored.Retention {
			if result.ErrorCode != "" {
				t.Fatal(result.ErrorCode)
			}
		}
		return stored
	}
	upload(second, one, two)
	late := upload(first, one, two)
	if len(deleted) != 0 {
		t.Errorf("uploading the older artifact deleted newer copies: %v", deleted)
	}
	var preview struct {
		Items []struct {
			JobID       string
			CompletedAt time.Time
		}
	}
	path := "/api/admin/backups/destinations/" + two + "/retention/preview"
	req := backupRetentionRequest{Revision: backupList(t, client).Revision, KeepLast: 2}
	if code := client.do(http.MethodPost, path, req, &preview); code != http.StatusOK || len(preview.Items) != 1 || preview.Items[0].JobID != late.ID || !preview.Items[0].CompletedAt.Equal(*late.Results[0].CompletedAt) {
		t.Errorf("preview status %d, expected the late upload and its receipt time, got %+v", code, preview.Items)
	}
	upload(publish("third"), two)
	if len(deleted[two]) != 1 || deleted[two][0] != first.ID+".age" {
		t.Errorf("next backup should prune only the oldest artifact, deleted=%v", deleted[two])
	}
}

func TestBackupRetentionPublicationBoundaries(t *testing.T) {
	published := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	completed := published.Add(time.Hour)
	current := catalog.Entry{ID: "current", PublishedAt: published}
	result := storage.Result{ObjectKey: "new.age", CompletedAt: &completed}
	previous := completed.Add(-time.Minute)
	items := []backupRetentionCandidate{
		{Object: "unknown.age", ArtifactID: "missing", CompletedAt: previous},
		{Object: "tie.age", ArtifactID: "other", PublishedAt: published, CompletedAt: previous},
		{Object: "repeat.age", ArtifactID: current.ID, PublishedAt: published, CompletedAt: previous},
		{Object: "concurrent.age", ArtifactID: "older", PublishedAt: published.Add(-time.Hour), CompletedAt: completed},
	}
	if candidates, _ := planBackupRetention(items, 1, current, result); len(candidates) != 1 || candidates[0].Object != "repeat.age" {
		t.Fatalf("only the earlier copy of this artifact is eligible, got %v", candidates)
	}
	current.PublishedAt = time.Time{}
	if candidates, _ := planBackupRetention(items, 1, current, result); len(candidates) != 0 {
		t.Fatal("pruned without a current publication time")
	}
}

func TestBackupRetentionHistoricalRecoveryIndex(t *testing.T) {
	for _, scenario := range []struct {
		name       string
		states     []string // Oldest first.
		deleteLast bool
	}{
		{"indexed before failed", []string{"succeeded", "failed"}, true},
		{"legacy before failed", []string{"", "failed"}, true},
		{"indexed before legacy", []string{"succeeded", ""}, true},
		{"only failed history", []string{"failed"}, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			entry, records, _ := backupJobFixture(t, a)
			id := records[0].Config.ID
			var last backupJob
			for i, indexState := range scenario.states {
				job := retentionHistoryFixture(t, a, entry, records, i+1)
				old, raw, err := a.backupReadJob(ctx, job.ID)
				if err != nil {
					t.Fatal(err)
				}
				old.Results[0].RecoveryIndexState = indexState
				if indexState == "failed" {
					old.Status = "partial"
					old.ErrorCode = "recovery_index_publish_failed"
					old.Results[0].RecoveryIndexErrorCode = old.ErrorCode
				}
				if err := a.backupCAS(ctx, a.db, backupJobPrefix+old.ID, raw, old); err != nil {
					t.Fatal(err)
				}
				last = old
			}
			_, raw, err := a.loadBackupDestinationState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			revision := backupRevision(raw)
			client := backupLoggedInAdmin(t, a)
			var preview struct {
				Items []struct{ JobID string }
			}
			req := backupRetentionRequest{Revision: revision, KeepLast: 2}
			path := "/api/admin/backups/destinations/" + id + "/retention/preview"
			if code := client.do(http.MethodPost, path, req, &preview); code != http.StatusOK {
				t.Fatalf("preview status %d", code)
			}
			if !scenario.deleteLast && len(preview.Items) != 0 ||
				scenario.deleteLast && (len(preview.Items) != 1 || preview.Items[0].JobID != last.ID) {
				t.Errorf("preview chose the wrong deletion candidates: %+v", preview.Items)
			}
			req.Confirm = true
			if err := a.saveBackupRetention(ctx, id, req); err != nil {
				t.Fatal(err)
			}
			job, err := a.enqueueBackupUpload(ctx, "retention-actor", "retention-index-current", entry.ID, []string{id})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(ctx)
			if err != nil || lease == nil {
				t.Fatal("claim", err)
			}
			a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
				if !scenario.deleteLast {
					t.Error("unexpected remote readback with insufficient eligible copies")
				}
				return nil
			}
			var deleted []string
			a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, object, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
				if err := guard(ctx); err != nil {
					return err
				}
				deleted = append(deleted, object)
				return nil
			}
			now := a.now().UTC()
			results := []storage.Result{{DestinationID: id, State: "succeeded", ObjectKey: "synthetic/new.age", CompletedAt: &now, RecoveryIndexState: "succeeded"}}
			summary := a.runBackupRetention(ctx, *lease, job, results)
			if len(summary) != 1 || summary[0].ErrorCode != "" || summary[0].Deleted != len(deleted) {
				t.Fatalf("retention summary=%v, deleted %d copies", summary, len(deleted))
			}
			if !scenario.deleteLast && len(deleted) != 0 ||
				scenario.deleteLast && (len(deleted) != 1 || deleted[0] != last.Results[0].ObjectKey) {
				t.Errorf("retention deleted the wrong copies: %v", deleted)
			}
		})
	}
}

func TestBackupRetentionWorkerProtectsSuccessAndIsolatesFailures(t *testing.T) {
	for _, scenario := range []string{"success", "partial", "upload-failed", "verify-failed", "delete-failed", "missing", "configuration-changed", "changed-during-readback", "cancelled", "lease-lost", "corrupt-history", "off"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			entry, records, _ := backupJobFixture(t, a)
			history := []backupJob{}
			for i := 1; i <= 4; i++ {
				history = append(history, retentionHistoryFixture(t, a, entry, records, i))
			}
			state, raw, err := a.loadBackupDestinationState(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if scenario != "off" {
				for i := range state.Items {
					state.Items[i].KeepLast = 2
				}
				if err := a.saveBackupDestinationState(t.Context(), raw, state); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "corrupt-history" {
				if _, err := a.db.Exec(`UPDATE system_settings SET value='corrupt' WHERE `+keyColumnSQL(a.config().DBDriver)+`=?`, backupJobPrefix+history[0].ID); err != nil {
					t.Fatal(err)
				}
			}
			job, err := a.enqueueBackupUpload(t.Context(), "retention-actor", "retention-current-0001", entry.ID, []string{records[0].Config.ID, records[1].Config.ID})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(t.Context())
			if err != nil || lease == nil {
				t.Fatal(err)
			}
			a.backupUploadFile = func(ctx context.Context, _ *os.File, _ string, _ storage.Config, _ storage.Options, _ func(string) (storage.Credentials, error)) (storage.Report, error) {
				now := a.now().UTC()
				report := storage.Report{}
				for _, record := range records {
					r := storage.Result{DestinationID: record.Config.ID, State: "succeeded", ObjectKey: "blue-mail-ffffffffffffffffffffffffffffffff.age", CompletedAt: &now}
					if record.Config.S3 != nil {
						r.ObjectKey = record.Config.S3.Prefix + "/" + r.ObjectKey
					}
					if scenario == "upload-failed" || scenario == "partial" && record.Config.Type == "webdav" {
						r.State, r.ObjectKey, r.CompletedAt = "failed", "", nil
					}
					report.Destinations = append(report.Destinations, r)
				}
				return report, nil
			}
			verified, deleted := map[string]bool{}, map[string]int{}
			a.backupVerifyRemote = func(ctx context.Context, d storage.Destination, object, hash string, size int64, c storage.Credentials) error {
				if a.db.Stats().InUse != 0 {
					t.Error("network readback holds DB connection")
				}
				stored, _, err := a.backupReadJob(ctx, job.ID)
				if err != nil || stored.Phase != "retaining" || len(stored.Results) != 2 || hash != entry.SHA256 || size != entry.Bytes {
					t.Fatal("new receipt was not durable before readback", err)
				}
				if scenario == "verify-failed" {
					return errors.New("synthetic failure")
				}
				if scenario == "configuration-changed" {
					vault, raw, _ := a.loadBackupDestinationState(ctx)
					for i := range vault.Items {
						vault.Items[i].KeepLast = 0
					}
					if err := a.saveBackupDestinationState(ctx, raw, vault); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "cancelled" {
					if err := a.cancelBackupUpload(ctx, job.ID); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "lease-lost" {
					registry, raw, _ := a.backupRegistry(ctx)
					registry.Active.Token = "another-worker"
					if err := a.backupCAS(ctx, a.db, backupRegistryKey, raw, registry); err != nil {
						t.Fatal(err)
					}
				}
				verified[d.ID] = true
				return nil
			}
			a.backupDeleteRemote = func(ctx context.Context, d storage.Destination, object, hash string, size int64, c storage.Credentials, guard func(context.Context) error) error {
				if !verified[d.ID] || a.db.Stats().InUse != 0 || strings.Contains(object, "ffffffff") || strings.Contains(object, fmt.Sprintf("%032x", 4)) {
					t.Fatal("deleted protected/newest copy or skipped readback")
				}
				for _, old := range history {
					for _, r := range old.Results {
						if r.DestinationID == d.ID && r.ObjectKey == object {
							stored, _, err := a.backupReadJob(ctx, old.ID)
							if err != nil || stored.Pruned[d.ID].State != "pending" || stored.Pruned[d.ID].JobID != job.ID {
								t.Fatal("delete intent not durable", err)
							}
						}
					}
				}
				if scenario == "delete-failed" {
					return errors.New("synthetic failure")
				}
				if scenario == "changed-during-readback" {
					vault, raw, _ := a.loadBackupDestinationState(ctx)
					for i := range vault.Items {
						vault.Items[i].KeepLast = 0
					}
					if err := a.saveBackupDestinationState(ctx, raw, vault); err != nil {
						t.Fatal(err)
					}
				}
				if err := guard(ctx); err != nil {
					return err
				}
				if scenario == "missing" {
					return storage.ErrRemoteObjectMissing
				}
				deleted[d.ID]++
				return nil
			}
			a.runBackupUpload(t.Context(), *lease)
			if scenario == "success" || scenario == "partial" {
				if deleted[records[0].Config.ID] != 3 || scenario == "success" && deleted[records[1].Config.ID] != 3 || scenario == "partial" && deleted[records[1].Config.ID] != 0 {
					t.Fatal("incorrect per-destination retention", deleted)
				}
			} else if len(deleted) != 0 {
				t.Fatal("failed or disabled flow deleted backups", deleted)
			}
			stored, _, err := a.backupReadJob(t.Context(), job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "verify-failed" || scenario == "delete-failed" || scenario == "corrupt-history" {
				if stored.Status != "succeeded" || len(stored.Retention) != 2 || stored.Retention[0].ErrorCode == "" {
					t.Fatal("retention failure hid upload success or warning", stored.Status, stored.Retention)
				}
			}
			if scenario == "success" {
				for _, old := range history[:3] {
					stored, _, _ := a.backupReadJob(t.Context(), old.ID)
					if stored.Pruned[records[0].Config.ID].State != "deleted" {
						t.Fatal("deleted receipt still advertised as available")
					}
				}
			}
			if scenario == "delete-failed" || scenario == "missing" {
				old, _, err := a.backupReadJob(t.Context(), history[2].ID)
				want := "pending"
				if scenario == "missing" {
					want = "missing"
				}
				if err != nil || old.Pruned[records[0].Config.ID].State != want {
					t.Fatal("uncertain/missing copy is still advertised as recoverable", old.Pruned, err)
				}
			}
		})
	}
}

func TestBackupHistoryPrunesDiscoveryPagesAndPreservesReferencedJob(t *testing.T) {
	f := newDiscoveryFixture(t, "s3")
	f.a.backupDiscoverIndexes = func(context.Context, storage.Destination, []byte, storage.Credentials) ([]storage.RecoveryIndexEntry, error) {
		return []storage.RecoveryIndexEntry{f.entry}, nil
	}
	job := f.run(t, f.create(t, "history-discovery-0001"))
	if job.Status != "succeeded" || job.Discovery.Pages != 1 {
		t.Fatal(job.Status)
	}
	ctx := t.Context()
	cutoff := f.a.now().Add(time.Hour)
	// A registry reference is keyed by destination, not job ID.
	registry, raw, err := f.a.backupRegistry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	registry.Success[f.record.Config.ID] = backupSuccess{JobID: job.ID}
	if err := f.a.backupCAS(ctx, f.a.db, backupRegistryKey, raw, registry); err != nil {
		t.Fatal(err)
	}
	f.a.pruneBackupHistory(ctx, cutoff)
	if _, status := f.results(t, job.ID, ""); status != http.StatusOK {
		t.Fatal("referenced inventory removed", status)
	}
	if err := f.a.clearBackupSuccessForTest(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	f.a.pruneBackupHistory(ctx, cutoff)
	if _, _, err := f.a.backupReadJob(ctx, job.ID); !errors.Is(err, errBackupMissing) {
		t.Fatal("discovery job survived retention", err)
	}
	var count int
	if err := f.a.db.QueryRow("SELECT count(*) FROM system_settings WHERE key=?", backupDiscoveryPageKey(job.ID, 0)).Scan(&count); err != nil || count != 0 {
		t.Fatal("orphan discovery page", err)
	}
}

func TestBackupHistoryDeletesTransferCheckpointsAtomically(t *testing.T) {
	a := newTestApp(t)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	dest := records[0].Config.ID
	for _, mode := range []string{"manual", "expiry"} {
		job, err := a.enqueueBackupUpload(ctx, "history-admin", "history-transfer-"+mode, entry.ID, []string{dest})
		if err != nil {
			t.Fatal(err)
		}
		lease, err := a.claimBackupUpload(ctx)
		if err != nil || lease == nil {
			t.Fatal(err)
		}
		store := backupTransferStore{app: a, lease: *lease}
		if err := store.Save(ctx, dest, storage.Checkpoint{Version: 1, Type: "s3", Phase: "uploading", SHA256: entry.SHA256, Bytes: entry.Bytes, Offset: 1}); err != nil {
			t.Fatal(err)
		}
		_, stale, err := a.backupReadJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.finishBackupUpload(ctx, *lease, nil, "upload_failed"); err != nil {
			t.Fatal(err)
		}
		if err := a.deleteBackupJobRows(ctx, job.ID, stale); !errors.Is(err, errBackupConflict) {
			t.Fatal("stale delete", err)
		}
		key, _ := store.key(dest)
		var cp storage.Checkpoint
		if _, err := a.backupRead(ctx, key, &cp); err != nil || cp.Offset != 1 {
			t.Fatal("checkpoint lost on conflict", err)
		}
		if mode == "manual" {
			if err := a.deleteBackupUpload(ctx, job.ID); err != nil {
				t.Fatal(err)
			}
		} else {
			a.pruneBackupHistory(ctx, a.now().Add(time.Hour))
		}
		var n int
		if err := a.db.QueryRow("SELECT count(*) FROM system_settings WHERE key IN (?,?)", key, backupJobPrefix+job.ID).Scan(&n); err != nil || n != 0 {
			t.Fatal(mode, "job/checkpoint left behind", err)
		}
	}
}

func TestBackupHistoryRetainsActiveDiscoveryRestoreSource(t *testing.T) {
	f := newDiscoveryFixture(t, "s3")
	f.a.backupDiscoverIndexes = func(context.Context, storage.Destination, []byte, storage.Credentials) ([]storage.RecoveryIndexEntry, error) {
		return []storage.RecoveryIndexEntry{f.entry}, nil
	}
	source := f.run(t, f.create(t, "history-restore-source-01"))
	ctx := t.Context()
	req := backupRestoreRequest{SourceJobID: source.ID, DiscoveryEntryID: discoveryEntryID(f.entry), DestinationID: f.record.Config.ID, ExpectedSHA256: f.entry.SHA256, DestinationsRevision: f.revision, RequestID: "history-restore-request-01", Identity: f.identity.String(), Confirm: true}
	_, execution, err := f.a.admitBackupRestore(ctx, "actor", req)
	if err != nil || execution == nil {
		t.Fatal("restore admission", err)
	}
	clear(execution.Identity)
	cutoff := f.a.now().Add(time.Hour)
	f.a.pruneBackupHistory(ctx, cutoff)
	if _, status := f.results(t, source.ID, ""); status != http.StatusOK {
		t.Fatalf("expired active discovery source: %d", status)
	}
	// A manual delete may already have passed its initial guard before admission.
	if err := f.a.deleteBackupJobRecord(ctx, source); !errors.Is(err, errBackupJobActive) {
		t.Fatal("late manual delete", err)
	}
	if err := f.a.finishBackupUpload(ctx, execution.Lease, nil, "restore_failed"); err != nil {
		t.Fatal(err)
	}
	f.a.pruneBackupHistory(ctx, cutoff)
	if _, _, err := f.a.backupReadJob(ctx, source.ID); !errors.Is(err, errBackupMissing) {
		t.Fatal("source still pinned", err)
	}
}

func TestBackupRetentionPreservesManualDeleteIntent(t *testing.T) {
	a, old, _ := partialTransferFixture(t)
	ctx := t.Context()
	id := old.Results[0].DestinationID
	state, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range state.Items {
		state.Items[i].KeepLast = 1
	}
	if err := a.saveBackupDestinationState(ctx, raw, state); err != nil {
		t.Fatal(err)
	}
	job, err := a.enqueueBackupUpload(ctx, "actor", "new-retention-source", old.Artifact.ID, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal("claim", err)
	}
	a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
		return nil
	}
	_, currentVault, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, object, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		calls++
		if err := guard(ctx); err != nil || object != old.Results[0].ObjectKey {
			t.Fatal("delete guard", err)
		}
		if calls == 1 {
			return errors.New("lost response")
		}
		if _, err := a.resumeBackupUpload(ctx, old.ID, "actor", backupRevision(currentVault)); !errors.Is(err, errBackupResume) {
			t.Fatalf("resume during retention retry: %v", err)
		}
		return storage.ErrRemoteObjectMissing
	}
	if err := a.deleteBackupUpload(ctx, old.ID); !errors.Is(err, errBackupDeleteRemote) {
		t.Fatal("first delete", err)
	}
	now := old.Results[0].CompletedAt.Add(time.Hour)
	result := storage.Result{DestinationID: id, State: "succeeded", ObjectKey: "synthetic/new.age", CompletedAt: &now}
	summary := a.runBackupRetention(ctx, *lease, job, []storage.Result{result})
	current, _, err := a.backupReadJob(ctx, old.ID)
	if err != nil || calls != 2 || len(summary) != 1 || summary[0].ErrorCode != "" || current.Pruned[id].State != "missing" || current.Pruned[id].JobID != old.ID || canResumeBackupUpload(current) {
		t.Fatalf("receipt=%+v calls=%d summary=%v err=%v", current.Pruned[id], calls, summary, err)
	}
}

func TestBackupStaleDeletionKeepsTerminalReceipt(t *testing.T) {
	a, job, _ := partialTransferFixture(t)
	ctx := t.Context()
	calls := 0
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		calls++
		return guard(ctx)
	}
	result := job.Results[0]
	if err := a.deleteBackupJobObject(ctx, job, result); err != nil {
		t.Fatal(err)
	}
	if err := a.deleteBackupJobObject(ctx, job, result); !errors.Is(err, errBackupConflict) {
		t.Fatal("stale delete", err)
	}
	current, _, err := a.backupReadJob(ctx, job.ID)
	if err != nil || calls != 1 || current.Pruned[result.DestinationID].State != "deleted" {
		t.Fatalf("receipt=%+v calls=%d err=%v", current.Pruned, calls, err)
	}
}

func TestBackupRetentionConcurrentCancelFencesHistoricalIntent(t *testing.T) {
	a := newTestApp(t)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	old := retentionHistoryFixture(t, a, entry, records, 1)
	target := records[0].Config.ID
	current, err := a.enqueueBackupUpload(ctx, "retention-actor", "retention-cancel-0001", entry.ID, []string{target})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil || lease.ID != current.ID {
		t.Fatal("claim", err)
	}
	err = a.mutateBackupRetention(ctx, *lease, old.ID, func(job *backupJob) error {
		// Cancellation updates the active row while the worker prepares a different row.
		if err := a.cancelBackupUpload(ctx, current.ID); err != nil {
			t.Fatal(err)
		}
		return job.recordPrune(target, backupPruned{State: "pending", At: a.now().UTC(), JobID: current.ID})
	})
	if !errors.Is(err, errBackupConflict) {
		t.Fatalf("historical intent after cancellation: %v", err)
	}
	stored, _, err := a.backupReadJob(ctx, old.ID)
	if err != nil || len(stored.Pruned) != 0 {
		t.Fatalf("historical receipt changed: %v, %v", stored.Pruned, err)
	}
	active, _, err := a.backupReadJob(ctx, current.ID)
	if err != nil || !active.CancelRequested {
		t.Fatal("cancellation lost", err)
	}
}

func TestBackupRetentionRechecksIntentAfterReadback(t *testing.T) {
	for _, scenario := range []string{"manual-confirmed", "manual-removed", "manual-pending", "resumed", "cancel-before-mark", "cancel-before-delete"} {
		t.Run(scenario, func(t *testing.T) {
			a, old, _ := partialTransferFixture(t)
			ctx := t.Context()
			id := old.Results[0].DestinationID
			state, raw, err := a.loadBackupDestinationState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			state.Items[0].KeepLast = 1
			if err := a.saveBackupDestinationState(ctx, raw, state); err != nil {
				t.Fatal(err)
			}
			_, vault, err := a.loadBackupDestinationState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			job, err := a.enqueueBackupUpload(ctx, "actor", "retention-during-readback", old.Artifact.ID, []string{id})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(ctx)
			if err != nil || lease == nil || lease.ID != job.ID {
				t.Fatal("claim", err)
			}
			other := cloneTestApp(a)
			resume := func() {
				t.Helper()
				if _, err := other.resumeBackupUpload(ctx, old.ID, "other", backupRevision(vault)); err != nil {
					t.Fatal(err)
				}
				if scenario != "resumed" {
					if err := other.cancelBackupUpload(ctx, old.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
				if scenario == "cancel-before-mark" {
					resume()
				}
				return nil
			}
			other.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
				if err := guard(ctx); err != nil {
					t.Fatal("manual delete guard", err)
				}
				if scenario == "manual-pending" {
					return errors.New("lost response")
				}
				return nil
			}
			readbacks, deletes := 0, 0
			a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
				readbacks++
				// The manual request or resume commits during retention's remote readback.
				switch scenario {
				case "manual-removed":
					if err := other.deleteBackupUpload(ctx, old.ID); err != nil {
						t.Fatal(err)
					}
				case "manual-confirmed", "manual-pending":
					err := other.deleteBackupJobObject(ctx, old, old.Results[0])
					if scenario == "manual-pending" && !errors.Is(err, errBackupDeleteRemote) || scenario == "manual-confirmed" && err != nil {
						t.Fatal(err)
					}
				case "resumed", "cancel-before-delete":
					resume()
				}
				if err := guard(ctx); err != nil {
					return err
				}
				deletes++
				return nil
			}
			now := old.Results[0].CompletedAt.Add(time.Hour)
			result := storage.Result{DestinationID: id, State: "succeeded", ObjectKey: "synthetic/new.age", CompletedAt: &now}
			summary := a.runBackupRetention(ctx, *lease, job, []storage.Result{result})
			wantReadbacks := 1
			if scenario == "cancel-before-mark" {
				wantReadbacks = 0
			}
			if readbacks != wantReadbacks || deletes != 0 || len(summary) != 1 || summary[0].Deleted != 0 || summary[0].ErrorCode != "retention_history_unavailable" {
				t.Fatalf("readbacks=%d stale deletes=%d summary=%v", readbacks, deletes, summary)
			}
			after, _, err := a.backupReadJob(ctx, old.ID)
			if scenario == "manual-removed" {
				if !errors.Is(err, errBackupMissing) {
					t.Fatal("manual removal lost", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			receipt := after.Pruned[id]
			if scenario == "cancel-before-mark" || scenario == "cancel-before-delete" {
				wantState := "pending"
				if scenario == "cancel-before-mark" {
					wantState = ""
				}
				if after.Status != "cancelled" || after.ResumeCount != 1 || receipt.State != wantState {
					t.Fatal(after.Status, receipt)
				}
				return
			}
			if scenario == "resumed" {
				if after.Status != "queued" || after.ResumeCount != 1 || receipt.State != "pending" {
					t.Fatal(after.Status, receipt)
				}
				return
			}
			if receipt.JobID != old.ID || scenario == "manual-confirmed" && receipt.State != "deleted" || scenario == "manual-pending" && receipt.State != "pending" {
				t.Fatal("manual receipt overwritten", receipt)
			}
		})
	}
}

func TestBackupRetentionRechecksDriveClientAfterReadback(t *testing.T) {
	a, ids := backupDriveRefreshFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	drives, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry, _, _ := backupJobFixture(t, a)
	drives.Items[0].KeepLast = 1
	rotate := bindTestDriveClient(t, a, drives)
	old := retentionHistoryFixture(t, a, entry, drives.Items, 1)
	job, err := a.enqueueBackupUpload(ctx, "actor", "drive-retention-rotation", entry.ID, ids[:1])
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal("claim", err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"synthetic-access","token_type":"Bearer","expires_in":3600}`)
	}))
	defer server.Close()
	a.backupDriveOAuthClient = backupDriveTLSClient(t, server)
	a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
		return nil
	}
	checked, deleted := false, false
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		rotate()
		checked = true
		if err := guard(ctx); err != nil {
			return err
		}
		deleted = true
		return nil
	}
	at := a.now().UTC()
	summary := a.runBackupRetention(ctx, *lease, job, []storage.Result{{DestinationID: ids[0], State: "succeeded", ObjectKey: "current-object", CompletedAt: &at}})
	stored, _, err := a.backupReadJob(ctx, old.ID)
	if err != nil || !checked || deleted || len(summary) != 1 || summary[0].ErrorCode != "retention_configuration_changed" || stored.Pruned[ids[0]].State != "pending" {
		t.Fatalf("checked=%t deleted=%t summary=%+v receipt=%s err=%v", checked, deleted, summary, stored.Pruned[ids[0]].State, err)
	}
}

func TestBackupRetentionRechecksProtectedCopies(t *testing.T) {
	for _, during := range []string{"new-readback", "candidate-readback"} {
		t.Run(during, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			entry, records, _ := backupJobFixture(t, a)
			id := records[0].Config.ID
			candidate := retentionHistoryFixture(t, a, entry, records, 1)
			protected := retentionHistoryFixture(t, a, entry, records, 2)
			_, raw, err := a.loadBackupDestinationState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.saveBackupRetention(ctx, id, backupRetentionRequest{KeepLast: 2, Confirm: true, Revision: backupRevision(raw)}); err != nil {
				t.Fatal(err)
			}
			job, err := a.enqueueBackupUpload(ctx, "actor", "retention-protected-copy", entry.ID, []string{id})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(ctx)
			if err != nil || lease == nil {
				t.Fatal("claim", err)
			}
			other := cloneTestApp(a)
			other.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
				return guard(ctx)
			}
			manual := func() {
				t.Helper()
				if err := other.deleteBackupUpload(ctx, protected.ID); err != nil {
					t.Fatal("manual delete", err)
				}
			}
			a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
				if during == "new-readback" {
					manual()
				}
				return nil
			}
			deletes := 0
			a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
				if during == "candidate-readback" {
					manual()
				}
				if err := guard(ctx); err != nil {
					return err
				}
				deletes++
				return nil
			}
			now := a.now().UTC()
			summary := a.runBackupRetention(ctx, *lease, job, []storage.Result{{DestinationID: id, State: "succeeded", ObjectKey: "synthetic/new.age", CompletedAt: &now}})
			if deletes != 0 || len(summary) != 1 || summary[0].ErrorCode != "retention_history_unavailable" {
				t.Fatalf("stale retention deletes=%d summary=%v", deletes, summary)
			}
			old, _, err := a.backupReadJob(ctx, candidate.ID)
			if err != nil || during == "new-readback" && old.Pruned[id].State != "" {
				t.Fatal("stale delete intent", err)
			}
		})
	}
}

func TestBackupRetentionProtectedCopyChangesBeforeIntentCommit(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	id := records[0].Config.ID
	candidate := retentionHistoryFixture(t, a, entry, records, 1)
	protected := retentionHistoryFixture(t, a, entry, records, 2)
	job, err := a.enqueueBackupUpload(ctx, "actor", "retention-intent-commit", entry.ID, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal("claim", err)
	}
	history, err := a.backupRetentionCandidates(ctx, job, job.Targets[0])
	if err != nil || len(history) != 2 || history[0].JobID != protected.ID {
		t.Fatal("history", err)
	}
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		return guard(ctx)
	}
	worker := interleaveBeforeTransaction(t, a, func() {
		// This operation only changes the protected job. The active lease and
		// candidate ciphertext are still exactly what the worker read.
		if err := a.deleteBackupJobObject(ctx, protected, protected.Results[0]); err != nil {
			t.Fatal("manual deletion", err)
		}
	})
	err = worker.mutateBackupRetention(ctx, *lease, candidate.ID, func(old *backupJob) error {
		return old.recordPrune(id, backupPruned{State: "pending", At: a.now().UTC(), JobID: job.ID})
	}, history[0])
	if !errors.Is(err, errRetentionIntentChanged) {
		t.Errorf("stale retention intent returned %v", err)
	}
	current, _, err := a.backupReadJob(ctx, candidate.ID)
	if err != nil || current.Pruned[id].State != "" {
		t.Fatalf("untouched copy became unavailable: %v, %v", current.Pruned, err)
	}
}

func TestBackupRetentionConfirmedOutcomeDuringConcurrentChange(t *testing.T) {
	for _, scenario := range []string{"cancel", "resume", "missing", "lease-lost"} {
		t.Run(scenario, func(t *testing.T) {
			a, old, _ := partialTransferFixture(t)
			ctx := t.Context()
			id := old.Results[0].DestinationID
			_, raw, err := a.loadBackupDestinationState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.saveBackupRetention(ctx, id, backupRetentionRequest{Revision: backupRevision(raw), KeepLast: 1, Confirm: true}); err != nil {
				t.Fatal(err)
			}
			_, raw, err = a.loadBackupDestinationState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			job, err := a.enqueueBackupUpload(ctx, "actor", "retention-post-delete", old.Artifact.ID, []string{id})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(ctx)
			if err != nil || lease == nil || lease.ID != job.ID {
				t.Fatal("claim", err)
			}
			a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
				return nil
			}
			other := cloneTestApp(a)
			work, cancel := context.WithCancel(ctx)
			defer cancel()
			calls := 0
			a.backupDeleteRemote = func(readCtx context.Context, _ storage.Destination, object, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
				calls++
				if err := guard(readCtx); err != nil || object != old.Results[0].ObjectKey {
					t.Fatal("guard", err)
				}
				// The remote outcome is known. Commit another request before its receipt
				// can be written, after the final pre-delete check has already succeeded.
				switch scenario {
				case "resume":
					if _, err := other.resumeBackupUpload(ctx, old.ID, "other", backupRevision(raw)); err != nil {
						t.Fatal("resume", err)
					}
				case "lease-lost":
					a.setNow(func() time.Time { return lease.Until })
				default:
					if err := other.cancelBackupUpload(ctx, job.ID); err != nil {
						t.Fatal("cancel", err)
					}
					if scenario == "missing" {
						cancel()
						return storage.ErrRemoteObjectMissing
					}
				}
				return nil
			}
			now := old.Results[0].CompletedAt.Add(time.Hour)
			result := storage.Result{DestinationID: id, State: "succeeded", ObjectKey: "synthetic/new.age", CompletedAt: &now}
			summary := a.runBackupRetention(work, *lease, job, []storage.Result{result})
			current, _, err := a.backupReadJob(ctx, old.ID)
			if err != nil || calls != 1 || len(summary) != 1 {
				t.Fatal("retention", calls, summary, err)
			}
			want, deleted := "deleted", 1
			if scenario == "missing" {
				want, deleted = "missing", 0
			}
			if scenario == "lease-lost" {
				want, deleted = "pending", 0
			}
			if got := current.Pruned[id]; got.State != want || got.JobID != job.ID || summary[0].Deleted != deleted {
				t.Fatalf("receipt=%s summary=%v", got.State, summary)
			}
			if scenario == "resume" && (current.Status != "queued" || current.ResumeCount != 1) {
				t.Fatal("lost queued resume")
			}
			if scenario == "cancel" || scenario == "missing" {
				active, _, err := a.backupReadJob(ctx, job.ID)
				if err != nil || !active.CancelRequested {
					t.Fatal("lost cancellation", err)
				}
			}
		})
	}
}

func TestBackupRetentionPolicyChangeBeforeIntentCommit(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	old := retentionHistoryFixture(t, a, entry, records, 1)
	id := records[0].Config.ID
	setKeep := func(keep int) {
		t.Helper()
		_, raw, err := a.loadBackupDestinationState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.saveBackupRetention(ctx, id, backupRetentionRequest{Revision: backupRevision(raw), KeepLast: keep, Confirm: true}); err != nil {
			t.Fatal(err)
		}
	}
	setKeep(1)
	job, err := a.enqueueBackupUpload(ctx, "actor", "retention-policy-change", entry.ID, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal("claim", err)
	}
	// Raise the minimum after the worker reads the candidate and policy,
	// before the worker starts writing its pending deletion intent.
	worker := interleaveBeforeTransaction(t, a, func() { setKeep(2) })
	worker.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
		return nil
	}
	deleteCalls := 0
	worker.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		deleteCalls++
		return guard(ctx)
	}
	now := a.now().UTC()
	result := storage.Result{DestinationID: id, State: "succeeded", ObjectKey: "synthetic/new.age", CompletedAt: &now}
	deleted, code := worker.pruneBackupDestination(ctx, *lease, job, job.Targets[0], result)
	stored, _, err := a.backupReadJob(ctx, old.ID)
	if err != nil || deleted != 0 || code != "retention_configuration_changed" || deleteCalls != 0 || stored.Pruned[id].State != "" {
		t.Fatalf("policy change left receipt=%q delete calls=%d deleted=%d code=%q err=%v", stored.Pruned[id].State, deleteCalls, deleted, code, err)
	}
}
