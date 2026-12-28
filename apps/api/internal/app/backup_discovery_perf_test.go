package app

import (
	"context"
	"encoding/json"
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
	entries := make([]storage.RecoveryIndexEntry, backupDiscoveryMaxEntries)
	stamp := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for i := range entries {
		entries[i] = storage.RecoveryIndexEntry{Version: 1, DestinationID: "bkd_source", Type: "s3", Location: strings.Repeat("a", 64), ObjectKey: fmt.Sprintf("blue-mail-%032x.age", i), SHA256: strings.Repeat("b", 64), Bytes: 1024, CompletedAt: stamp.Add(time.Duration(i) * time.Second)}
	}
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
