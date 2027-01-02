package app

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxMaildirRecentErrors = 10

type maildirSyncCounts struct {
	DirectoriesChecked int      `json:"directoriesChecked"`
	DirectoriesScanned int      `json:"directoriesScanned"`
	FilesScanned       int      `json:"filesScanned"`
	Imported           int      `json:"imported"`
	Updated            int      `json:"updated"`
	Backfilled         int      `json:"backfilled"`
	Cleaned            int      `json:"cleaned"`
	FileErrors         int      `json:"fileErrors"`
	fileErrorDetails   []string `json:"-"`
	// affectedMailboxIDs and broadcast decide who the sync event reaches. A run that
	// only touched known mailboxes notifies just those audiences; a change that cannot
	// be attributed to a mailbox — unregistered catch-all mail, the SQLite-to-Maildir
	// backfill — falls back to notifying every subscriber, as it always did.
	affectedMailboxIDs map[string]struct{} `json:"-"`
	broadcast          bool                `json:"-"`
}

func (c maildirSyncCounts) total() int {
	return c.Imported + c.Backfilled + c.Cleaned
}

// Keep the first error for the run status and the most recent errors for health.
func (c *maildirSyncCounts) recordFileError(detail string) {
	c.FileErrors++
	const keep = maxMaildirRecentErrors + 1
	if len(c.fileErrorDetails) < keep {
		c.fileErrorDetails = append(c.fileErrorDetails, detail)
		return
	}
	copy(c.fileErrorDetails[1:], c.fileErrorDetails[2:])
	c.fileErrorDetails[keep-1] = detail
}

// clientVisibleChanges counts the changes a connected client could observe.
//
// The backfill is excluded on purpose: it copies rows that are already in the database
// out to Maildir, so it never gives a browser anything new to fetch. Publishing on it
// meant that on any deployment with a populated database the first scan broadcast to
// everyone, which is exactly the fan-out the targeting is meant to avoid.
//
// Updated is included: a flag flipped by an external MUA (seen / starred) changes
// what the client renders even though no row was added or removed.
func (c maildirSyncCounts) clientVisibleChanges() int {
	return c.Imported + c.Updated + c.Cleaned
}

func (c *maildirSyncCounts) markMailbox(id string) {
	if strings.TrimSpace(id) == "" {
		c.broadcast = true
		return
	}
	if c.affectedMailboxIDs == nil {
		c.affectedMailboxIDs = map[string]struct{}{}
	}
	c.affectedMailboxIDs[id] = struct{}{}
}

type maildirSyncRun struct {
	StartedAt  time.Time         `json:"startedAt"`
	FinishedAt *time.Time        `json:"finishedAt,omitempty"`
	DurationMs int64             `json:"durationMs"`
	Status     string            `json:"status"`
	Error      string            `json:"error,omitempty"`
	Counts     maildirSyncCounts `json:"counts"`
}

type maildirSyncHealthResponse struct {
	Configured    bool              `json:"configured"`
	Enabled       bool              `json:"enabled"`
	Root          string            `json:"root"`
	ScanSeconds   int               `json:"scanSeconds"`
	WorkerStarted bool              `json:"workerStarted"`
	Running       bool              `json:"running"`
	CurrentRun    *maildirSyncRun   `json:"currentRun,omitempty"`
	LastRun       *maildirSyncRun   `json:"lastRun,omitempty"`
	LastError     string            `json:"lastError,omitempty"`
	NextRunAt     *time.Time        `json:"nextRunAt,omitempty"`
	RecentErrors  []string          `json:"recentErrors"`
	Summary       maildirSyncCounts `json:"summary"`
}

type maildirSyncHealthTracker struct {
	mu            sync.Mutex
	workerStarted bool
	running       bool
	current       *maildirSyncRun
	lastRun       *maildirSyncRun
	lastError     string
	nextRunAt     *time.Time
	nextRunBase   *time.Time
	recentErrors  []string
	summary       maildirSyncCounts
}

func newMaildirSyncHealthTracker() *maildirSyncHealthTracker {
	return &maildirSyncHealthTracker{}
}

func (h *maildirSyncHealthTracker) markWorkerStarted(nextRunAt *time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.workerStarted = true
	h.nextRunAt = cloneTimePtr(nextRunAt)
	h.nextRunBase = nil
}

func (h *maildirSyncHealthTracker) markWorkerStopped() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.workerStarted = false
	h.nextRunAt = nil
	h.nextRunBase = nil
	// worker 在 run 中途退出（panic 被 recover）时，running/current 不能在
	// /health 里永远显示「正在跑」。
	if h.running {
		h.running = false
		h.current = nil
		h.pushRecentError("worker exited during a sync run")
	}
}

