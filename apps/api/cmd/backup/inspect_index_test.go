package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func TestInspectIndexOffline(t *testing.T) {
	for _, id := range []string{"s3_a", "dav_b", "drive_c"} {
		t.Run(id, func(t *testing.T) {
			f := newFetchFixture(t)
			d, entry, document := discoveryTestEntry(t, f, id)
			key := base64.StdEncoding.EncodeToString(discoveryTestKey())
			t.Setenv(discoveryTestKeyEnv, key)
			for _, name := range []string{"BACKUP_FETCH_A_KEY", "BACKUP_FETCH_A_SECRET", "BACKUP_FETCH_A_SESSION", "BACKUP_FETCH_B_USER", "BACKUP_FETCH_B_PASSWORD", "BACKUP_FETCH_C_TOKEN"} {
				t.Setenv(name, "")
			}
			bundle := filepath.Join(t.TempDir(), "receipts.json")
			object := strings.Replace(entry.ObjectKey, strings.Repeat("a", 32), strings.Repeat("b", 32), 1)
			if d.Drive != nil {
				object = "another-drive-id"
			}
			second, err := storage.SealRecoveryIndex(d, object, entry.SHA256, entry.Bytes+1, entry.CompletedAt, discoveryTestKey())
			if err != nil {
				t.Fatal(err)
			}
			discoveryTestBundle(t, bundle, document, second)
			before, err := os.ReadFile(bundle)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"inspect-index", "--config", f.config, "--destination", id, "--index-key-env", discoveryTestKeyEnv, "--recovery-index-file", bundle}
			var out, stderr bytes.Buffer
			if err := run(t.Context(), args, &out, &stderr); err != nil || stderr.Len() != 0 {
				t.Fatal(err, stderr.String())
			}
			var report struct {
				Items          []storage.RecoveryIndexEntry
				Total          int
				TotalBytes     int64
				RemoteVerified *bool
				Notice         string
			}
			if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Items) != 2 || report.Total != 2 || report.Items[0] != entry || report.Items[1].ObjectKey != object || report.TotalBytes != 2*entry.Bytes+1 || report.RemoteVerified == nil || *report.RemoteVerified || report.Notice == "" {
				t.Fatal(err, report)
			}
			for _, private := range []string{f.config, key, bundle, "BACKUP_FETCH_", "https://"} {
				if strings.Contains(out.String(), private) {
					t.Fatal("reported private configuration")
				}
			}
			if after, err := os.ReadFile(bundle); err != nil || !bytes.Equal(before, after) {
				t.Fatal("changed discovery bundle")
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			out.Reset()
			if err := run(ctx, args, &out, &stderr); !errors.Is(err, context.Canceled) || out.Len() != 0 {
				t.Fatal(err)
			}
		})
	}
}

