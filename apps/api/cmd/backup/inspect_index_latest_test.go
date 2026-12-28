package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func TestInspectIndexLatestPerSource(t *testing.T) {
	f := newFetchFixture(t)
	d, older, olderDoc := discoveryTestEntry(t, f, "drive_c")
	t.Setenv(discoveryTestKeyEnv, base64.StdEncoding.EncodeToString(discoveryTestKey()))
	t.Setenv(d.Drive.AccessTokenEnv, "")
	dir := t.TempDir()
	bundle, exported := filepath.Join(dir, "observed.json"), filepath.Join(dir, "selected.json")
	end := time.Date(2026, 11, 3, 23, 59, 59, 999999999, time.UTC)
	seal := func(source, object string, stamp time.Time) json.RawMessage {
		t.Helper()
		original := d
		original.ID = source
		doc, err := storage.SealRecoveryIndex(original, object, older.SHA256, older.Bytes, stamp, discoveryTestKey())
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	olderTie := seal(older.DestinationID, "older-copy", older.CompletedAt)
	atCutoff := seal(older.DestinationID, "day-end", end)
	afterCutoff := seal(older.DestinationID, "next-day", end.Add(time.Nanosecond))
	other := seal("other_source", "other-copy", end.Add(-time.Hour))
	discoveryTestBundle(t, bundle, olderTie, afterCutoff, other, olderDoc, atCutoff)
	base := []string{"inspect-index", "--config", f.config, "--destination", d.ID,
		"--index-key-env", discoveryTestKeyEnv, "--recovery-index-file", bundle}
	type inventory struct {
		Items                 []storage.RecoveryIndexEntry
		InventoryCount, Total int
		TotalBytes            int64
		RemoteVerified        *bool
	}
	call := func(args ...string) (inventory, error) {
		t.Helper()
		var out, stderr bytes.Buffer
		err := run(t.Context(), append(slices.Clone(base), args...), &out, &stderr)
		if stderr.Len() != 0 || (err != nil && out.Len() != 0) {
			t.Fatal("unexpected diagnostic or partial report", err)
		}
		if err != nil {
			return inventory{}, err
		}
		var report inventory
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if report.Items == nil || report.Total != len(report.Items) || report.TotalBytes != int64(report.Total)*older.Bytes || report.RemoteVerified == nil || *report.RemoteVerified {
			t.Fatalf("unexpected report %+v", report)
		}
		return report, nil
	}
	check := func(args []string, want ...string) {
		t.Helper()
		got, err := call(args...)
		if err != nil || got.InventoryCount != 5 || len(got.Items) != len(want) {
			t.Fatal("unexpected inventory or selection count", got, err)
		}
		for i, item := range got.Items {
			if item.ObjectKey != want[i] {
				t.Fatalf("item %d = %s, want %s", i, item.ObjectKey, want[i])
			}
		}
	}
	check(nil, "older-copy", "next-day", "other-copy", older.ObjectKey, "day-end")
	check([]string{"--latest-per-source"}, "next-day", "other-copy")
	check([]string{"--latest-per-source", "--to=2026-11-03"}, "other-copy", "day-end")
	check([]string{"--latest-per-source", "--to=2026-11-03", "--newest-first", "--out", exported}, "day-end", "other-copy")
	check([]string{"--latest-per-source", "--original-destination=other_source"}, "other-copy")
	check([]string{"--latest-per-source", "--from=2026-11-05"})
	for source, want := range map[string]string{older.DestinationID: "day-end", "other_source": "other-copy"} {
		got, err := readDiscoverySelection(t.Context(), exported, d, indexSelection{source: source,
			asOf: end}, discoveryTestKey())
		if err != nil || got.ObjectKey != want {
			t.Fatal("exported receipt cannot be selected for recovery", err)
		}
	}
	if _, err := call("--latest-per-source", "--as-of=2026-11-03", "--original-destination=other_source"); err == nil {
		t.Fatal("accepted two selection modes")
	}
	if _, err := call("--latest-per-source", "--compare-with", exported); err == nil {
		t.Fatal("accepted filtered comparison")
	}
	rejected := filepath.Join(dir, "rejected.json")
	latestTie := seal(older.DestinationID, "day-end-copy", end)
	discoveryTestBundle(t, bundle, atCutoff, afterCutoff, other, latestTie)
	if _, err := call("--latest-per-source", "--to=2026-11-03", "--out", rejected); !errors.Is(err, storage.ErrRecoveryIndexTimeTie) {
		t.Fatal("latest tie should fail the entire selection", err)
	}
	tampered := bytes.Replace(afterCutoff, []byte("next-day"), []byte("damaged-copy"), 1)
	discoveryTestBundle(t, bundle, atCutoff, other, tampered)
	if _, err := call("--latest-per-source", "--to=2026-11-03", "--out", rejected); err == nil {
		t.Fatal("accepted tampered receipt outside the cutoff")
	}
	if _, err := os.Stat(rejected); !os.IsNotExist(err) {
		t.Fatal("failed selection exported a bundle", err)
	}
}
