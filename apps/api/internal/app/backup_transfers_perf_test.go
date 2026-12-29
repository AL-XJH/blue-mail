package app

import (
	"errors"
	"fmt"
	"testing"

	"blue-mail-api/internal/backup/storage"
)

func seedBackupResumeTargets(tb testing.TB, a *App) (backupJob, string) {
	tb.Helper()
	ctx := tb.Context()
	entry, records, _ := backupJobFixture(tb, a)
	_, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	vault := backupDestinationState{Version: 1}
	job := backupJob{Version: 1, ID: fmt.Sprintf("bkj_%032x", 1), Kind: "upload", Phase: "completed", Status: "failed", Artifact: entry, Transfers: map[string]backupTransferProgress{}}
	for i := range 16 {
		r := records[0]
		r.Config.ID = fmt.Sprintf("bkd_%02d", i)
		vault.Items = append(vault.Items, r)
		target := backupTarget{ID: r.Config.ID, Config: r.Config, Fingerprint: backupTargetFingerprint(r)}
		job.Targets = append(job.Targets, target)
		cp := storage.Checkpoint{Version: 1, Type: target.Config.Type, SHA256: entry.SHA256, Bytes: entry.Bytes, Phase: "uploading", Offset: int64(i + 1)}
		if err := a.backupCAS(ctx, a.db, backupTransferPrefix+job.ID+"."+target.ID, "", cp); err != nil {
			tb.Fatal(err)
		}
		job.Transfers[target.ID] = backupTransferProgress{Phase: cp.Phase, Total: entry.Bytes, Bytes: cp.Offset}
	}
	if err := a.saveBackupDestinationState(ctx, raw, vault); err != nil {
		tb.Fatal(err)
	}
	_, raw, err = a.loadBackupDestinationState(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	return job, backupRevision(raw)
}

func BenchmarkBackupResume16Targets(b *testing.B) {
	a, counts := countedAdminApp(b)
	job, revision := seedBackupResumeTargets(b, a)
	*counts = adminSQLCounts{}
	for b.Loop() {
		plan, err := a.checkBackupResume(b.Context(), job, revision)
		if err != nil || len(plan.targets) != 16 {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestBackupResumeBatchCheckpoints(t *testing.T) {
	a, counts := countedAdminApp(t)
	job, revision := seedBackupResumeTargets(t, a)
	check := func(wantReads int) *backupResumePlan {
		t.Helper()
		*counts = adminSQLCounts{}
		plan, err := a.checkBackupResume(t.Context(), job, revision)
		if err != nil || len(plan.targets) != 16 || counts.reads != wantReads || counts.writes != 0 {
			t.Fatalf("plan error %v, SQL %+v", err, *counts)
		}
		return plan
	}
	for i, target := range check(3).targets {
		if target.DestinationID != job.Targets[i].ID || target.Action != "retry" || target.CheckpointBytes == nil || *target.CheckpointBytes != int64(i+1) {
			t.Fatalf("wrong checkpoint for target %d", i)
		}
	}
	// A valid ciphertext for a different destination cannot be substituted.
	prefix := backupTransferPrefix + job.ID + "."
	last := job.Targets[15].ID
	if _, err := a.db.Exec("UPDATE system_settings SET value=(SELECT value FROM system_settings WHERE key=?) WHERE key=?", prefix+job.Targets[0].ID, prefix+last); err != nil {
		t.Fatal(err)
	}
	if _, err := a.checkBackupResume(t.Context(), job, revision); !errors.Is(err, errBackupKey) {
		t.Fatalf("swapped ciphertext: %v", err)
	}
	// A previous success needs no checkpoint. The remaining retries have not started yet.
	job.Results = []storage.Result{{DestinationID: last, State: "succeeded"}}
	job.Transfers = map[string]backupTransferProgress{last: job.Transfers[last]}
	plan := check(2)
	if plan.targets[15].Action != "skip" || plan.targets[15].CheckpointBytes != nil || plan.targets[0].CheckpointBytes != nil {
		t.Fatal("unexpected checkpoint for skipped or unstarted target")
	}
}

func seedBackupCheckpoint(tb testing.TB, a *App) (*backupTransferStore, string, storage.Checkpoint) {
	tb.Helper()
	entry, records, _ := backupJobFixture(tb, a)
	id := records[0].Config.ID
	if _, err := a.enqueueBackupUpload(tb.Context(), "actor", "checkpoint-performance", entry.ID, []string{id}); err != nil {
		tb.Fatal(err)
	}
	lease, err := a.claimBackupUpload(tb.Context())
	if err != nil || lease == nil {
		tb.Fatal("claim", err)
	}
	store := &backupTransferStore{app: a, lease: *lease}
	cp := storage.Checkpoint{Version: 1, Type: records[0].Config.Type, SHA256: entry.SHA256, Bytes: entry.Bytes, Phase: "uploading", Offset: 1}
	if err := store.Save(tb.Context(), id, cp); err != nil {
		tb.Fatal(err)
	}
	return store, id, cp
}

func BenchmarkBackupCheckpoint(b *testing.B) {
	a, counts := countedAdminApp(b)
	store, id, cp := seedBackupCheckpoint(b, a)
	b.Run("load", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			got, err := store.Load(b.Context(), id)
			if err != nil || got == nil || got.Offset != cp.Offset {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	})
	b.Run("save", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			if err := store.Save(b.Context(), id, cp); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
		b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
	})
}

func TestBackupCheckpointWorkerSnapshot(t *testing.T) {
	a, counts := countedAdminApp(t)
	store, id, cp := seedBackupCheckpoint(t, a)
	ctx := t.Context()
	*counts = adminSQLCounts{}
	if got, err := store.Load(ctx, id); err != nil || got == nil || got.Offset != cp.Offset || counts.reads != 1 || counts.writes != 0 {
		t.Fatalf("load SQL=%+v err=%v", *counts, err)
	}
	*counts = adminSQLCounts{}
	cp.Offset++
	if err := store.Save(ctx, id, cp); err != nil || counts.reads != 1 || counts.writes != 3 {
		t.Fatalf("save SQL=%+v err=%v", *counts, err)
	}
	key, _ := store.key(id)
	// Even an otherwise valid ciphertext must be authenticated against its own key.
	if _, err := a.db.Exec("UPDATE system_settings SET value=(SELECT value FROM system_settings WHERE key=?) WHERE key=?", backupRegistryKey, key); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		want error
	}{{"misbound", errBackupKey}, {"missing", errBackupInvalid}} {
		if tc.name == "missing" {
			if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", key); err != nil {
				t.Fatal(err)
			}
		}
		*counts = adminSQLCounts{}
		if _, err := store.Load(ctx, id); !errors.Is(err, tc.want) {
			t.Fatalf("%s load: %v", tc.name, err)
		}
		if err := store.Save(ctx, id, cp); !errors.Is(err, tc.want) || counts.writes != 0 {
			t.Fatalf("%s overwrite SQL=%+v err=%v", tc.name, *counts, err)
		}
	}
}