func TestInspectIndexNoPartialOutput(t *testing.T) {
	f := newFetchFixture(t)
	d, entry, document := discoveryTestEntry(t, f, "s3_a")
	_, _, other := discoveryTestEntry(t, f, "dav_b")
	bundle := filepath.Join(t.TempDir(), "receipts.json")
	t.Setenv(discoveryTestKeyEnv, base64.StdEncoding.EncodeToString(discoveryTestKey()))
	args := []string{"inspect-index", "--config", f.config, "--destination", d.ID, "--index-key-env", discoveryTestKeyEnv, "--recovery-index-file", bundle}
	reject := func(extra ...string) {
		t.Helper()
		var out, stderr bytes.Buffer
		err := run(t.Context(), append(args, extra...), &out, &stderr)
		if err == nil || out.Len() != 0 || stderr.Len() != 0 || strings.Contains(err.Error(), "private-value") {
			t.Fatal("unexpected output or success", err)
		}
	}
	discoveryTestBundle(t, bundle, document)
	reject("--index-key", "private-value")
	reject("private-value")
	reject("--destination", "dav_b")
	for _, bad := range []json.RawMessage{other, document, bytes.Replace(document, []byte(entry.SHA256), []byte(strings.Repeat("0", 64)), 1)} {
		discoveryTestBundle(t, bundle, document, bad)
		reject()
		if _, err := readDiscoverySelection(t.Context(), bundle, d, indexSelection{object: entry.ObjectKey}, discoveryTestKey()); err == nil {
			t.Fatal("fetch accepted invalid trailing receipt")
		}
	}
	for _, data := range []string{`{"version":1,"indexes":[{}],"Indexes":[]}`, `{"version":2,"version":1,"indexes":[]}`} {
		if err := os.WriteFile(bundle, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		reject()
	}
}

func TestInspectIndexFiltersSignedReceipts(t *testing.T) {
	f := newFetchFixture(t)
	d, entry, document := discoveryTestEntry(t, f, "drive_c")
	bundle := filepath.Join(t.TempDir(), "observed.json")
	t.Setenv(discoveryTestKeyEnv, base64.StdEncoding.EncodeToString(discoveryTestKey()))
	t.Setenv(d.Drive.AccessTokenEnv, "")
	args := []string{"inspect-index", "--config", f.config, "--destination", d.ID, "--index-key-env", discoveryTestKeyEnv, "--recovery-index-file", bundle}
	dayEnd := time.Date(2026, 11, 3, 23, 59, 59, 999999999, time.UTC)
	seal := func(object string, at time.Time) json.RawMessage {
		t.Helper()
		doc, err := storage.SealRecoveryIndex(d, object, strings.Repeat("b", 64), entry.Bytes+1, at, discoveryTestKey())
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	second, third := seal("day-end", dayEnd), seal("next-day", dayEnd.Add(time.Nanosecond))
	discoveryTestBundle(t, bundle, document, second, third)
	size := fmt.Sprint(entry.Bytes)
	for _, tc := range []struct {
		name    string
		flags   []string
		objects []string
		size    int64
	}{
		{"inclusive", []string{"--from=2026-11-03T20:34:56.000000123+08:00", "--to=2026-11-03", "--newest-first"}, []string{"day-end", entry.ObjectKey}, 2*entry.Bytes + 1},
		{"day", []string{"--from=2026-11-04", "--to=2026-11-04"}, []string{"next-day"}, entry.Bytes + 1},
		{"exact", []string{"--min-bytes", size, "--max-bytes", size, "--sha256", strings.ToUpper(entry.SHA256), "--original-destination", entry.DestinationID}, []string{entry.ObjectKey}, entry.Bytes},
		{"source", []string{"--original-destination", d.ID}, []string{"day-end", "next-day"}, 2 * (entry.Bytes + 1)},
		{"zero", []string{"--max-bytes=0"}, nil, 0},
		{"different digest", []string{"--sha256", strings.Repeat("c", 64)}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			if err := run(t.Context(), append(args, tc.flags...), &out, &stderr); err != nil || stderr.Len() != 0 {
				t.Fatal(err)
			}
			var report struct {
				Items                 []storage.RecoveryIndexEntry
				InventoryCount, Total int
				TotalBytes            int64
				RemoteVerified        bool
			}
			if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Items == nil || report.InventoryCount != 3 || report.Total != len(tc.objects) || len(report.Items) != report.Total || report.TotalBytes != tc.size || report.RemoteVerified {
				t.Fatalf("unexpected selection %v %+v", err, report)
			}
			for i, id := range tc.objects {
				if report.Items[i].ObjectKey != id {
					t.Fatal("wrong receipt order")
				}
			}
		})
	}
	reject := func(flags ...string) {
		t.Helper()
		var out, stderr bytes.Buffer
		if err := run(t.Context(), append(args, flags...), &out, &stderr); err == nil || out.Len() != 0 || stderr.Len() != 0 || strings.Contains(err.Error(), "private-value") {
			t.Fatal("invalid filter or bundle accepted or echoed")
		}
	}
	for _, flags := range [][]string{{"--sha256=private-value"}, {"--sha256="}, {"--original-destination=bad/id"}, {"--from=2026-02-29"}, {"--from=2026-10-01", "--to=2026-09-01"}, {"--min-bytes=2", "--max-bytes=1"}, {"--max-bytes=-1"}, {"--min-bytes=1", "--min-bytes=2"}} {
		reject(flags...)
	}
	discoveryTestBundle(t, bundle, document, bytes.Replace(second, []byte("day-end"), []byte("damaged"), 1))
	reject("--original-destination", entry.DestinationID)
}

func TestInspectIndexMatchLocalFile(t *testing.T) {
	f := newFetchFixture(t)
	d, entry, doc := discoveryTestEntry(t, f, "drive_c")
	t.Setenv(discoveryTestKeyEnv, base64.StdEncoding.EncodeToString(discoveryTestKey()))
	t.Setenv(d.Drive.AccessTokenEnv, "")
	dir := t.TempDir()
	bundle := filepath.Join(dir, "receipts.json")
	input := filepath.Join(dir, "private-renamed.age")
	seal := func(id string, size int64) json.RawMessage {
		t.Helper()
		data, err := storage.SealRecoveryIndex(d, id, entry.SHA256, size, entry.CompletedAt, discoveryTestKey())
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	duplicate := seal("another-copy", entry.Bytes)
	discoveryTestBundle(t, bundle, doc, seal("wrong-size", entry.Bytes+1), duplicate)
	if err := os.WriteFile(input, f.data, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"inspect-index", "--config", f.config, "--destination", d.ID, "--index-key-env", discoveryTestKeyEnv, "--recovery-index-file", bundle}
	check := func(name string, want []string, extra ...string) {
		t.Helper()
		var out, stderr bytes.Buffer
		err := run(t.Context(), append(append(args, "--match-file", name), extra...), &out, &stderr)
		if stderr.Len() != 0 || strings.Contains(out.String()+fmt.Sprint(err), dir) {
			t.Fatal("leaked local path or diagnostics")
		}
		if want == nil {
			if err == nil || out.Len() != 0 {
				t.Fatal("expected failure without inventory")
			}
			return
		}
		var report struct {
			Items                 []storage.RecoveryIndexEntry
			InventoryCount, Total int
			TotalBytes            int64
			RemoteVerified        bool
		}
		if err != nil || json.Unmarshal(out.Bytes(), &report) != nil || report.Items == nil || len(report.Items) != len(want) || report.Total != len(want) || report.TotalBytes != int64(len(want))*entry.Bytes || report.InventoryCount != 3 || report.RemoteVerified {
			t.Fatal("unexpected local file matches", err, report.Total)
		}
		for i, object := range want {
			if report.Items[i].ObjectKey != object {
				t.Fatal("wrong receipt returned")
			}
		}
	}
	check(input, []string{entry.ObjectKey, "another-copy"})
	check(input, []string{entry.ObjectKey}, "--original-destination", entry.DestinationID)
	check(input, []string{}, "--sha256", strings.Repeat("0", 64))
	check(input, nil, "--match-file", input)
	if _, _, err := localFileSHA256(t.Context(), input, entry.Bytes-1); err == nil {
		t.Fatal("oversize file accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := localFileSHA256(ctx, input, entry.Bytes); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled file read", err)
	}
	check("", nil)
	check(dir, nil)
	check(filepath.Join(dir, "missing"), nil)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(input, link); err != nil {
		t.Fatal(err)
	}
	check(link, nil)
	if err := os.WriteFile(input, bytes.Repeat([]byte{'x'}, len(f.data)), 0600); err != nil {
		t.Fatal(err)
	}
	check(input, []string{})
	discoveryTestBundle(t, bundle, doc, bytes.Replace(duplicate, []byte("another-copy"), []byte("tampered"), 1))
	check(input, nil)
}

func TestInspectIndexExportSelection(t *testing.T) {
	f := newFetchFixture(t)
	d, entry, doc := discoveryTestEntry(t, f, "drive_c")
	t.Setenv(discoveryTestKeyEnv, base64.StdEncoding.EncodeToString(discoveryTestKey()))
	t.Setenv(d.Drive.AccessTokenEnv, "")
	dir := t.TempDir()
	bundle, saved := filepath.Join(dir, "inventory.json"), filepath.Join(dir, "selected.json")
	later, err := storage.SealRecoveryIndex(d, "later-copy", entry.SHA256, entry.Bytes, entry.CompletedAt.Add(time.Hour), discoveryTestKey())
	if err != nil {
		t.Fatal(err)
	}
	excluded, err := storage.SealRecoveryIndex(d, "excluded-copy", entry.SHA256, entry.Bytes+1, entry.CompletedAt, discoveryTestKey())
	if err != nil {
		t.Fatal(err)
	}
	discoveryTestBundle(t, bundle, doc, later, excluded)
	args := []string{"inspect-index", "--config", f.config, "--destination", d.ID, "--index-key-env", discoveryTestKeyEnv, "--recovery-index-file", bundle, "--max-bytes", fmt.Sprint(entry.Bytes), "--newest-first"}
	invoke := func(success bool, extra ...string) {
		t.Helper()
		var out, stderr bytes.Buffer
		err := run(t.Context(), append(args, extra...), &out, &stderr)
		if (err == nil) != success || (out.Len() != 0) != success || stderr.Len() > 0 || strings.Contains(out.String()+fmt.Sprint(err), dir) {
			t.Fatal("unexpected export result", err)
		}
	}
	invoke(false, "--out=")
	invoke(false, "--out", saved, "--out", saved)
	invoke(false, "--out", saved, "--max-bytes=0")
	invoke(false, "--out", saved, "--object-key=unknown")
	invoke(false, "--out", bundle)
	if _, err := os.Stat(saved); !os.IsNotExist(err) {
		t.Fatal("empty or invalid selection published a file")
	}
	invoke(true, "--out", saved)
	if info, err := os.Stat(saved); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("bundle is not private")
	}
	invoke(false, "--out", saved, "--object-key", entry.ObjectKey)
	got, err := readDiscoveryInventory(saved, d, discoveryTestKey())
	if err != nil || len(got) != 2 || got[0].ObjectKey != "later-copy" || got[1] != entry {
		t.Fatal("exported order, source or selection changed", err)
	}
	if all, err := readDiscoveryInventory(bundle, d, discoveryTestKey()); err != nil || len(all) != 3 {
		t.Fatal("original inventory changed")
	}
	discoveryTestBundle(t, bundle, doc, bytes.Replace(excluded, []byte("excluded-copy"), []byte("damaged"), 1))
	bad := filepath.Join(dir, "bad.json")
	invoke(false, "--out", bad)
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatal("tampered inventory produced a file")
	}
}

