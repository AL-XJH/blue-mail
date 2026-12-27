package app

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"blue-mail-api/internal/backup/storage"
)

const restorePreflightPath = "/api/admin/backups/restores/preflight"

func TestBackupRestorePreflightLocalChecks(t *testing.T) {
	a := newTestApp(t)
	source, req, ciphertext := restoreJobFixture(t, a)
	admin := backupLoggedInAdmin(t, a)
	payload := map[string]string{"sourceJobId": source.ID, "destinationId": req.DestinationID, "expectedSHA256": req.ExpectedSHA256, "destinationsRevision": req.DestinationsRevision}
	check := func(want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", restorePreflightPath, strings.NewReader(jsonEncode(payload)))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(admin.cookie)
		w := httptest.NewRecorder()
		a.Router().ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("preflight %d want %d", w.Code, want)
		}
		return w.Body.String()
	}
	if _, err := os.MkdirTemp(a.config().BackupRestoreDir, "retained-"); err != nil {
		t.Fatal(err)
	}
	_, before, err := a.backupRegistry(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stored, raw, err := a.backupReadJob(t.Context(), source.ID)
	if err != nil {
		t.Fatal(err)
	}
	response := check(200)
	for _, secret := range []string{a.config().BackupRestoreDir, stored.Results[0].ObjectKey, stored.Targets[0].Fingerprint, req.Identity, "recipient", "credentials"} {
		if strings.Contains(response, secret) {
			t.Fatal("private preflight data")
		}
	}
	var out struct {
		SourceKind, EncryptionMode            string
		WorkspaceSlots, WorkspaceLimit, Bytes int
		RemoteVerified                        *bool
	}
	if err := json.Unmarshal([]byte(response), &out); err != nil || out.SourceKind != "upload" || out.EncryptionMode != "unknown" || out.WorkspaceSlots != 7 || out.WorkspaceLimit != 8 || out.Bytes != len(ciphertext) || out.RemoteVerified == nil || *out.RemoteVerified {
		t.Fatalf("response %+v err=%v", out, err)
	}
	for _, name := range []string{"identity", "backupPassword", "password", "twoFactorCode", "objectKey", "root"} {
		payload[name] = "private-field"
		if strings.Contains(check(400), "private-field") {
			t.Fatal("echoed unexpected input")
		}
		delete(payload, name)
	}
	payload["destinationsRevision"] = "stale"
	check(409)
	payload["destinationsRevision"] = req.DestinationsRevision
	payload["expectedSHA256"] = strings.Repeat("0", 64)
	check(409)
	payload["expectedSHA256"] = req.ExpectedSHA256
	if _, after, err := a.backupRegistry(t.Context()); err != nil || before != after || len(a.backupRestoreRequests) != 0 {
		t.Fatal("preflight reserved worker", err)
	}
	if _, after, err := a.backupReadJob(t.Context(), source.ID); err != nil || raw != after {
		t.Fatal("preflight changed source", err)
	}
	setBackupTestPassword(t, a, "synthetic restore password")
	stored.Kind, stored.Recipient = "snapshot", backupTestRecipient(t, a)
	if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+source.ID, raw, stored); err != nil {
		t.Fatal(err)
	}
	response = check(200)
	if err := json.Unmarshal([]byte(response), &out); err != nil || out.EncryptionMode != "password" || strings.Contains(response, stored.Recipient) {
		t.Fatal("password mode hint", err)
	}
	for range 7 {
		if _, err := os.MkdirTemp(a.config().BackupRestoreDir, "retained-"); err != nil {
			t.Fatal(err)
		}
	}
	check(413)
}

func TestBackupRestorePreflightDiscovery(t *testing.T) {
	f := newDiscoveryFixture(t, "s3")
	entries := discoveryFixtureEntries(t, f, 2)
	f.a.backupDiscoverIndexes = func(context.Context, storage.Destination, []byte, storage.Credentials) ([]storage.RecoveryIndexEntry, error) {
		return entries, nil
	}
	job := f.create(t, "discovery-preflight-0001")
	f.run(t, job)
	page, status := f.results(t, job.ID, "")
	if status != 200 || len(page.Items) != 2 {
		t.Fatal(status)
	}
	item := page.Items[0]
	sel := backupRestoreSelection{SourceJobID: job.ID, DestinationID: f.record.Config.ID, ExpectedSHA256: item.SHA256, DestinationsRevision: f.revision}
	if got := f.client.do("POST", restorePreflightPath, sel, nil); got != 409 {
		t.Fatal("missing entry", got)
	}
	sel.DiscoveryEntryID = item.ID
	var out struct {
		SourceKind, EncryptionMode string
		Bytes                      int64
	}
	if got := f.client.do("POST", restorePreflightPath, sel, &out); got != 200 || out.SourceKind != "discover" || out.Bytes != item.Bytes || out.EncryptionMode != "unknown" {
		t.Fatal(got, out)
	}
	f.create(t, "discovery-preflight-0002")
	if got := f.client.do("POST", restorePreflightPath, sel, nil); got != 409 {
		t.Fatal("queued job", got)
	}
}
