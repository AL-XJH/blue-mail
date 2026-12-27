package app

import (
	"blue-mail-api/internal/backup/storage"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBackupQueueSnapshotLifecycle(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	ctx := t.Context()
	const route = "/api/admin/backups/queue"
	if status := admin.do("GET", route, nil, nil); status != 503 {
		t.Fatal("missing key", status)
	}
	entry, records, _ := backupJobFixture(t, a)
	bearer := &testClient{t: t, server: admin.server, bearer: createTestAPIToken(t, admin, "queue")}
	if status := bearer.do("GET", route, nil, nil); status != 401 {
		t.Fatal("bearer-only request", status)
	}
	read := func(private ...string) backupQueueView {
		t.Helper()
		r := httptest.NewRequest("GET", route, nil)
		r.AddCookie(admin.cookie)
		w := httptest.NewRecorder()
		a.Router().ServeHTTP(w, r)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("queue HTTP %d", w.Code)
		}
		for _, secret := range append(private, "workerToken", "fingerprint", "example.invalid", entry.ID, entry.SHA256) {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("private field in queue response")
			}
		}
		var out backupQueueView
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := read(); got.Active != nil || got.Pending == nil || len(got.Pending) != 0 || got.QueueSlots != 16 || got.QueueLimit != 16 || got.RestoreBusy {
		t.Fatal(got)
	}
	jobs := make([]backupJob, 3)
	for i := range jobs {
		job, err := a.enqueueBackupUpload(ctx, "admin", fmt.Sprintf("queue-snapshot-%03d", i), entry.ID, []string{records[0].Config.ID})
		if err != nil {
			t.Fatal(err)
		}
		jobs[i] = job
	}
	if got := read(); got.Active != nil || !got.RestoreBusy || got.QueueSlots != 13 || len(got.Pending) != 3 || got.Pending[0].ID != jobs[0].ID || got.Pending[2].Position != 3 {
		t.Fatal(got)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	if err := a.cancelBackupUpload(ctx, jobs[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := a.cancelBackupUpload(ctx, lease.ID); err != nil {
		t.Fatal(err)
	}
	got := read(lease.Token, jobs[0].RequestFingerprint, jobs[0].Targets[0].Fingerprint)
	if got.Active == nil || got.Active.ID != jobs[0].ID || !got.Active.CancelRequested || got.Active.Phase != "uploading" || got.Active.StartedAt == nil || got.ActiveLeaseExpired || got.QueueSlots != 15 || len(got.Pending) != 1 || got.Pending[0].ID != jobs[2].ID || got.Pending[0].Position != 1 {
		t.Fatal(got)
	}
	a.setNow(func() time.Time { return lease.Until })
	if got := read(); !got.ActiveLeaseExpired || !got.RestoreBusy || got.Active == nil {
		t.Fatal(got)
	}
	if registry, _, err := a.backupRegistry(ctx); err != nil || registry.Active == nil || registry.Active.Token != lease.Token {
		t.Fatal("read changed expired lease", err)
	}
}

func TestBackupQueueSnapshotBoundedReadsAndUnavailableSlots(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	for i := range backupQueueLimit {
		job, err := a.enqueueBackupUpload(ctx, "admin", fmt.Sprintf("queue-inventory-%03d", i), entry.ID, []string{records[0].Config.ID})
		if err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if _, err := a.db.Exec("UPDATE system_settings SET value='unreadable' WHERE key=?", backupJobPrefix+job.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	*counts = adminSQLCounts{}
	got, err := a.backupQueueSnapshot(ctx)
	if err != nil || counts.reads != 2 || counts.writes != 0 || got.QueueSlots != 0 || len(got.Pending) != backupQueueLimit {
		t.Fatal(got, err, *counts)
	}
	for i, item := range got.Pending {
		if item.Position != i+1 || item.Unavailable != (i == 2) || (item.Kind == "upload") != (i != 2) {
			t.Fatal(item)
		}
	}
}

func TestBackupQueueTransferProgressAcrossResume(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	ctx := t.Context()
	entry, records, _ := backupJobFixture(t, a)
	ids := []string{records[0].Config.ID, records[1].Config.ID}
	job, err := a.enqueueBackupUpload(ctx, "actor", "queue-progress-example", entry.ID, ids)
	if err != nil {
		t.Fatal(err)
	}
	check := func(active bool, completed int, reported int64) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/admin/backups/queue", nil)
		req.AddCookie(admin.cookie)
		rec := httptest.NewRecorder()
		a.Router().ServeHTTP(rec, req)
		var out backupQueueView
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatal("queue status", rec.Code)
		}
		for _, private := range []string{ids[0], ids[1], entry.ID, entry.SHA256, "private-upload-id", "private-object-key"} {
			if strings.Contains(rec.Body.String(), private) {
				t.Fatal("private transfer data in queue response")
			}
		}
		item := out.Active
		if !active {
			if len(out.Pending) != 1 {
				t.Fatal("expected one pending job")
			}
			item = &out.Pending[0]
		}
		want := backupQueueTransferProgress{TotalTargets: 2, TotalBytes: entry.Bytes * 2, CompletedTargets: completed, ReportedBytes: reported}
		if item == nil || item.ID != job.ID || item.TransferProgress == nil || *item.TransferProgress != want {
			t.Fatalf("got %+v want %+v", item, want)
		}
	}
	check(false, 0, 0)
	claim := func() backupTransferStore {
		t.Helper()
		lease, err := a.claimBackupUpload(ctx)
		if err != nil || lease == nil {
			t.Fatal("claim", err)
		}
		return backupTransferStore{app: a, lease: *lease}
	}
	store := claim()
	cp := storage.Checkpoint{Version: 1, Type: "s3", SHA256: entry.SHA256, Bytes: entry.Bytes, Phase: "uploading", Offset: 3, UploadID: "private-upload-id"}
	if err := store.Save(ctx, ids[0], cp); err != nil {
		t.Fatal(err)
	}
	check(true, 0, 3)
	now := a.now().UTC()
	// The WebDAV receipt has no associated transfer checkpoint.
	results := []storage.Result{{DestinationID: ids[0], State: "failed"}, {DestinationID: ids[1], State: "succeeded", ObjectKey: "private-object-key", CompletedAt: &now}}
	if err := a.finishBackupUpload(ctx, store.lease, results, "upload_failed"); err != nil {
		t.Fatal(err)
	}
	_, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.resumeBackupUpload(ctx, job.ID, "actor", backupRevision(raw)); err != nil {
		t.Fatal(err)
	}
	check(false, 1, entry.Bytes+3)
	store = claim()
	cp.Phase, cp.Offset = "completing", entry.Bytes
	if err := store.Save(ctx, ids[0], cp); err != nil {
		t.Fatal(err)
	}
	check(true, 1, 2*entry.Bytes)
	cp.Phase = "completed"
	if err := store.Save(ctx, ids[0], cp); err != nil {
		t.Fatal(err)
	}
	check(true, 2, 2*entry.Bytes)
}

func TestBackupQueueTransferProgressApplicability(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	entry, _, _ := backupJobFixture(t, a)
	job := backupJob{Artifact: entry, Targets: []backupTarget{{ID: "dest"}}, Results: []storage.Result{{DestinationID: "dest", State: "succeeded"}}, Transfers: map[string]backupTransferProgress{"dest": {Phase: "completed", Bytes: entry.Bytes, Total: entry.Bytes}}}
	for _, kind := range []string{"", "upload", "snapshot", "restore", "discover"} {
		job.Kind = kind
		p := queueTransferProgress(job)
		if kind == "restore" || kind == "discover" {
			if p != nil {
				t.Fatal("unexpected progress for", kind)
			}
			continue
		}
		if p == nil || p.CompletedTargets != 1 || p.ReportedBytes != entry.Bytes {
			t.Fatal("duplicate receipt", kind, p)
		}
	}
	job.Kind = "snapshot"
	job.Artifact.ID = ""
	if queueTransferProgress(job) != nil {
		t.Fatal("snapshot has no published artifact")
	}
}
