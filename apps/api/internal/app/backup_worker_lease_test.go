package app

import (
	"errors"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func TestBackupWorkerLeaseExpiresDuringWrite(t *testing.T) {
	for _, action := range []string{"finish", "checkpoint", "capture", "discovery", "heartbeat"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			entry, records, _ := backupJobFixture(t, a)
			id := records[0].Config.ID
			const request = "worker-expiry-during-write"
			var job backupJob
			var err error
			switch action {
			case "discovery":
				_, raw, readErr := a.loadBackupDestinationState(ctx)
				if readErr != nil {
					t.Fatal(readErr)
				}
				job, err = a.enqueueBackupDiscovery(ctx, "actor", backupDiscoveryRequest{DestinationID: id, DestinationsRevision: backupRevision(raw), RequestID: request})
			case "capture":
				setBackupTestPassword(t, a, "synthetic snapshot password")
				a.config().BackupWorkspace = privateBackupTestDir(t)
				a.config().MaildirRoot = t.TempDir()
				_, raw, readErr := a.loadBackupDestinationState(ctx)
				if readErr != nil {
					t.Fatal(readErr)
				}
				job, err = a.enqueueBackupSnapshot(ctx, "actor", request, []string{id}, backupRevision(raw), backupTestRecipient(t, a))
			default:
				job, err = a.enqueueBackupUpload(ctx, "actor", request, entry.ID, []string{id})
			}
			if err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(ctx)
			if err != nil || lease == nil {
				t.Fatal("claim", err)
			}
			_, before, err := a.backupReadJob(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			registry, registryBefore, err := a.backupRegistry(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// Simulate waiting for the database until the exact lease boundary.
			worker := interleaveBeforeTransaction(t, a, func() { a.setNow(func() time.Time { return lease.Until }) })
			switch action {
			case "heartbeat":
				err = worker.renewBackupLease(ctx, registry, registryBefore)
			case "finish":
				now := a.now().UTC()
				err = worker.finishBackupUpload(ctx, *lease, []storage.Result{{DestinationID: id, State: "succeeded", CompletedAt: &now}}, "")
			case "checkpoint":
				store := backupTransferStore{app: worker, lease: *lease}
				err = store.Save(ctx, id, storage.Checkpoint{Version: 1, Type: "s3", Bytes: entry.Bytes, SHA256: entry.SHA256, Phase: "uploading", Offset: 1})
				key, _ := store.key(id)
				var n int
				if readErr := a.db.QueryRow("SELECT COUNT(*) FROM system_settings WHERE key=?", key).Scan(&n); readErr != nil || n != 0 {
					t.Errorf("checkpoint rows=%d err=%v", n, readErr)
				}
			case "capture":
				_, err = worker.updateBackupCapture(ctx, *lease, "encrypting", nil, nil)
			case "discovery":
				err = worker.publishBackupDiscovery(ctx, *lease, nil)
			}
			if !errors.Is(err, errBackupConflict) {
				t.Fatalf("expired write returned %v", err)
			}
			if _, after, err := a.backupReadJob(ctx, job.ID); err != nil || after != before {
				t.Fatal("job changed", err)
			}
			if _, after, err := a.backupRegistry(ctx); err != nil || after != registryBefore {
				t.Fatal("lease or success changed", err)
			}
			if next, err := a.claimBackupUpload(ctx); err != nil || next != nil {
				t.Fatal("recovery", err)
			}
			if stored, _, err := a.backupReadJob(ctx, job.ID); err != nil || stored.Status != "interrupted" || stored.ErrorCode != "lease_expired" {
				t.Fatal("recovery lost", stored.Status, err)
			}
		})
	}
}

func TestBackupAdmissionLeaseExpiresDuringWrite(t *testing.T) {
	for _, action := range []string{"claim", "restore"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			var req backupRestoreRequest
			var job backupJob
			var err error
			if action == "restore" {
				job, req, _ = restoreJobFixture(t, a)
			} else {
				entry, records, _ := backupJobFixture(t, a)
				job, err = a.enqueueBackupUpload(ctx, "actor", "initial-lease-expiry", entry.ID, []string{records[0].Config.ID})
				if err != nil {
					t.Fatal(err)
				}
			}
			_, before, err := a.backupRegistry(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, jobBefore, err := a.backupReadJob(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			now := a.now().UTC()
			a.setNow(func() time.Time { return now })
			worker := interleaveBeforeTransaction(t, a, func() { a.setNow(func() time.Time { return now.Add(backupLeaseTTL) }) })
			worker.backupRestoreRequests = a.backupRestoreRequests
			if action == "restore" {
				_, exec, err := worker.admitBackupRestore(ctx, "actor", req)
				if !errors.Is(err, errBackupConflict) || exec != nil {
					t.Fatalf("expired restore handed off=%t err=%v", exec != nil, err)
				}
			} else if lease, err := worker.claimBackupUpload(ctx); !errors.Is(err, errBackupConflict) || lease != nil {
				t.Fatalf("expired claim granted=%t err=%v", lease != nil, err)
			}
			if _, after, err := a.backupRegistry(ctx); err != nil || after != before {
				t.Fatal("registry changed", err)
			}
			if _, after, err := a.backupReadJob(ctx, job.ID); err != nil || after != jobBefore {
				t.Fatal("source or pending job changed", err)
			}
			if action == "restore" {
				_, exec, err := a.admitBackupRestore(ctx, "actor", req)
				if err != nil || exec == nil {
					t.Fatal("retry restore", err)
				}
				exec.clearSecrets()
			} else if lease, err := a.claimBackupUpload(ctx); err != nil || lease == nil || lease.ID != job.ID {
				t.Fatal("retry claim", err)
			}
		})
	}
}

func TestBackupLeaseExpiresWhileReadingWorkerState(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	id := records[0].Config.ID
	job, err := a.enqueueBackupUpload(ctx, "actor", "worker-expiry-during-read", entry.ID, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal("claim", err)
	}
	store := backupTransferStore{app: a, lease: *lease}
	// Expire on the final SQL read. A worker that only checks the registry
	// before loading the job or multipart checkpoint will still see a live lease.
	for _, action := range []string{"dispatch", "index", "checkpoint"} {
		t.Run(action, func(t *testing.T) {
			expireAt := counts.reads + 1 // one snapshot including transfer credentials
			a.setNow(func() time.Time {
				if counts.reads >= expireAt {
					return lease.Until
				}
				return lease.Until.Add(-time.Second)
			})
			defer a.setNow(time.Now)
			var err error
			switch action {
			case "dispatch":
				_, err = store.active(ctx)
			case "index":
				err = a.guardBackupRecoveryIndex(ctx, *lease, job.Targets[0])
			case "checkpoint":
				_, err = store.Load(ctx, id)
			}
			if !errors.Is(err, errBackupConflict) {
				t.Fatalf("worker still allowed after expiry: %v", err)
			}
		})
	}
}

func TestBackupFinishRechecksDestinationAtCommit(t *testing.T) {
	for _, change := range []string{"replace", "remove", "rename"} {
		t.Run(change, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			entry, records, _ := backupJobFixture(t, a)
			id := records[0].Config.ID
			job, err := a.enqueueBackupUpload(ctx, "actor", "finish-vault-change", entry.ID, []string{id})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(ctx)
			if err != nil || lease == nil {
				t.Fatal("claim", err)
			}
			var revision string
			worker := interleaveBeforeTransaction(t, a, func() {
				vault, raw, err := a.loadBackupDestinationState(ctx)
				if err != nil {
					t.Fatal(err)
				}
				switch change {
				case "replace":
					vault.Items[0].Config.S3.Endpoint = "https://new.example.invalid"
				case "remove":
					vault.Items = vault.Items[1:]
				case "rename":
					vault.Items[0].Config.Name = "new display name"
				}
				if err := a.saveBackupDestinationState(ctx, raw, vault); err != nil {
					t.Fatal(err)
				}
				_, revision, err = a.loadBackupDestinationState(ctx)
				if err != nil {
					t.Fatal(err)
				}
			})
			now := a.now().UTC()
			receipt := storage.Result{DestinationID: id, State: "succeeded", CompletedAt: &now, ObjectKey: "synthetic/upload.age"}
			if err := worker.finishBackupUpload(ctx, *lease, []storage.Result{receipt}, ""); err != nil {
				t.Fatal(err)
			}
			stored, _, err := a.backupReadJob(ctx, job.ID)
			if err != nil || stored.Status != "succeeded" || len(stored.Results) != 1 || stored.Results[0].ObjectKey != receipt.ObjectKey {
				t.Fatal("lost remote receipt", err)
			}
			registry, _, err := a.backupRegistry(ctx)
			if err != nil || registry.Active != nil {
				t.Fatal("lease not released", err)
			}
			if success, ok := registry.Success[id]; ok != (change == "rename") || ok && success.JobID != job.ID {
				t.Fatalf("wrong success binding after %s: %+v", change, success)
			}
			if _, raw, err := a.loadBackupDestinationState(ctx); err != nil || revision == "" || raw != revision {
				t.Fatal("finish changed vault revision", err)
			}
		})
	}
}

