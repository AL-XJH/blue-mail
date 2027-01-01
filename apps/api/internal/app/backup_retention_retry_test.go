package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func TestBackupRetentionRetriesMakeProgress(t *testing.T) {
	for _, scenario := range []struct {
		name       string
		pending    int
		fresh      int
		rounds     int
		oldAttempt string
	}{
		{name: "equal-attempt-times", pending: 2*backupRetentionBatchSize + 1, rounds: 3},
		{name: "oldest-attempt-first", pending: backupRetentionBatchSize + 1, rounds: 1, oldAttempt: "earlier"},
		{name: "legacy-missing-attempt-time", pending: backupRetentionBatchSize + 1, rounds: 1, oldAttempt: "missing"},
		{name: "fresh-candidates-fill-batch", pending: 1, fresh: backupRetentionBatchSize, rounds: 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			entry, records, _ := backupJobFixture(t, a)
			id := records[0].Config.ID
			target := backupTarget{ID: id, Fingerprint: backupTargetFingerprint(records[0])}
			startedAt := a.now().UTC()
			a.setNow(func() time.Time { return startedAt })
			attemptedAt := startedAt.Add(-time.Hour)
			count := scenario.pending + scenario.fresh
			history := make([]backupJob, 0, count+1)
			for i := 1; i <= count+1; i++ {
				completed := startedAt.Add(-time.Duration(count+2-i) * time.Minute)
				job := backupJob{
					Version: 1, ID: fmt.Sprintf("bkj_%032x", i), CreatedAt: completed, Status: "succeeded",
					Artifact: entry, Targets: []backupTarget{target},
					Results: []storage.Result{{DestinationID: id, State: "succeeded",
						ObjectKey:   records[0].Config.S3.Prefix + fmt.Sprintf("/blue-mail-%032x.age", i),
						CompletedAt: &completed, RecoveryIndexState: "succeeded"}},
				}
				if i <= scenario.pending {
					lastAttempt := attemptedAt
					if i == 1 {
						switch scenario.oldAttempt {
						case "earlier":
							lastAttempt = attemptedAt.Add(-time.Minute)
						case "missing":
							lastAttempt = time.Time{}
						}
					}
					job.Pruned = map[string]backupPruned{id: {State: "pending", At: lastAttempt, JobID: "bkj_ffffffffffffffffffffffffffffffff"}}
				}
				if err := a.backupCAS(ctx, a.db, backupJobPrefix+job.ID, "", job); err != nil {
					t.Fatal(err)
				}
				history = append(history, job)
			}
			_, raw, err := a.loadBackupDestinationState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.saveBackupRetention(ctx, id, backupRetentionRequest{Revision: backupRevision(raw), KeepLast: 2, Confirm: true}); err != nil {
				t.Fatal(err)
			}
			a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
				return nil
			}
			oldest := history[0]
			protectedID := history[len(history)-1].ID
			protectedObject := history[len(history)-1].Results[0].ObjectKey
			deleted := 0
			for round := 1; round <= scenario.rounds; round++ {
				now := startedAt.Add(time.Duration(round) * time.Second)
				a.setNow(func() time.Time { return now })
				job, err := a.enqueueBackupUpload(ctx, "retention-actor", fmt.Sprintf("retention-retry-round-%d", round), entry.ID, []string{id})
				if err != nil {
					t.Fatal(err)
				}
				lease, err := a.claimBackupUpload(ctx)
				if err != nil || lease == nil || lease.ID != job.ID {
					t.Fatal("claim", err)
				}
				currentObject := "synthetic/" + job.ID + ".age"
				a.backupUploadFile = func(context.Context, *os.File, string, storage.Config, storage.Options, func(string) (storage.Credentials, error)) (storage.Report, error) {
					completed := now
					return storage.Report{Destinations: []storage.Result{{DestinationID: id, State: "succeeded",
						ObjectKey: currentObject, CompletedAt: &completed, RecoveryIndexState: "succeeded"}}}, nil
				}
				attempts := []string{}
				a.backupDeleteRemote = func(ctx context.Context, destination storage.Destination, object, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
					if destination.ID != id || object == currentObject || object == protectedObject {
						t.Fatalf("unexpected deletion destination=%s object=%s", destination.ID, object)
					}
					if err := guard(ctx); err != nil {
						t.Fatal("delete state changed", err)
					}
					attempts = append(attempts, object)
					if object == oldest.Results[0].ObjectKey {
						deleted++
						return nil
					}
					return errors.New("synthetic retry failure")
				}
				a.runBackupUpload(ctx, *lease)
				if len(attempts) != backupRetentionBatchSize {
					t.Fatalf("round %d attempted %d objects, want %d", round, len(attempts), backupRetentionBatchSize)
				}
				stored, _, err := a.backupReadJob(ctx, job.ID)
				if err != nil || stored.Status != "succeeded" || len(stored.Retention) != 1 {
					t.Fatalf("round %d status=%s retention=%v err=%v", round, stored.Status, stored.Retention, err)
				}
				if stored.Retention[0].ErrorCode != "retention_delete_failed" {
					t.Fatalf("round %d lost retry warning: %+v", round, stored.Retention[0])
				}
				protected, _, err := a.backupReadJob(ctx, protectedID)
				if err != nil || protected.Pruned[id].State != "" {
					t.Fatalf("round %d changed protected copy: %v, %v", round, protected.Pruned, err)
				}
				protectedID, protectedObject = job.ID, currentObject
			}
			stored, _, err := a.backupReadJob(ctx, oldest.ID)
			if err != nil || deleted != 1 || stored.Pruned[id].State != "deleted" {
				t.Fatalf("old recoverable copy did not progress after %d rounds: deleted=%d state=%s err=%v", scenario.rounds, deleted, stored.Pruned[id].State, err)
			}
		})
	}
}
