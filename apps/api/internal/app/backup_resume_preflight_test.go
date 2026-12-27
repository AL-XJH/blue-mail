package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blue-mail-api/internal/backup/storage"
)

func TestBackupResumePreflightReadOnlyAndRedacted(t *testing.T) {
	a, job, revision := partialTransferFixture(t)
	admin := backupLoggedInAdmin(t, a)
	ctx := t.Context()
	path := "/api/admin/backups/jobs/" + job.ID + "/resume"
	key := backupTransferPrefix + job.ID + "." + job.Results[1].DestinationID
	var cp storage.Checkpoint
	raw, err := a.backupRead(ctx, key, &cp)
	if err != nil {
		t.Fatal(err)
	}
	cp.UploadID = "private-checkpoint-marker"
	if err := a.backupCAS(ctx, a.db, key, raw, cp); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		_, registry, err := a.backupRegistry(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, jobRaw, err := a.backupReadJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		checkpoint, err := a.backupRead(ctx, key, &storage.Checkpoint{})
		if err != nil {
			t.Fatal(err)
		}
		_, vault, err := a.loadBackupDestinationState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return jsonEncode([]string{registry, jobRaw, checkpoint, vault})
	}
	before := snapshot()
	payload := map[string]string{"destinationsRevision": revision}
	check := func(want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", path+"/preflight", strings.NewReader(jsonEncode(payload)))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(admin.cookie)
		w := httptest.NewRecorder()
		a.Router().ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("got %d want %d", w.Code, want)
		}
		response := w.Body.String()
		for _, private := range []string{a.config().BackupArtifactDir, cp.UploadID, job.Results[0].ObjectKey, job.Targets[0].Fingerprint, "uploadId", "credentials", "workerToken", "private-input"} {
			if strings.Contains(response, private) {
				t.Fatal("preflight exposed private metadata")
			}
		}
		return response
	}
	var result struct {
		JobID                           string
		ArtifactBytes                   int64
		Targets                         []backupResumeTarget
		RemainingAttempts, QueueSlots   int
		RemoteVerified, ContentVerified *bool
	}
	if err := json.Unmarshal([]byte(check(200)), &result); err != nil {
		t.Fatal(err)
	}
	if result.JobID != job.ID || result.ArtifactBytes != job.Artifact.Bytes || result.RemainingAttempts != 10 || result.QueueSlots != 16 || result.RemoteVerified == nil || *result.RemoteVerified || result.ContentVerified == nil || *result.ContentVerified || len(result.Targets) != 2 {
		t.Fatalf("unexpected plan %+v", result)
	}
	for _, target := range result.Targets {
		switch target.DestinationID {
		case job.Results[0].DestinationID:
			if target.Action != "skip" || target.CheckpointBytes != nil {
				t.Fatal(target)
			}
		case job.Results[1].DestinationID:
			if target.Action != "retry" || target.CheckpointBytes == nil || *target.CheckpointBytes != 1 {
				t.Fatal(target)
			}
		default:
			t.Fatal(target)
		}
	}
	payload["endpoint"] = "private-input"
	check(400)
	delete(payload, "endpoint")
	payload["destinationsRevision"] = "stale"
	check(409)
	payload["destinationsRevision"] = revision
	if snapshot() != before {
		t.Fatal("preflight changed durable state")
	}
	if code := admin.do("POST", path, payload, nil); code != 202 {
		t.Fatal(code)
	}
	check(409)
	if code := admin.do("POST", path, payload, nil); code != 202 {
		t.Fatal("resume replay", code)
	}
	registry, _, err := a.backupRegistry(ctx)
	if err != nil || len(registry.Pending) != 1 {
		t.Fatal("unexpected pending jobs", err)
	}
}

func TestBackupResumePreflightAndAdmissionRejectSameFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{{"missing-archive", 503}, {"missing-checkpoint", 409}, {"full-queue", 429}} {
		t.Run(tc.name, func(t *testing.T) {
			a, job, revision := partialTransferFixture(t)
			admin := backupLoggedInAdmin(t, a)
			switch tc.name {
			case "missing-archive":
				if err := os.Remove(filepath.Join(a.config().BackupArtifactDir, job.Artifact.ID+".age")); err != nil {
					t.Fatal(err)
				}
			case "missing-checkpoint":
				if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", backupTransferPrefix+job.ID+"."+job.Results[1].DestinationID); err != nil {
					t.Fatal(err)
				}
			case "full-queue":
				registry, raw, err := a.backupRegistry(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				for i := range 16 {
					registry.Pending = append(registry.Pending, fmt.Sprintf("bkj_%032x", i))
				}
				if err := a.backupCAS(t.Context(), a.db, backupRegistryKey, raw, registry); err != nil {
					t.Fatal(err)
				}
			}
			for _, suffix := range []string{"/resume/preflight", "/resume"} {
				if code := admin.do("POST", "/api/admin/backups/jobs/"+job.ID+suffix, map[string]string{"destinationsRevision": revision}, nil); code != tc.status {
					t.Fatalf("%s status=%d want=%d", suffix, code, tc.status)
				}
			}
			stored, _, err := a.backupReadJob(t.Context(), job.ID)
			if err != nil || stored.ResumeCount != 0 || stored.Status != "partial" {
				t.Fatal("attempt consumed", err)
			}
		})
	}
}
