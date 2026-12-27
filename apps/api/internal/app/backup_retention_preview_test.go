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
	if out := get(2); out.CandidateCount != 17 || out.PendingCount != 1 || out.CandidateBytes != 17*entry.Bytes || !out.HasMore || len(out.Items) != 16 || out.Items[0].JobID != jobID(7) || out.Items[15].JobID != jobID(22) {
		t.Fatalf("batch %+v", out)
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
	if _, err := a.db.Exec("UPDATE system_settings SET value='corrupt' WHERE key=?", backupJobPrefix+jobID(7)); err != nil {
		t.Fatal(err)
	}
	if got := client.do("POST", path, backupRetentionRequest{Revision: revision, KeepLast: 1}, nil); got != 503 {
		t.Fatal("partial history", got)
	}
}
