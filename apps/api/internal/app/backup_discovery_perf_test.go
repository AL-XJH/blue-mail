package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
	"github.com/go-chi/chi/v5"
)

func seedDiscoveryInventory(tb testing.TB, a *App) (backupJob, []storage.RecoveryIndexEntry) {
	tb.Helper()
	a.updateConfig(func(c *Config) { c.BackupSecretKey = backupTestKey })
	entries := discoveryBenchmarkEntries()
	job := backupJob{Version: 1, ID: "bkj_" + strings.Repeat("a", 32), Kind: "discover", Phase: "completed", Status: "succeeded", Targets: []backupTarget{{ID: "bkd_source"}}, Discovery: &backupDiscoveryState{Count: len(entries), Ready: true, Pages: len(entries) / backupDiscoveryPageSize}}
	if err := a.backupCAS(tb.Context(), a.db, backupJobPrefix+job.ID, "", job); err != nil {
		tb.Fatal(err)
	}
	// Insert in reverse order. The returned inventory must retain page order.
	for i := job.Discovery.Pages - 1; i >= 0; i-- {
		page := backupDiscoveryPage{Version: 1, JobID: job.ID, Page: i, Entries: entries[i*backupDiscoveryPageSize : (i+1)*backupDiscoveryPageSize]}
		if err := a.backupCAS(tb.Context(), a.db, backupDiscoveryPageKey(job.ID, i), "", page); err != nil {
			tb.Fatal(err)
		}
	}
	return job, entries
}

