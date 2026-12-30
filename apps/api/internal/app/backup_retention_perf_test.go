package app

import (
	"context"
	"testing"

	"blue-mail-api/internal/backup/storage"
)

// Exercise a complete retention pass with one protected copy and one deletion.
// Only the provider is simulated. The final delete must call its live guard.
func seedRetentionPass(tb testing.TB, a *App) (run, reset func()) {
	tb.Helper()
	ctx := tb.Context()
	entry, records, _ := backupJobFixture(tb, a)
	id := records[0].Config.ID
	old := retentionHistoryFixture(tb, a, entry, records, 1)
	retentionHistoryFixture(tb, a, entry, records, 2)
	_, before, err := a.backupReadJob(ctx, old.ID)
	if err != nil {
		tb.Fatal(err)
	}
	_, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	if err := a.saveBackupRetention(ctx, id, backupRetentionRequest{Revision: backupRevision(raw), KeepLast: 2, Confirm: true}); err != nil {
		tb.Fatal(err)
	}
	job, err := a.enqueueBackupUpload(ctx, "actor", "retention-pass-fixture", entry.ID, []string{id})
	if err != nil {
		tb.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		tb.Fatal("claim", err)
	}
	a.backupVerifyRemote = func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error {
		return nil
	}
	a.backupDeleteRemote = func(ctx context.Context, _ storage.Destination, object, _ string, _ int64, _ storage.Credentials, guard func(context.Context) error) error {
		if object != old.Results[0].ObjectKey {
			tb.Fatal("wrong candidate")
		}
		return guard(ctx)
	}
	now := a.now().UTC()
	results := []storage.Result{{DestinationID: id, State: "succeeded", ObjectKey: "synthetic/new.age", CompletedAt: &now}}
	return func() {
			summary := a.runBackupRetention(ctx, *lease, job, results)
			if len(summary) != 1 || summary[0].Deleted != 1 || summary[0].ErrorCode != "" {
				tb.Fatal(summary)
			}
		}, func() {
			if _, err := a.db.Exec("UPDATE system_settings SET value=? WHERE key=?", before, backupJobPrefix+old.ID); err != nil {
				tb.Fatal(err)
			}
		}
}

func BenchmarkBackupRetentionPass(b *testing.B) {
	a, counts := countedAdminApp(b)
	run, reset := seedRetentionPass(b, a)
	reads, writes := 0, 0
	for b.Loop() {
		*counts = adminSQLCounts{}
		run()
		reads += counts.reads
		writes += counts.writes
		b.StopTimer()
		reset()
		b.StartTimer()
	}
	b.ReportMetric(float64(reads)/float64(b.N), "reads/op")
	b.ReportMetric(float64(writes)/float64(b.N), "writes/op")
}

func TestBackupRetentionPassQueries(t *testing.T) {
	a, counts := countedAdminApp(t)
	run, _ := seedRetentionPass(t, a)
	*counts = adminSQLCounts{}
	run()
	// Save the new receipt, scan history, mark pending, check the guard and
	// persist the terminal receipt. The pending write and delete guard read the
	// policy alongside the lease and receipts.
	if counts.reads != 9 || counts.writes != 6 {
		t.Fatalf("retention SQL=%+v", *counts)
	}
}