func TestBackupUploadFailureReleasesLeaseWithoutDestinations(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	id := records[0].Config.ID
	claim := func(request string) backupLease {
		t.Helper()
		job, err := a.enqueueBackupUpload(ctx, "actor", request, entry.ID, []string{id})
		if err != nil {
			t.Fatal(err)
		}
		lease, err := a.claimBackupUpload(ctx)
		if err != nil || lease == nil || lease.ID != job.ID {
			t.Fatal("claim", err)
		}
		return *lease
	}
	first := claim("finish-previous-success")
	now := a.now().UTC()
	receipt := storage.Result{DestinationID: id, State: "succeeded", CompletedAt: &now, ObjectKey: "synthetic/upload.age"}
	if err := a.finishBackupUpload(ctx, first, []storage.Result{receipt}, ""); err != nil {
		t.Fatal(err)
	}

	failed := claim("finish-failed-target")
	*counts = adminSQLCounts{}
	if err := a.finishBackupUpload(ctx, failed, []storage.Result{{DestinationID: id, State: "failed"}}, "upload_failed"); err != nil {
		t.Fatal(err)
	}
	if counts.reads != 1 || counts.writes != 2 {
		t.Errorf("failed upload finish SQL: reads=%d writes=%d, want 1 read and 2 writes", counts.reads, counts.writes)
	}

	lease := claim("finish-broken-destinations")
	const malformed = "synthetic invalid destination state"
	if _, err := a.db.ExecContext(ctx, "UPDATE system_settings SET value=? WHERE key=?", malformed, backupDestinationSetting); err != nil {
		t.Fatal(err)
	}
	a.runBackupUpload(ctx, lease)
	stored, _, err := a.backupReadJob(ctx, lease.ID)
	if err != nil || stored.Status != "failed" || stored.ErrorCode != "credentials_unavailable" || stored.WorkerToken != "" || stored.CompletedAt == nil {
		t.Errorf("expected terminal credentials failure, got %q %q err=%v", stored.Status, stored.ErrorCode, err)
	}
	registry, _, err := a.backupRegistry(ctx)
	if err != nil || registry.Active != nil || registry.Success[id].JobID != first.ID {
		t.Fatal("lease still active or previous success changed", err)
	}
	if raw, err := a.backupRaw(ctx, backupDestinationSetting); err != nil || raw != malformed {
		t.Fatal("failed upload changed destination state", err)
	}
}

