package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func TestBackupDiscoveryIndexOfflineDownload(t *testing.T) {
	for _, kind := range []string{"s3", "webdav", "drive"} {
		t.Run(kind, func(t *testing.T) {
			f := newDiscoveryFixture(t, kind)
			entries := discoveryFixtureEntries(t, f, 65)
			f.a.backupDiscoverIndexes = func(context.Context, storage.Destination, []byte, storage.Credentials) ([]storage.RecoveryIndexEntry, error) {
				return entries, nil
			}
			job := f.create(t, "discovery-export-0001")
			path := "/api/admin/backups/jobs/" + job.ID + "/discovery/index"
			if status := f.client.do("GET", path, nil, nil); status != 409 {
				t.Fatal("queued job exported", status)
			}
			stored := f.run(t, job)
			if !stored.resultReady() {
				t.Fatal("fixture not ready", stored.ErrorCode)
			}
			f.a.backupDiscoverIndexes = func(context.Context, storage.Destination, []byte, storage.Credentials) ([]storage.RecoveryIndexEntry, error) {
				t.Error("download contacted remote storage")
				return nil, nil
			}
			key, err := f.a.backupMasterKey()
			if err != nil {
				t.Fatal(err)
			}
			defer clear(key)
			download := func(query, filename string, want []storage.RecoveryIndexEntry) {
				t.Helper()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.client.server.URL+path+query, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.AddCookie(f.client.cookie)
				res, err := f.client.server.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				if res.StatusCode != 200 || res.Header.Get("Content-Disposition") != "attachment; filename=\""+filename+".index.json\"" || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Type") != "application/json; charset=utf-8" {
					t.Fatal("unexpected export response", res.StatusCode)
				}
				body, err := io.ReadAll(res.Body)
				if err != nil {
					t.Fatal(err)
				}
				for _, private := range []string{backupTestKey, "https://", f.record.Config.ID, jsonEncode(f.record.Config.Name), "-synthetic-secret", "-synthetic-password", "-synthetic-key", "synthetic-current-", "synthetic-original-folder", "BACKUP_DRIVE_TOKEN", stored.Targets[0].Fingerprint} {
					if bytes.Contains(body, []byte(private)) {
						t.Fatal("private configuration in download")
					}
				}
				got, err := storage.OpenRecoveryIndexBundle(stored.Targets[0].Config, body, key)
				if err != nil || !slices.Equal(got, want) {
					t.Fatal("export incompatible with CLI", err, len(got))
				}
				if _, err := storage.OpenRecoveryIndexBundle(stored.Targets[0].Config, body, make([]byte, 32)); err == nil {
					t.Fatal("untrusted key accepted")
				}
				if kind == "drive" {
					if _, err := storage.OpenRecoveryIndexBundle(f.record.Config, body, key); err == nil {
						t.Fatal("old folder rebound to current Drive configuration")
					}
				}
			}
			download("", job.ID, entries)
			id := discoveryEntryID(entries[64])
			download("?discoveryEntryId="+id, job.ID+"-"+id, entries[64:])
			for _, bad := range []string{"?cursor=1", "?objectKey=untrusted", "?discoveryEntryId=", "?discoveryEntryId=" + id + "&discoveryEntryId=" + id, "?sha256=" + entries[0].SHA256, "?discoveryEntryId=%zz"} {
				if status := f.client.do("GET", path+bad, nil, nil); status != 400 {
					t.Fatal("invalid selection accepted", status)
				}
			}
			if status := f.client.do("GET", path+"?discoveryEntryId=bdi_"+strings.Repeat("0", 64), nil, nil); status != 409 {
				t.Fatal("unknown receipt accepted", status)
			}
			pageKey := backupDiscoveryPageKey(job.ID, 0)
			var page backupDiscoveryPage
			raw, err := f.a.backupRead(t.Context(), pageKey, &page)
			if err != nil {
				t.Fatal(err)
			}
			page.Entries[0].Location = strings.Repeat("0", 64)
			if err := f.a.backupCAS(t.Context(), f.a.db, pageKey, raw, page); err != nil {
				t.Fatal(err)
			}
			if status := f.client.do("GET", path, nil, nil); status != 409 {
				t.Fatal("changed destination signed", status)
			}
			if _, err := f.a.db.ExecContext(t.Context(), "DELETE FROM system_settings WHERE "+keyColumnSQL(f.a.config().DBDriver)+"=?", pageKey); err != nil {
				t.Fatal(err)
			}
			for _, query := range []string{"", "?discoveryEntryId=" + id} {
				if status := f.client.do("GET", path+query, nil, nil); status != 409 {
					t.Fatal("partial inventory allowed", status)
				}
			}
		})
	}
}