func TestInspectIndexSummarizesSignedSources(t *testing.T) {
	f := newFetchFixture(t)
	d, entry, doc := discoveryTestEntry(t, f, "drive_c")
	t.Setenv(discoveryTestKeyEnv, base64.StdEncoding.EncodeToString(discoveryTestKey()))
	t.Setenv(d.Drive.AccessTokenEnv, "")
	dir := t.TempDir()
	bundle := filepath.Join(dir, "inventory.json")
	saved := filepath.Join(dir, "selected.json")
	later := entry.CompletedAt.Add(time.Hour)
	seal := func(source, object string, at time.Time, size int64) json.RawMessage {
		t.Helper()
		original := d
		original.ID = source
		data, err := storage.SealRecoveryIndex(original, object, entry.SHA256, size, at, discoveryTestKey())
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	second := seal(entry.DestinationID, "later-copy", later, entry.Bytes+1)
	third := seal("earlier_source", "other-copy", later, entry.Bytes)
	discoveryTestBundle(t, bundle, second, doc, third)
	args := []string{"inspect-index", "--config", f.config, "--destination", d.ID, "--index-key-env", discoveryTestKeyEnv, "--recovery-index-file", bundle}
	type sourceSummary struct {
		OriginalDestinationID string
		Count                 int
		Bytes                 int64
		EarliestCompletedAt   time.Time
		LatestCompletedAt     time.Time
	}
	call := func(extra ...string) (map[string]json.RawMessage, error) {
		t.Helper()
		var out, stderr bytes.Buffer
		err := run(t.Context(), append(args, extra...), &out, &stderr)
		if stderr.Len() != 0 || (err != nil && out.Len() != 0) {
			t.Fatal("unexpected diagnostic or partial inventory")
		}
		if err != nil {
			return nil, err
		}
		var report map[string]json.RawMessage
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return report, nil
	}
	check := func(want []sourceSummary, count int, totalBytes int64, flags ...string) {
		t.Helper()
		report, err := call(append([]string{"--summary"}, flags...)...)
		if err != nil {
			t.Fatal(err)
		}
		var got []sourceSummary
		if err := json.Unmarshal(report["sources"], &got); err != nil || got == nil || len(got) != len(want) {
			t.Fatalf("unexpected source list %v %v", got, err)
		}
		for i, source := range got {
			if source != want[i] {
				t.Fatalf("source %d = %+v, want %+v", i, source, want[i])
			}
		}
		if _, ok := report["items"]; ok || string(report["inventoryCount"]) != "3" || string(report["total"]) != fmt.Sprint(count) || string(report["totalBytes"]) != fmt.Sprint(totalBytes) || string(report["remoteVerified"]) != "false" || len(report["notice"]) == 0 {
			t.Fatalf("unexpected summary metadata %s", report)
		}
	}
	check([]sourceSummary{
		{"earlier_source", 1, entry.Bytes, later, later},
		{entry.DestinationID, 2, 2*entry.Bytes + 1, entry.CompletedAt, later},
	}, 3, 3*entry.Bytes+1)
	check([]sourceSummary{{entry.DestinationID, 1, entry.Bytes + 1, later, later}}, 1, entry.Bytes+1,
		"--original-destination", entry.DestinationID, "--from", later.Format(time.RFC3339Nano), "--out", saved)
	check(nil, 0, 0, "--object-key=missing")
	exported, err := readDiscoveryInventory(saved, d, discoveryTestKey())
	if err != nil || len(exported) != 1 || exported[0].ObjectKey != "later-copy" {
		t.Fatal("summary export did not contain the selected signed receipt", err)
	}
	report, err := call()
	if err != nil || len(report["items"]) == 0 || report["sources"] != nil {
		t.Fatal("default inventory JSON changed", err)
	}
	discoveryTestBundle(t, bundle, doc, bytes.Replace(third, []byte("other-copy"), []byte("tampered-copy"), 1))
	rejected := filepath.Join(dir, "rejected.json")
	if _, err := call("--summary", "--original-destination", entry.DestinationID, "--out", rejected); err == nil {
		t.Fatal("summary accepted an invalid receipt outside the filter")
	}
	if _, err := os.Stat(rejected); !os.IsNotExist(err) {
		t.Fatal("summary exported from an invalid inventory", err)
	}
}
