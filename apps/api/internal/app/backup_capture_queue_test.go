package app

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"blue-mail-api/internal/backup/catalog"
)

func seedCaptureQueue(tb testing.TB, a *App, n int) backupLease {
	tb.Helper()
	a.updateConfig(func(c *Config) { c.BackupSecretKey = backupTestKey })
	ctx := tb.Context()
	lease := backupLease{ID: fmt.Sprintf("bkj_%032x", 0), Token: "synthetic-owner", Until: a.now().UTC().Add(time.Hour)}
	registry := backupRegistry{Version: 1, Active: &lease}
	active := backupJob{Version: 1, ID: lease.ID, Kind: "snapshot", Status: "running", Phase: "encrypting", Recipient: "synthetic", WorkerToken: lease.Token}
	if err := a.backupCAS(ctx, a.db, backupJobPrefix+active.ID, "", active); err != nil {
		tb.Fatal(err)
	}
	for i := 1; i <= n; i++ {
		job := backupJob{Version: 1, ID: fmt.Sprintf("bkj_%032x", i), Kind: "upload", Status: "queued", Phase: "queued", Artifact: catalog.Entry{ID: fmt.Sprintf("bac_%032x", i)}}
		if err := a.backupCAS(ctx, a.db, backupJobPrefix+job.ID, "", job); err != nil {
			tb.Fatal(err)
		}
		registry.Pending = append(registry.Pending, job.ID)
	}
	if err := a.backupCAS(ctx, a.db, backupRegistryKey, "", registry); err != nil {
		tb.Fatal(err)
	}
	return lease
}

func BenchmarkBackupProtectedArtifacts(b *testing.B) {
	a, counts := countedAdminApp(b)
	lease := seedCaptureQueue(b, a, backupQueueLimit)
	*counts = adminSQLCounts{}
	for b.Loop() {
		got, err := a.backupProtectedArtifacts(b.Context(), lease, "new")
		if err != nil || len(got) != backupQueueLimit+1 {
			b.Fatal(err, len(got))
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestBackupProtectedArtifactsReads(t *testing.T) {
	a, counts := countedAdminApp(t)
	lease := seedCaptureQueue(t, a, backupQueueLimit)
	*counts = adminSQLCounts{}
	got, err := a.backupProtectedArtifacts(t.Context(), lease, "new")
	if err != nil || counts.reads != 2 || counts.writes != 0 || len(got) != backupQueueLimit+1 {
		t.Fatalf("protected=%d SQL=%+v err=%v", len(got), *counts, err)
	}
	if _, ok := got["new"]; !ok {
		t.Fatal("published artifact unprotected")
	}
	for i := 1; i <= backupQueueLimit; i++ {
		if _, ok := got[fmt.Sprintf("bac_%032x", i)]; !ok {
			t.Fatalf("missing artifact %d", i)
		}
	}
	last := backupJobPrefix + fmt.Sprintf("bkj_%032x", backupQueueLimit)
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", last); err != nil {
		t.Fatal(err)
	}
	if got, err := a.backupProtectedArtifacts(t.Context(), lease, "new"); !errors.Is(err, errBackupMissing) || got != nil {
		t.Fatal("missing job permitted pruning", err)
	}
}

func TestBackupProtectedArtifactsConcurrentAdmission(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	lease := seedCaptureQueue(t, a, 1)
	// Commit a real admission on a second connection after the registry read.
	reader := cloneTestApp(a)
	connector := &mailQueryConnector{inner: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
		if n == 2 {
			if _, err := a.enqueueBackupUpload(ctx, "actor", "concurrent-capture-request", entry.ID, []string{records[0].Config.ID}); err != nil {
				t.Fatal(err)
			}
		}
	}}
	reader.db = sql.OpenDB(connector)
	defer reader.db.Close()
	got, err := reader.backupProtectedArtifacts(ctx, lease, "new")
	if _, ok := got[entry.ID]; err != nil || !ok {
		t.Fatal("newly queued artifact unprotected", err)
	}
}

func TestBackupProtectedArtifactsStaleCapture(t *testing.T) {
	a, _ := countedAdminApp(t)
	lease := seedCaptureQueue(t, a, 0)
	reject := func(owner backupLease) {
		t.Helper()
		if got, err := a.backupProtectedArtifacts(t.Context(), owner, "new"); !errors.Is(err, errBackupConflict) || got != nil {
			t.Fatal("stale capture permitted pruning", err)
		}
	}
	stale := lease
	stale.Token = "previous-attempt"
	reject(stale)
	a.setNow(func() time.Time { return lease.Until })
	reject(lease)
	a.setNow(time.Now)
	if err := a.cancelBackupUpload(t.Context(), lease.ID); err != nil {
		t.Fatal(err)
	}
	reject(lease)
}

func TestBackupCatalogPruneFencesAdmission(t *testing.T) {
	for _, resume := range []bool{false, true} {
		t.Run(map[bool]string{true: "resume", false: "upload"}[resume], func(t *testing.T) {
			a, source, revision := partialTransferFixture(t)
			ctx := t.Context()
			dir := a.config().BackupArtifactDir
			key, err := a.backupMasterKey()
			if err != nil {
				t.Fatal(err)
			}
			defer clear(key)
			// Publish a second authenticated pair so the first falls outside keep=1.
			fresh, err := catalog.Publish(ctx, dir, filepath.Join(dir, source.Artifact.ID+".age"), source.Artifact.SHA256, key, backupMaxBytes)
			if err != nil {
				t.Fatal(err)
			}
			setBackupTestPassword(t, a, "synthetic snapshot password")
			a.config().BackupWorkspace = privateBackupTestDir(t)
			a.config().MaildirRoot = t.TempDir()
			target := []string{source.Targets[0].ID}
			if _, err := a.enqueueBackupSnapshot(ctx, "actor", "prune-active-snapshot", target, revision, backupTestRecipient(t, a)); err != nil {
				t.Fatal(err)
			}
			lease, err := a.claimBackupUpload(ctx)
			if err != nil || lease == nil {
				t.Fatal("claim", err)
			}
			other := cloneTestApp(a)
			other.db, err = sql.Open("sqlite", sqliteDSN(a.config().DBPath))
			if err != nil {
				t.Fatal(err)
			}
			defer other.db.Close()
			admit := func() error {
				if resume {
					_, err := other.resumeBackupUpload(ctx, source.ID, "actor", revision)
					return err
				}
				_, err := other.enqueueBackupUpload(ctx, "actor", "prune-concurrent-upload", source.Artifact.ID, target, revision)
				return err
			}
			var admissionErr error
			n, err := catalog.PruneWithProtection(ctx, dir, 1, key, backupMaxBytes, func() (map[string]struct{}, error) {
				protected, err := a.backupProtectedArtifacts(ctx, *lease, fresh.ID)
				if err == nil {
					admissionErr = admit()
				}
				return protected, err
			})
			if err != nil || n != 1 || !errors.Is(admissionErr, errBackupConflict) {
				t.Fatalf("pruned=%d err=%v concurrent admission=%v", n, err, admissionErr)
			}
			if registry, _, err := a.backupRegistry(ctx); err != nil || len(registry.Pending) != 0 {
				t.Fatal("queued a removed artifact", err)
			}
			if err := admit(); !errors.Is(err, errBackupExecution) {
				t.Fatal("retry should recheck missing artifact", err)
			}
			if _, err := other.enqueueBackupUpload(ctx, "actor", "prune-after-unlock", fresh.ID, target, revision); err != nil {
				t.Fatal("admission did not reopen", err)
			}
		})
	}
}