func discoveryInventoryRequest(tb testing.TB, job backupJob, query string) *http.Request {
	tb.Helper()
	r := httptest.NewRequest("GET", "/api/admin/backups/jobs/"+job.ID+"/discovery"+query, nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", job.ID)
	return r.WithContext(context.WithValue(tb.Context(), chi.RouteCtxKey, route))
}

func BenchmarkBackupDiscoveryInventory(b *testing.B) {
	a, counts := countedAdminApp(b)
	job, entries := seedDiscoveryInventory(b, a)
	id := discoveryEntryID(entries[len(entries)-1])
	b.Run("restoreLookup", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			if entry, _, err := a.readBackupDiscoveryEntry(b.Context(), job, id); err != nil || entry.ObjectKey != entries[len(entries)-1].ObjectKey {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	})
	b.Run("filteredList", func(b *testing.B) {
		req := discoveryInventoryRequest(b, job, "?from=2026-03-01")
		*counts = adminSQLCounts{}
		for b.Loop() {
			w := httptest.NewRecorder()
			a.handleBackupDiscoveryResults(w, req)
			if w.Code != 200 {
				b.Fatal(w.Code)
			}
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	})
}

func TestBackupDiscoveryInventoryReadCounts(t *testing.T) {
	a, counts := countedAdminApp(t)
	job, entries := seedDiscoveryInventory(t, a)
	list := func(query string, wantStatus int) []backupDiscoveryItem {
		t.Helper()
		*counts = adminSQLCounts{}
		w := httptest.NewRecorder()
		a.handleBackupDiscoveryResults(w, discoveryInventoryRequest(t, job, query))
		var page struct{ Items []backupDiscoveryItem }
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != wantStatus || counts.reads != 2 || counts.writes != 0 {
			t.Fatal(query, err, w.Code, *counts)
		}
		return page.Items
	}
	list("?includeSummary=true", 200)
	items := list("?from=2026-03-01", 200)
	if len(items) != 32 {
		t.Fatal(len(items))
	}
	for i, item := range items {
		if discoveryEntryID(entries[i]) != item.ID {
			t.Fatal("unexpected order", i)
		}
	}
	*counts = adminSQLCounts{}
	id := discoveryEntryID(entries[95])
	entry, guard, err := a.readBackupDiscoveryEntry(t.Context(), job, id)
	if err != nil || entry.ObjectKey != entries[95].ObjectKey || guard.key != backupDiscoveryPageKey(job.ID, 2) || counts.reads != 1 || counts.writes != 0 {
		t.Fatal(err, *counts)
	}
	guard.value.Entries[0] = entries[0]
	if err := a.backupCAS(t.Context(), a.db, guard.key, guard.raw, guard.value); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.readBackupDiscoveryEntry(t.Context(), job, discoveryEntryID(entries[0])); err != errBackupRestoreSource {
		t.Fatal("duplicate across pages accepted", err)
	}
	if got := list("?from=2026-03-01", 409); len(got) != 0 {
		t.Fatal("partial inventory")
	}
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", guard.key); err != nil {
		t.Fatal(err)
	}
	if got := list("", 200); len(got) != 32 {
		t.Fatal("unfiltered list must only read the requested page")
	}
	if got := list("?from=2026-03-01", 409); len(got) != 0 {
		t.Fatal("missing page accepted")
	}
	if got := list("?includeSummary=true&originalDestinationId=missing", 409); len(got) != 0 {
		t.Fatal("incomplete summary accepted")
	}
}

func discoveryBenchmarkEntries() []storage.RecoveryIndexEntry {
	entries := make([]storage.RecoveryIndexEntry, backupDiscoveryMaxEntries)
	stamp := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for i := range entries {
		entries[i] = storage.RecoveryIndexEntry{Version: 1, DestinationID: "bkd_source", Type: "s3", Location: strings.Repeat("a", 64), ObjectKey: fmt.Sprintf("blue-mail-%032x.age", i), SHA256: strings.Repeat("b", 64), Bytes: 1024, CompletedAt: stamp.Add(time.Duration(i) * time.Second)}
	}
	return entries
}

func seedDiscoveryPublication(tb testing.TB, a *App) (backupLease, []storage.RecoveryIndexEntry, func()) {
	tb.Helper()
	ctx := tb.Context()
	entries := discoveryBenchmarkEntries()
	_, records, _ := backupJobFixture(tb, a)
	_, vault, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	job, err := a.enqueueBackupDiscovery(ctx, "actor", backupDiscoveryRequest{DestinationID: records[0].Config.ID, DestinationsRevision: backupRevision(vault), RequestID: "discovery-publication-bench"})
	if err != nil {
		tb.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil || lease.ID != job.ID {
		tb.Fatal("claim", err)
	}
	_, raw, err := a.backupReadJob(ctx, job.ID)
	if err != nil {
		tb.Fatal(err)
	}
	return *lease, entries, func() {
		if _, err := a.db.Exec("DELETE FROM system_settings WHERE key LIKE ?", backupDiscoveryPrefix+job.ID+".%"); err != nil {
			tb.Fatal(err)
		}
		if _, err := a.db.Exec("UPDATE system_settings SET value=? WHERE key=?", raw, backupJobPrefix+job.ID); err != nil {
			tb.Fatal(err)
		}
	}
}

func BenchmarkBackupDiscoveryPublication(b *testing.B) {
	a, counts := countedAdminApp(b)
	lease, entries, reset := seedDiscoveryPublication(b, a)
	reads, writes := 0, 0
	for b.Loop() {
		*counts = adminSQLCounts{}
		if err := a.publishBackupDiscovery(b.Context(), lease, entries); err != nil {
			b.Fatal(err)
		}
		reads += counts.reads
		writes += counts.writes
		b.StopTimer()
		reset()
		b.StartTimer()
	}
	b.ReportMetric(float64(reads)/float64(b.N), "reads/op")
	b.ReportMetric(float64(writes)/float64(b.N), "writes/op")
}

func TestBackupDiscoveryPublicationBatch(t *testing.T) {
	a, counts := countedAdminApp(t)
	lease, entries, _ := seedDiscoveryPublication(t, a)
	ctx := t.Context()
	key := backupDiscoveryPageKey(lease.ID, 2)
	if err := a.backupCAS(ctx, a.db, key, "", backupDiscoveryPage{Version: 1, JobID: lease.ID, Page: 2}); err != nil {
		t.Fatal(err)
	}
	before, err := a.backupRaw(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.publishBackupDiscovery(ctx, lease, entries); !errors.Is(err, errBackupConflict) {
		t.Fatal("partial batch accepted", err)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM system_settings WHERE key LIKE ?", backupDiscoveryPrefix+lease.ID+".%").Scan(&count); err != nil || count != 1 {
		t.Fatal("partial pages persisted", count, err)
	}
	if after, err := a.backupRaw(ctx, key); err != nil || after != before {
		t.Fatal("original page changed", err)
	}
	if job, _, err := a.backupReadJob(ctx, lease.ID); err != nil || job.Discovery.Ready {
		t.Fatal("conflict published ready", err)
	}
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", key); err != nil {
		t.Fatal(err)
	}
	*counts = adminSQLCounts{}
	if err := a.publishBackupDiscovery(ctx, lease, entries); err != nil || counts.reads != 3 || counts.writes != 3 {
		t.Fatalf("SQL=%+v err=%v", *counts, err)
	}
	for i := range 4 {
		var page backupDiscoveryPage
		if _, err := a.backupRead(ctx, backupDiscoveryPageKey(lease.ID, i), &page); err != nil || page.JobID != lease.ID || page.Page != i || len(page.Entries) != backupDiscoveryPageSize || page.Entries[0].ObjectKey != entries[i*backupDiscoveryPageSize].ObjectKey {
			t.Fatalf("page %d err=%v", i, err)
		}
	}
}

func TestBackupDiscoveryFinishQueryCount(t *testing.T) {
	a, counts := countedAdminApp(t)
	lease, _, _ := seedDiscoveryPublication(t, a)
	ctx := t.Context()
	*counts = adminSQLCounts{}
	if err := a.finishBackupUpload(ctx, lease, nil, "discovery_failed"); err != nil {
		t.Fatal(err)
	}
	if counts.reads != 1 || counts.writes != 2 {
		t.Fatalf("discovery finish SQL: reads=%d writes=%d, want 1 read and 2 writes", counts.reads, counts.writes)
	}
	if job, _, err := a.backupReadJob(ctx, lease.ID); err != nil || job.Status != "failed" || job.ErrorCode != "discovery_failed" {
		t.Fatalf("discovery finish status=%q errorCode=%q err=%v", job.Status, job.ErrorCode, err)
	}
}
