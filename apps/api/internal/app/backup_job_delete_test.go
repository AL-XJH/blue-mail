package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func seedBackupDeleteRows(tb testing.TB, a *App) string {
	tb.Helper()
	id := "bkj_" + strings.Repeat("a", 32)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<30000)
 INSERT INTO system_settings(key,value,updated_at) SELECT 'preference.'||n,'keep','now' FROM seq;
 WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<2000)
 INSERT INTO system_settings(key,value,updated_at) SELECT 'backup.transfer.v1.bkj_'||printf('%032x',n)||'.target','keep','now' FROM seq;`); err != nil {
		tb.Fatal(err)
	}
	for _, key := range []string{backupJobPrefix + id, backupTransferPrefix + id + ".target", backupDiscoveryPrefix + id + ".0", strings.ToUpper(backupTransferPrefix+id) + ".alias", backupDiscoveryPrefix + id + "."} {
		if _, err := a.db.Exec("INSERT INTO system_settings(key,value,updated_at) VALUES(?,'remove','now')", key); err != nil {
			tb.Fatal(err)
		}
	}
	for _, key := range []string{backupTransferPrefix + strings.Replace(id, "_", "x", 1) + ".target", backupDiscoveryPrefix + id + "x.0", backupDiscoveryPrefix + id + "/", backupTransferPrefix + id} {
		if _, err := a.db.Exec("INSERT INTO system_settings(key,value,updated_at) VALUES(?,'keep','now')", key); err != nil {
			tb.Fatal(err)
		}
	}
	return id
}

func BenchmarkBackupDeleteRows(b *testing.B) {
	a, counts := countedAdminApp(b)
	id := seedBackupDeleteRows(b, a)
	*counts = adminSQLCounts{}
	for b.Loop() {
		tx, err := a.db.BeginTx(b.Context(), nil)
		if err != nil {
			b.Fatal(err)
		}
		if err := a.deleteBackupJobRowsTx(b.Context(), tx, id, "remove"); err != nil {
			b.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
}

func TestBackupDeleteRowsPrefixBoundaries(t *testing.T) {
	a, counts := countedAdminApp(t)
	id := seedBackupDeleteRows(t, a)
	*counts = adminSQLCounts{}
	if err := a.deleteBackupJobRows(t.Context(), id, "remove"); err != nil || counts.writes != 2 {
		t.Fatal(err, counts)
	}
	var keep, removed int
	if err := a.db.QueryRow("SELECT count(*) FILTER (WHERE value='keep'),count(*) FILTER (WHERE value='remove') FROM system_settings").Scan(&keep, &removed); err != nil || keep != 32004 || removed != 0 {
		t.Fatal(keep, removed, err)
	}
}

func TestBackupDeleteRowsIndexed(t *testing.T) {
	a, _ := countedAdminApp(t)
	id := seedBackupDeleteRows(t, a)
	suffix := strings.ReplaceAll(id, "_", "!_") + ".%"
	rows, err := a.db.Query("EXPLAIN QUERY PLAN "+backupChildDeleteSQL(databaseDriverSQLite), backupDiscoveryPrefix+suffix, backupTransferPrefix+suffix)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plans []string
	seeks := 0
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plans = append(plans, detail)
		if strings.Contains(detail, "SEARCH system_settings") && strings.Contains(detail, "idx_settings_backup_children") {
			seeks++
		}
	}
	if err := rows.Err(); err != nil || seeks != 2 {
		t.Fatal(plans, err)
	}
}

func TestBackupManualDeleteKeepsConfirmationAfterDisconnect(t *testing.T) {
	for _, outcome := range []string{"deleted", "missing", "uncertain"} {
		t.Run(outcome, func(t *testing.T) {
			a, job, _ := partialTransferFixture(t)
			parent := t.Context()
			ctx, cancel := context.WithCancel(parent)
			defer cancel()
			first, second := job.Results[0].DestinationID, job.Results[1].DestinationID
			_, raw, err := a.backupReadJob(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			job.Results[1] = storage.Result{DestinationID: second, State: "succeeded", CompletedAt: job.Results[0].CompletedAt, ObjectKey: "synthetic/second.age"}
			if err := a.backupCAS(ctx, a.db, backupJobPrefix+job.ID, raw, job); err != nil {
				t.Fatal(err)
			}
			calls := map[string]int{}
			a.backupDeleteRemote = func(readCtx context.Context, d storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
				if err := guard(readCtx); err != nil {
					return err
				}
				calls[d.ID]++
				if d.ID == first && calls[first] == 1 {
					// The client disconnects as the provider returns its final response.
					cancel()
					switch outcome {
					case "missing":
						return storage.ErrRemoteObjectMissing
					case "uncertain":
						return context.Canceled
					}
				}
				return nil
			}
			wantErr := error(context.Canceled)
			if outcome == "uncertain" {
				wantErr = errBackupDeleteRemote
			}
			if err := a.deleteBackupUpload(ctx, job.ID); !errors.Is(err, wantErr) {
				t.Fatalf("delete after disconnect: got %v, want %v", err, wantErr)
			}
			current, _, err := a.backupReadJob(parent, job.ID)
			want := outcome
			if want == "uncertain" {
				want = "pending"
			}
			if err != nil || current.Pruned[first].State != want || current.Pruned[second].State != "" || calls[second] != 0 {
				t.Fatalf("first=%s second=%s calls=%v err=%v", current.Pruned[first].State, current.Pruned[second].State, calls, err)
			}
			if err := a.deleteBackupUpload(parent, job.ID); err != nil {
				t.Fatal("retry", err)
			}
			expected := 1
			if outcome == "uncertain" {
				expected = 2
			}
			if calls[first] != expected || calls[second] != 1 {
				t.Fatalf("unexpected remote calls: %v", calls)
			}
		})
	}
}

func TestBackupManualDeleteSavesConfirmationDuringRestoreFromAnotherCopy(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	source, req, _ := restoreJobFixture(t, a)
	current, raw, err := a.backupReadJob(ctx, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	vault, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first, second := current.Results[0].DestinationID, vault.Items[1].Config.ID
	current.Targets = append(current.Targets, backupTarget{ID: second, Fingerprint: backupTargetFingerprint(vault.Items[1])})
	current.Results = append(current.Results, storage.Result{DestinationID: second, State: "succeeded", CompletedAt: current.Results[0].CompletedAt, ObjectKey: "synthetic/restore-copy.age"})
	if err := a.backupCAS(ctx, a.db, backupJobPrefix+source.ID, raw, current); err != nil {
		t.Fatal(err)
	}
	req.DestinationID = second
	other := cloneTestApp(a)
	other.backupRestoreRequests = make(chan backupRestoreExecution, 1)
	var restoreID string
	calls := 0
	a.backupDeleteRemote = func(work context.Context, d storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		calls++
		if d.ID != first {
			t.Fatal("attempted to delete the copy the restore needs")
		}
		if err := guard(work); err != nil {
			t.Fatal("final delete guard", err)
		}
		// The provider has already received the DELETE. A second instance can
		// still admit a restore using the unaffected copy before it replies.
		job, execution, err := other.admitBackupRestore(ctx, "concurrent-restore", req)
		if err != nil || execution == nil {
			t.Fatal("restore admission", err)
		}
		defer execution.clearSecrets()
		restoreID = job.ID
		return nil
	}
	if err := a.deleteBackupUpload(ctx, source.ID); !errors.Is(err, errBackupJobActive) {
		t.Fatal("remaining copy must be protected during restore", err)
	}
	stored, _, err := a.backupReadJob(ctx, source.ID)
	if err != nil || stored.Pruned[first].State != "deleted" || stored.Pruned[first].JobID != source.ID || stored.Pruned[second].State != "" || calls != 1 {
		t.Fatalf("delete receipts: first=%+v second=%+v calls=%d err=%v", stored.Pruned[first], stored.Pruned[second], calls, err)
	}
	registry, _, err := a.backupRegistry(ctx)
	if err != nil || registry.Active == nil || registry.Active.ID != restoreID {
		t.Fatal("restore lease was changed", err)
	}
}

func seedDriveDeletionPreview(tb testing.TB, a *App) backupJob {
	tb.Helper()
	ctx := tb.Context()
	entry, _, _ := backupJobFixture(tb, a)
	a.updateConfig(func(cfg *Config) {
		cfg.PublicBaseURL = "https://mail.example.test"
		cfg.BackupDriveClientID = ""
		cfg.BackupDriveClientSecret = ""
	})
	if err := a.saveBackupDriveClient(ctx, "0", "synthetic-client", "synthetic-value"); err != nil {
		tb.Fatal(err)
	}
	client, err := a.backupDriveClient(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	_, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	vault := backupDestinationState{Version: 1}
	job := backupJob{Version: 1, ID: "bkj_" + strings.Repeat("1", 32), Status: "succeeded", Artifact: entry, CreatedAt: a.now()}
	for i := range 16 {
		id := fmt.Sprintf("bkd_drive_%02d", i)
		r := backupDestinationRecord{
			Config:      storage.Destination{ID: id, Name: id, Type: "drive", Drive: &storage.DriveConfig{FolderID: id + "_folder", AccessTokenEnv: "BACKUP_DRIVE_TOKEN"}},
			Credentials: backupCredentials{DriveClientID: client.ClientID, DriveClientGeneration: client.Generation, DriveAuthID: id + "_grant", DriveRefreshToken: id + "_synthetic"},
		}
		vault.Items = append(vault.Items, r)
		job.Targets = append(job.Targets, backupTarget{ID: id, Fingerprint: backupTargetFingerprint(r)})
		job.Results = append(job.Results, storage.Result{DestinationID: id, State: "succeeded", ObjectKey: "synthetic.age"})
	}
	if err := a.saveBackupDestinationState(ctx, raw, vault); err != nil {
		tb.Fatal(err)
	}
	if err := a.backupCAS(ctx, a.db, backupJobPrefix+job.ID, "", job); err != nil {
		tb.Fatal(err)
	}
	return job
}

func BenchmarkBackupDriveDeletionPreview(b *testing.B) {
	a, counts := countedAdminApp(b)
	job := seedDriveDeletionPreview(b, a)
	*counts = adminSQLCounts{}
	for b.Loop() {
		_, plan, err := a.planBackupDeletion(b.Context(), job.ID)
		if err != nil || plan.Blocked || len(plan.Copies) != 16 {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestBackupDeletePreviewDriveSnapshot(t *testing.T) {
	a, counts := countedAdminApp(t)
	job := seedDriveDeletionPreview(t, a)
	ctx := t.Context()
	check := func(blocked bool) {
		t.Helper()
		*counts = adminSQLCounts{}
		_, plan, err := a.planBackupDeletion(ctx, job.ID)
		if err != nil || plan.Blocked != blocked || len(plan.Copies) != 16 || counts.reads != 1 || counts.writes != 0 {
			t.Fatalf("blocked=%v copies=%d queries=%+v err=%v", plan.Blocked, len(plan.Copies), counts, err)
		}
		for _, copy := range plan.Copies {
			if (copy.Action == "blocked") != blocked {
				t.Fatal(copy.Action)
			}
		}
	}
	check(false)
	client, err := a.backupDriveClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.saveBackupDriveClient(ctx, client.Revision, client.ClientID, "synthetic-rotation"); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", backupDriveClientSetting); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestBackupDeleteReadbackOneQuery(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	job := retentionHistoryFixture(t, a, entry, records, 1)
	calls := 0
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, _, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		calls++
		*counts = adminSQLCounts{}
		err := guard(ctx)
		if counts.reads != 1 || counts.writes != 0 {
			t.Fatalf("readback guard SQL=%+v", counts)
		}
		return err
	}
	if err := a.deleteBackupUpload(ctx, job.ID); err != nil || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