func (h *maildirSyncHealthTracker) markRunStarted(startedAt time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	run := &maildirSyncRun{StartedAt: startedAt.UTC(), Status: "running"}
	h.running = true
	h.current = run
	h.nextRunAt = nil
	h.nextRunBase = nil
}

func (h *maildirSyncHealthTracker) markRunFinished(finishedAt time.Time, counts maildirSyncCounts, err error, nextRunAt *time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	run := h.current
	if run == nil {
		run = &maildirSyncRun{StartedAt: finishedAt.UTC()}
	}
	finished := finishedAt.UTC()
	run.FinishedAt = &finished
	run.DurationMs = finished.Sub(run.StartedAt).Milliseconds()
	run.Counts = counts
	run.Counts.fileErrorDetails = nil
	run.Status = "success"
	run.Error = ""
	if err != nil {
		run.Status = "error"
		run.Error = err.Error()
		h.lastError = run.Error
		h.pushRecentError(run.Error)
	} else if counts.FileErrors > 0 {
		run.Status = "partial"
		if len(counts.fileErrorDetails) > 0 {
			run.Error = counts.fileErrorDetails[0]
			h.lastError = run.Error
		}
		recent := counts.fileErrorDetails
		if len(recent) > maxMaildirRecentErrors {
			recent = recent[len(recent)-maxMaildirRecentErrors:]
		}
		for _, detail := range recent {
			h.pushRecentError(detail)
		}
	} else {
		h.lastError = ""
	}
	h.summary.FilesScanned += counts.FilesScanned
	h.summary.DirectoriesChecked += counts.DirectoriesChecked
	h.summary.DirectoriesScanned += counts.DirectoriesScanned
	h.summary.Imported += counts.Imported
	h.summary.Updated += counts.Updated
	h.summary.Backfilled += counts.Backfilled
	h.summary.Cleaned += counts.Cleaned
	h.summary.FileErrors += counts.FileErrors
	h.running = false
	h.current = nil
	h.lastRun = cloneMaildirSyncRun(run)
	h.nextRunAt = cloneTimePtr(nextRunAt)
	h.nextRunBase = nil
	if nextRunAt != nil {
		h.nextRunBase = &finished
	}
}

// Use the same completion point as the worker, including event publication.
func (h *maildirSyncHealthTracker) markWorkerWaiting(finishedAt time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.nextRunAt != nil {
		h.nextRunBase = cloneTimePtr(&finishedAt)
	}
}

func (h *maildirSyncHealthTracker) snapshot(cfg Config) maildirSyncHealthResponse {
	root := strings.TrimSpace(cfg.MaildirRoot)
	scanSeconds := cfg.MaildirScanSeconds
	if scanSeconds <= 0 {
		scanSeconds = defaultMaildirScanSeconds
	}
	out := maildirSyncHealthResponse{
		Configured:  root != "",
		Enabled:     root != "",
		Root:        root,
		ScanSeconds: scanSeconds,
	}
	if h == nil {
		return out
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out.WorkerStarted = h.workerStarted
	out.Running = h.running
	out.CurrentRun = cloneMaildirSyncRun(h.current)
	out.LastRun = cloneMaildirSyncRun(h.lastRun)
	out.LastError = h.lastError
	out.NextRunAt = cloneTimePtr(h.nextRunAt)
	if h.nextRunBase != nil {
		next := h.nextRunBase.Add(time.Duration(scanSeconds) * time.Second)
		out.NextRunAt = &next
	}
	out.RecentErrors = append([]string(nil), h.recentErrors...)
	out.Summary = h.summary
	return out
}

func (h *maildirSyncHealthTracker) pushRecentError(value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	h.recentErrors = append([]string{value}, h.recentErrors...)
	if len(h.recentErrors) > maxMaildirRecentErrors {
		h.recentErrors = h.recentErrors[:maxMaildirRecentErrors]
	}
}

func cloneMaildirSyncRun(in *maildirSyncRun) *maildirSyncRun {
	if in == nil {
		return nil
	}
	out := *in
	out.FinishedAt = cloneTimePtr(in.FinishedAt)
	return &out
}

func cloneTimePtr(in *time.Time) *time.Time {
	if in == nil {
		return nil
	}
	out := in.UTC()
	return &out
}

func (a *App) handleMaildirSyncHealth(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, a.maildirHealth.snapshot(*a.config()))
}
