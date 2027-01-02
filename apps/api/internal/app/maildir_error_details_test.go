package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMaildirScanErrorDetailsBounded(t *testing.T) {
	a, _, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	const failures = 40
	for i := range failures {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("broken-%03d", i)), []byte("malformed header"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	counts, err := a.syncMaildirOnceTracked(t.Context(), time.Second)
	if err != nil || counts.FileErrors != failures {
		t.Fatalf("file errors=%d err=%v, want %d", counts.FileErrors, err, failures)
	}
	if len(counts.fileErrorDetails) > maxMaildirRecentErrors+1 {
		t.Errorf("retained %d error details, want at most %d", len(counts.fileErrorDetails), maxMaildirRecentErrors+1)
	}
	health := a.maildirHealth.snapshot(*a.config())
	if health.LastRun == nil || health.LastRun.Status != "partial" || health.LastRun.Counts.FileErrors != failures || health.Summary.FileErrors != failures {
		t.Fatalf("unexpected health %+v", health)
	}
	if !strings.Contains(health.LastError, "broken-000") {
		t.Errorf("first error changed: %q", health.LastError)
	}
	if len(health.RecentErrors) != maxMaildirRecentErrors {
		t.Fatalf("recent errors=%d", len(health.RecentErrors))
	}
	for i, detail := range health.RecentErrors {
		if !strings.Contains(detail, fmt.Sprintf("broken-%03d", failures-1-i)) {
			t.Errorf("recent error %d=%q", i, detail)
		}
	}
	if n := len(health.LastRun.Counts.fileErrorDetails); n != 0 {
		t.Errorf("last run retains %d hidden error details", n)
	}
}

func TestMaildirHealthDoesNotRetainFileErrorDetails(t *testing.T) {
	tracker := newMaildirSyncHealthTracker()
	started := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	tracker.markRunStarted(started)
	counts := maildirSyncCounts{FileErrors: 1000}
	for i := range counts.FileErrors {
		counts.fileErrorDetails = append(counts.fileErrorDetails, fmt.Sprint(i))
	}
	tracker.markRunFinished(started.Add(time.Second), counts, nil, nil)
	got := tracker.snapshot(Config{})
	if got.LastRun.Counts.FileErrors != 1000 || got.LastError != "0" {
		t.Fatal("file error count or first detail changed")
	}
	if n := len(got.LastRun.Counts.fileErrorDetails); n != 0 {
		t.Fatalf("health retained %d details after completion", n)
	}
	for i, detail := range got.RecentErrors {
		if want := fmt.Sprint(999 - i); detail != want {
			t.Errorf("recent error %d=%s, want %s", i, detail, want)
		}
	}
}
