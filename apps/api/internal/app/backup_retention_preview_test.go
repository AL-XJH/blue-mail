package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func TestBackupRetentionPreview(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	id := records[0].Config.ID
	revision := backupList(t, client).Revision
	target := backupTarget{ID: id, Fingerprint: backupTargetFingerprint(records[0])}
	jobID := func(i int) string { return fmt.Sprintf("bkj_%032x", i) }
	for i := 1; i <= 22; i++ {
		at := a.now().UTC().Add(-time.Duration(i) * time.Hour)
		job := backupJob{Version: 1, ID: jobID(i), CreatedAt: at, Status: "partial", Artifact: entry, Targets: []backupTarget{target}, Results: []storage.Result{{DestinationID: id, State: "succeeded", CompletedAt: &at, ObjectKey: fmt.Sprintf("private-key-%d", i)}}}
		switch i {
		case 1, 2:
			job.Pruned = map[string]backupPruned{id: {State: []string{"pending", "deleted"}[i-1]}}
		case 3:
			job.Targets[0].Fingerprint = "old-location"
		case 4:
			job.Status = "failed"
		case 5:
			job.Results[0].DestinationID = records[1].Config.ID
		}
		if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+job.ID, "", job); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/admin/backups/destinations/" + id + "/retention/preview"
	type preview struct {
		Items []struct {
			JobID   string
			Pending bool
		}
		CandidateCount, PendingCount int
		CandidateBytes               int64
		HasMore                      bool
		NextCursor                   string
		RemoteVerified               *bool
	}
	get := func(keep int) preview {
		t.Helper()
		var raw json.RawMessage
		if code := client.do("POST", path, backupRetentionRequest{Revision: revision, KeepLast: keep}, &raw); code != 200 {
			t.Fatalf("%d: %s", code, raw)
		}
		for _, secret := range []string{"private-key", target.Fingerprint, "objectKey", entry.SHA256} {
			if strings.Contains(string(raw), secret) {
				t.Fatal("private receipt data in preview")
			}
		}
		var out preview
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := get(2); out.CandidateCount != 17 || out.PendingCount != 1 || out.CandidateBytes != 17*entry.Bytes || !out.HasMore || len(out.Items) != 16 || out.Items[0].JobID != jobID(7) || out.Items[15].JobID != jobID(1) || !out.Items[15].Pending {
		t.Fatalf("batch %+v", out)
	}
	first := get(2)
	if first.NextCursor == "" || first.RemoteVerified == nil || *first.RemoteVerified {
		t.Fatal("missing continuation or local-only flag")
	}
	follow := func(keep int, cursor string, want int) preview {
		t.Helper()
		var out preview
		req := map[string]any{"revision": revision, "keepLast": keep, "cursor": cursor}
		if code := client.do("POST", path, req, &out); code != want {
			t.Fatalf("continuation status %d want %d", code, want)
		}
		return out
	}
	last := follow(2, first.NextCursor, 200)
	if last.HasMore || last.NextCursor != "" || last.CandidateCount != 17 || last.CandidateBytes != first.CandidateBytes || last.PendingCount != 1 || len(last.Items) != 1 || last.Items[0].JobID != jobID(22) || last.Items[0].Pending {
		t.Fatalf("unexpected last page %+v", last)
	}
	follow(1, first.NextCursor, 409)
	for _, bad := range []string{"not-a-cursor", "0." + strings.Repeat("a", 64), "1." + strings.Repeat("a", 64), "16.bad"} {
		follow(2, bad, 400)
	}
	if code := client.do("POST", strings.TrimSuffix(path, "/preview"), map[string]any{"revision": revision, "keepLast": 2, "confirm": true, "cursor": first.NextCursor}, nil); code != 400 {
		t.Fatal("preview cursor accepted for save", code)
	}
	if out := get(18); out.HasMore || len(out.Items) != 1 || !out.Items[0].Pending || out.Items[0].JobID != jobID(1) {
		t.Fatalf("pending %+v", out)
	}
	if out := get(0); out.Items == nil || len(out.Items) != 0 || out.CandidateCount != 0 {
		t.Fatalf("off %+v", out)
	}
	if backupList(t, client).Revision != revision {
		t.Fatal("preview changed configuration")
	}
	if job, _, err := a.backupReadJob(t.Context(), jobID(7)); err != nil || len(job.Pruned) != 0 {
		t.Fatal("preview marked a candidate", err)
	}
	for req, want := range map[backupRetentionRequest]int{{Revision: revision, KeepLast: -1}: 400, {Revision: revision, KeepLast: 101}: 400, {Revision: "stale", KeepLast: 1}: 409} {
		if got := client.do("POST", path, req, nil); got != want {
			t.Fatalf("%+v got %d want %d", req, got, want)
		}
	}
	// A worker can change the plan without changing revision or candidate count.
	changed, raw, err := a.backupReadJob(t.Context(), jobID(8))
	if err != nil {
		t.Fatal(err)
	}
	changed.Pruned = map[string]backupPruned{id: {State: "pending"}}
	if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+changed.ID, raw, changed); err != nil {
		t.Fatal(err)
	}
	follow(2, first.NextCursor, 409)
	if updated := get(2); updated.NextCursor == first.NextCursor || updated.CandidateCount != 17 || updated.PendingCount != 2 {
		t.Fatal("plan did not refresh", updated)
	}
	if _, err := a.db.Exec("UPDATE system_settings SET value='corrupt' WHERE key=?", backupJobPrefix+jobID(7)); err != nil {
		t.Fatal(err)
	}
	if got := client.do("POST", path, backupRetentionRequest{Revision: revision, KeepLast: 1}, nil); got != 503 {
		t.Fatal("partial history", got)
	}
}