func TestBackupDiscoveryCutoffPreviewAndDownload(t *testing.T) {
	f := newDiscoveryFixture(t, "drive")
	entries := discoveryFixtureEntries(t, f, 65)
	boundary := time.Date(2026, 11, 3, 23, 59, 59, 999999999, time.UTC)
	for i := range entries {
		entries[i].CompletedAt = boundary.Add(time.Duration(i-32) * time.Second)
	}
	// The same instant in a different source is irrelevant. An earlier tie
	// matters only when no newer receipt for the requested source qualifies.
	entries[0].CompletedAt = entries[1].CompletedAt
	entries[58].DestinationID = "other-source"
	entries[58].CompletedAt = boundary
	f.a.backupDiscoverIndexes = func(context.Context, storage.Destination, []byte, storage.Credentials) ([]storage.RecoveryIndexEntry, error) {
		return entries, nil
	}
	job := f.run(t, f.create(t, "discovery-cutoff-0001"))
	if !job.resultReady() {
		t.Fatal("fixture inventory unavailable")
	}
	f.a.backupDiscoverIndexes = func(context.Context, storage.Destination, []byte, storage.Credentials) ([]storage.RecoveryIndexEntry, error) {
		t.Error("cutoff request contacted remote storage")
		return nil, nil
	}
	path := "/api/admin/backups/jobs/" + job.ID + "/discovery"
	query := func(cutoff string) string {
		return "?" + url.Values{"originalDestinationId": {f.entry.DestinationID}, "asOf": {cutoff}}.Encode()
	}
	check := func(q string, want storage.RecoveryIndexEntry) {
		t.Helper()
		var preview discoveryResultsFixture
		if status := f.client.do("GET", path+q, nil, &preview); status != 200 || len(preview.Items) != 1 || preview.Items[0].ID != discoveryEntryID(want) || preview.NextCursor != "" {
			t.Fatalf("unexpected cutoff preview %d %+v", status, preview)
		}
		// Use the same download format consumed by backup fetch/verify/restore.
		var bundle json.RawMessage
		if status := f.client.do("GET", path+"/index"+q, nil, &bundle); status != 200 {
			t.Fatal("export failed", status)
		}
		key, err := f.a.backupMasterKey()
		if err != nil {
			t.Fatal(err)
		}
		defer clear(key)
		got, err := storage.OpenRecoveryIndexBundle(job.Targets[0].Config, bundle, key)
		if err != nil || len(got) != 1 || got[0] != want {
			t.Fatal("bundle does not match preview", err)
		}
	}
	day := query("2026-11-03")
	check(day, entries[32])
	check(query(boundary.In(time.FixedZone("test", 8*3600)).Format(time.RFC3339Nano)), entries[32])
	check(query(boundary.Add(-time.Nanosecond).Format(time.RFC3339Nano)), entries[31])
	var empty discoveryResultsFixture
	if status := f.client.do("GET", path+query("2026-11-02"), nil, &empty); status != 200 || empty.Items == nil || len(empty.Items) > 0 || empty.NextCursor != "" {
		t.Fatal("expected empty preview", status)
	}
	if status := f.client.do("GET", path+"/index"+query("2026-11-02"), nil, nil); status != 404 {
		t.Fatal("expected no export", status)
	}
	for _, endpoint := range []string{path, path + "/index"} {
		for _, bad := range []string{"?asOf=2026-11-03", query(""), query("2026-11-03T12:00:00+00:60"), day + "&asOf=2026-11-04", day + "&cursor=1", day + "&to=2026-11-03", day + "&discoveryEntryId=" + discoveryEntryID(entries[31])} {
			if status := f.client.do("GET", endpoint+bad, nil, nil); status != 400 {
				t.Error("invalid cutoff query", bad, status)
			}
		}
		if status := f.client.do("GET", endpoint+query(entries[1].CompletedAt.Format(time.RFC3339Nano)), nil, nil); status != 409 {
			t.Error("tie selected a receipt", status)
		}
	}
	if _, err := f.a.db.ExecContext(t.Context(), "DELETE FROM system_settings WHERE "+keyColumnSQL(f.a.config().DBDriver)+"=?", backupDiscoveryPageKey(job.ID, 2)); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{path, path + "/index"} {
		if status := f.client.do("GET", endpoint+day, nil, nil); status != 409 {
			t.Error("incomplete inventory selected a receipt", status)
		}
	}
}
