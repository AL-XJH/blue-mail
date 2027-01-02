package app

import (
	"errors"
	"testing"
	"time"
)

func TestMaildirHealthNextRunUsesCurrentInterval(t *testing.T) {
	for _, runErr := range []error{nil, errors.New("scan unavailable")} {
		name := "success"
		if runErr != nil {
			name = "failed"
		}
		t.Run(name, func(t *testing.T) {
			tracker := newMaildirSyncHealthTracker()
			finished := time.Date(2027, 1, 1, 9, 0, 0, 123, time.UTC)
			previousNext := finished.Add(5 * time.Second)
			tracker.markWorkerStarted(nil)
			tracker.markRunStarted(finished.Add(-time.Second))
			tracker.markRunFinished(finished, maildirSyncCounts{}, runErr, &previousNext)
			for _, seconds := range []int{300, 1, 0, -1, 5} {
				cfg := Config{MaildirRoot: "/mail", MaildirScanSeconds: seconds}
				got := tracker.snapshot(cfg)
				interval := seconds
				if interval <= 0 {
					interval = defaultMaildirScanSeconds
				}
				want := finished.Add(time.Duration(interval) * time.Second)
				if got.ScanSeconds != interval || got.NextRunAt == nil || !got.NextRunAt.Equal(want) {
					t.Fatalf("configured=%d: scanSeconds=%d next=%v, want %v", seconds, got.ScanSeconds, got.NextRunAt, want)
				}
				if workerRunDue(finished, time.Duration(interval)*time.Second, want.Add(-time.Nanosecond)) ||
					!workerRunDue(finished, time.Duration(interval)*time.Second, want) {
					t.Fatal("health deadline differs from scheduler deadline")
				}
				// A response must not share a mutable deadline with the tracker.
				*got.NextRunAt = time.Time{}
			}
		})
	}
}

func TestMaildirHealthWaitingUsesWorkerCompletion(t *testing.T) {
	tracker := newMaildirSyncHealthTracker()
	cfg := Config{MaildirRoot: "/mail", MaildirScanSeconds: 300}
	finished := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	previousNext := finished.Add(5 * time.Second)
	tracker.markWorkerStarted(nil)
	tracker.markRunStarted(finished.Add(-time.Second))
	tracker.markRunFinished(finished, maildirSyncCounts{Imported: 1}, nil, &previousNext)
	// Publishing the completed scan's event can take time before the worker waits.
	waiting := finished.Add(2 * time.Second)
	tracker.markWorkerWaiting(waiting)
	health := tracker.snapshot(cfg)
	want := waiting.Add(300 * time.Second)
	if health.NextRunAt == nil || !health.NextRunAt.Equal(want) {
		t.Fatalf("next=%v, want worker deadline %v", health.NextRunAt, want)
	}
	if !health.LastRun.FinishedAt.Equal(finished) || health.LastRun.DurationMs != 1000 {
		t.Fatal("scheduling changed the recorded scan duration")
	}
	tracker.markRunStarted(want)
	tracker.markWorkerWaiting(waiting)
	if got := tracker.snapshot(cfg); got.NextRunAt != nil {
		t.Fatal("running scan has a next deadline")
	}
	tracker.markRunFinished(want.Add(time.Second), maildirSyncCounts{}, nil, &want)
	tracker.markWorkerStopped()
	tracker.markWorkerWaiting(waiting)
	if got := tracker.snapshot(cfg); got.NextRunAt != nil || got.WorkerStarted {
		t.Fatal("stopped worker has a next deadline")
	}
}