func TestBackupFinishKeepsReceiptWhenDestinationBecomesUnreadable(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	previous, req, _ := restoreJobFixture(t, a)
	id := req.DestinationID
	job, err := a.enqueueBackupUpload(ctx, "actor", "upload-during-vault-change", previous.Artifact.ID, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil || lease.ID != job.ID {
		t.Fatal("claim", err)
	}
	// The worker has a real receipt and a readable destination at first.
	// Invalidate the vault between its initial read and the commit fence.
	const malformed = "synthetic unreadable destination state"
	worker := interleaveBeforeTransaction(t, a, func() {
		if _, err := a.db.ExecContext(ctx, "UPDATE system_settings SET value=? WHERE key=?", malformed, backupDestinationSetting); err != nil {
			t.Fatal(err)
		}
	})
	now := a.now().UTC()
	receipt := storage.Result{DestinationID: id, State: "succeeded", CompletedAt: &now, ObjectKey: "synthetic/new-copy.age"}
	if err := worker.finishBackupUpload(ctx, *lease, []storage.Result{receipt}, ""); err != nil {
		t.Fatal("cannot persist confirmed upload", err)
	}
	stored, _, err := a.backupReadJob(ctx, job.ID)
	if err != nil || stored.Status != "succeeded" || len(stored.Results) != 1 || stored.Results[0].ObjectKey != receipt.ObjectKey || stored.WorkerToken != "" {
		t.Fatal("lost provider receipt", stored.Status, err)
	}
	registry, _, err := a.backupRegistry(ctx)
	if err != nil || registry.Active != nil || registry.Success[id].JobID != previous.ID {
		t.Fatal("lease still active or unverifiable success binding", err)
	}
	if raw, err := a.backupRaw(ctx, backupDestinationSetting); err != nil || raw != malformed {
		t.Fatal("finish changed destination state", err)
	}
}

func TestBackupCheckpointCannotCombineCancelledJobWithReenabledDestination(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	store, id, _ := seedBackupCheckpoint(t, a)
	vault, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	vault.Items[0].Config.Disabled = true
	if err := a.saveBackupDestinationState(ctx, raw, vault); err != nil {
		t.Fatal(err)
	}
	// Cancel before re-enabling. There is no point in time at which the
	// worker owns an uncancelled job AND the destination is enabled.
	worker := cloneTestApp(a)
	store.app = worker
	changed := false
	worker.setNow(func() time.Time {
		worker.setNow(a.now)
		if err := a.cancelBackupUpload(ctx, store.lease.ID); err != nil {
			t.Fatal(err)
		}
		current, raw, err := a.loadBackupDestinationState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		current.Items[0].Config.Disabled = false
		if err := a.saveBackupDestinationState(ctx, raw, current); err != nil {
			t.Fatal(err)
		}
		changed = true
		return a.now()
	})
	if cp, err := store.Load(ctx, id); !changed || cp != nil || !errors.Is(err, errBackupConflict) {
		t.Fatalf("inconsistent checkpoint authorization: changed=%t loaded=%t err=%v", changed, cp != nil, err)
	}
}
