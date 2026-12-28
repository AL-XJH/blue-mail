package app

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

// 旧进程已读完任务但尚未开始事务。另一实例回收租约，同一个任务 ID
// 再次续传。旧进程的时钟仍在租期内，不能只靠超时检查防止旧数据覆盖。
func TestLane9BackupResumeDuringWorkerCommit(t *testing.T) {
	for _, write := range []string{"checkpoint", "finish"} {
		t.Run(write, func(t *testing.T) {
			a, job, revision := partialTransferFixture(t)
			admin := backupLoggedInAdmin(t, a)
			ctx := t.Context()
			path := "/api/admin/backups/jobs/" + job.ID
			payload := map[string]string{"destinationsRevision": revision}
			destination := job.Results[1].DestinationID
			first := job.Results[0]
			size := job.Artifact.Bytes
			resume := func(attempt int, status string) {
				t.Helper()
				var out backupJobView
				if code := admin.do("POST", path+"/resume", payload, &out); code != http.StatusAccepted || out.ID != job.ID || out.ResumeCount != attempt || out.Status != status || len(out.ResumeAudit) != attempt {
					t.Fatalf("resume HTTP %d status=%s attempts=%d audit=%d", code, out.Status, out.ResumeCount, len(out.ResumeAudit))
				}
			}
			claim := func() *backupTransferStore {
				t.Helper()
				lease, err := a.claimBackupUpload(ctx)
				if err != nil || lease == nil || lease.ID != job.ID {
					t.Fatal("claim", err)
				}
				return &backupTransferStore{app: a, lease: *lease}
			}
			resume(1, "queued")
			old := claim()
			checkpoint, err := old.Load(ctx, destination)
			if err != nil || checkpoint == nil || checkpoint.Offset != 1 {
				t.Fatal("initial checkpoint", err)
			}
			checkpoint.Offset = 5
			if err := old.Save(ctx, destination, *checkpoint); err != nil {
				t.Fatal(err)
			}
			var next *backupTransferStore
			oldTime := a.now().UTC()
			takeover := func() {
				t.Helper()
				a.setNow(func() time.Time { return old.lease.Until })
				if got, err := a.claimBackupUpload(ctx); err != nil || got != nil {
					t.Fatal("expired upload was replayed automatically", err)
				}
				var interrupted backupJobView
				if code := admin.do("GET", path, nil, &interrupted); code != http.StatusOK || interrupted.Status != "interrupted" || interrupted.ErrorCode != "lease_expired" || !interrupted.CanResume || interrupted.Transfers[destination].Bytes != 5 {
					t.Fatalf("interruption HTTP %d status=%s reason=%s resumable=%t", code, interrupted.Status, interrupted.ErrorCode, interrupted.CanResume)
				}
				resume(2, "queued")
				next = claim()
				resume(2, "running")
				cp, err := next.Load(ctx, destination)
				if err != nil || cp == nil || cp.Offset != 5 {
					t.Fatal("resumed checkpoint", err)
				}
				cp.Offset = 9
				if err := next.Save(ctx, destination, *cp); err != nil {
					t.Fatal(err)
				}
			}
			stale := interleaveBeforeTransaction(t, a, takeover)
			stale.setNow(func() time.Time { return oldTime })
			if write == "checkpoint" {
				store := backupTransferStore{app: stale, lease: old.lease}
				checkpoint.Phase, checkpoint.Offset = "completed", size
				err = store.Save(ctx, destination, *checkpoint)
			} else {
				err = stale.finishBackupUpload(ctx, old.lease, []storage.Result{first, {DestinationID: destination, State: "succeeded", CompletedAt: &oldTime, ObjectKey: "stale.age"}}, "")
			}
			if next == nil || !errors.Is(err, errBackupConflict) {
				t.Fatalf("stale %s err=%v", write, err)
			}
			var queue backupQueueView
			want := backupQueueTransferProgress{TotalTargets: 2, CompletedTargets: 1, TotalBytes: 2 * size, ReportedBytes: size + 9}
			if code := admin.do("GET", "/api/admin/backups/queue", nil, &queue); code != http.StatusOK || len(queue.Pending) != 0 || queue.ActiveLeaseExpired || queue.Active == nil || queue.Active.ID != job.ID || queue.Active.ResumeCount != 2 || queue.Active.TransferProgress == nil || *queue.Active.TransferProgress != want {
				t.Fatalf("queue after stale %s HTTP %d active=%+v", write, code, queue.Active)
			}
			registry, _, err := a.backupRegistry(ctx)
			if err != nil || registry.Success[destination].JobID != "" || registry.Success[first.DestinationID].JobID != job.ID {
				t.Fatal("premature or lost success", err)
			}
			calls := 0
			a.backupUploadFile = func(ctx context.Context, _ *os.File, hash string, cfg storage.Config, opts storage.Options, _ func(string) (storage.Credentials, error)) (storage.Report, error) {
				calls++
				if hash != job.Artifact.SHA256 || len(cfg.Destinations) != 1 || cfg.Destinations[0].ID != destination {
					t.Fatal("wrong artifact or destination")
				}
				cp, err := opts.Checkpoints.Load(ctx, destination)
				if err != nil || cp == nil || cp.Offset != 9 || cp.Phase != "uploading" {
					t.Fatal("checkpoint overwritten", err)
				}
				cp.Phase, cp.Offset = "completed", size
				if err := opts.Checkpoints.Save(ctx, destination, *cp); err != nil {
					t.Fatal(err)
				}
				if err := opts.RecoveryIndexGuard(ctx, destination); err != nil {
					t.Fatal(err)
				}
				now := a.now().UTC()
				return storage.Report{Destinations: []storage.Result{{DestinationID: destination, State: "succeeded", CompletedAt: &now, ObjectKey: "resumed.age"}}}, nil
			}
			a.runBackupUpload(ctx, next.lease)
			var result backupJobView
			if code := admin.do("GET", path, nil, &result); code != http.StatusOK || calls != 1 || result.Status != "succeeded" || result.CanResume || result.Transfers[destination].Bytes != size || len(result.Results) != 2 || jsonEncode(result.Results[0]) != jsonEncode(first) || result.Results[1].ObjectKey != "resumed.age" {
				t.Fatalf("finished HTTP %d uploads=%d status=%s results=%d", code, calls, result.Status, len(result.Results))
			}
			if len(result.ResumeAudit) != 2 || result.ResumeAudit[0].PreviousStatus != "partial" || result.ResumeAudit[1].PreviousStatus != "interrupted" || result.ResumeAudit[1].PreviousErrorCode != "lease_expired" {
				t.Fatal("resume history lost")
			}
			registry, _, err = a.backupRegistry(ctx)
			if err != nil || registry.Active != nil || len(registry.Pending) != 0 || !registry.Success[destination].At.Equal(old.lease.Until) || !registry.Success[first.DestinationID].At.Equal(*first.CompletedAt) {
				t.Fatal("wrong final receipts or pending work", err)
			}
		})
	}
}
