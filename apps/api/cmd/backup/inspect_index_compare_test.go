package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func TestInspectIndexComparesSignedBundles(t *testing.T) {
	f := newFetchFixture(t)
	d, entry, unchanged := discoveryTestEntry(t, f, "drive_c")
	t.Setenv(discoveryTestKeyEnv, base64.StdEncoding.EncodeToString(discoveryTestKey()))
	t.Setenv(d.Drive.AccessTokenEnv, "")
	dir := t.TempDir()
	current, baseline, output := filepath.Join(dir, "current.json"), filepath.Join(dir, "baseline.json"), filepath.Join(dir, "output.json")
	seal := func(object, digest string, size int64, completed time.Time) json.RawMessage {
		t.Helper()
		doc, err := storage.SealRecoveryIndex(d, object, digest, size, completed, discoveryTestKey())
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	oldCopy := seal("changed", entry.SHA256, entry.Bytes, entry.CompletedAt)
	newCopy := seal("changed", strings.Repeat("b", 64), entry.Bytes+1, entry.CompletedAt.Add(time.Hour))
	newReceipt := seal("added", entry.SHA256, entry.Bytes, entry.CompletedAt)
	otherNewReceipt := seal("added-first", entry.SHA256, entry.Bytes, entry.CompletedAt)
	oldReceipt := seal("absent", entry.SHA256, entry.Bytes, entry.CompletedAt)
	discoveryTestBundle(t, current, otherNewReceipt, newCopy, unchanged, newReceipt)
	discoveryTestBundle(t, baseline, oldReceipt, unchanged, oldCopy)
	args := []string{"inspect-index", "--config", f.config, "--destination", d.ID, "--index-key-env", discoveryTestKeyEnv, "--recovery-index-file", current}
	type comparison struct {
		CurrentCount, BaselineCount, UnchangedCount int
		OnlyInCurrent, OnlyInBaseline               []storage.RecoveryIndexEntry
		Changed                                     []struct{ Baseline, Current storage.RecoveryIndexEntry }
		RemoteVerified                              *bool
		Notice                                      string
	}
	invoke := func(wantOK bool, extra ...string) comparison {
		t.Helper()
		var out, stderr bytes.Buffer
		err := run(t.Context(), append(args, extra...), &out, &stderr)
		if (err == nil) != wantOK || stderr.Len() != 0 || (!wantOK && out.Len() != 0) {
			t.Fatalf("unexpected comparison result (want success %t): %v", wantOK, err)
		}
		if strings.Contains(out.String(), dir) || (err != nil && strings.Contains(err.Error(), dir)) {
			t.Fatal("comparison leaked local paths")
		}
		var got comparison
		if wantOK {
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.OnlyInCurrent == nil || got.OnlyInBaseline == nil || got.Changed == nil || got.RemoteVerified == nil || *got.RemoteVerified || got.Notice == "" {
				t.Fatal("missing comparison metadata")
			}
		}
		return got
	}
	got := invoke(true, "--compare-with", baseline)
	if got.CurrentCount != 4 || got.BaselineCount != 3 || got.UnchangedCount != 1 ||
		len(got.OnlyInCurrent) != 2 || got.OnlyInCurrent[0].ObjectKey != "added" || got.OnlyInCurrent[1].ObjectKey != "added-first" ||
		len(got.OnlyInBaseline) != 1 || got.OnlyInBaseline[0].ObjectKey != "absent" || len(got.Changed) != 1 {
		t.Fatalf("unexpected receipt differences: %+v", got)
	}
	wantOld, err := storage.OpenRecoveryIndex(d, oldCopy, discoveryTestKey())
	if err != nil {
		t.Fatal(err)
	}
	wantNew, err := storage.OpenRecoveryIndex(d, newCopy, discoveryTestKey())
	if err != nil {
		t.Fatal(err)
	}
	if pair := got.Changed[0]; pair.Baseline != wantOld || pair.Current != wantNew {
		t.Fatalf("unexpected changed receipt: %+v", pair)
	}
	discoveryTestBundle(t, baseline, newReceipt, unchanged, newCopy, otherNewReceipt)
	got = invoke(true, "--compare-with", baseline)
	if got.UnchangedCount != 4 || len(got.Changed)+len(got.OnlyInCurrent)+len(got.OnlyInBaseline) != 0 {
		t.Fatal("reordering receipts changed the comparison")
	}
	if err := os.WriteFile(baseline, []byte(`{"version":1,"indexes":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got = invoke(true, "--compare-with", baseline)
	if got.BaselineCount != 0 || got.UnchangedCount != 0 || len(got.OnlyInCurrent) != 4 || !strings.Contains(got.Notice, "empty") {
		t.Fatal("empty baseline did not report all current receipts and the missing key check")
	}
	invoke(false, "--compare-with=")
	for _, options := range [][]string{
		{"--compare-with", current}, {"--summary"}, {"--newest-first"}, {"--out", output},
		{"--original-destination", d.ID}, {"--from=2026-11-03"}, {"--max-bytes=15"},
		{"--match-file", current}, {"--as-of=2026-11-03", "--original-destination", d.ID},
	} {
		invoke(false, append([]string{"--compare-with", baseline}, options...)...)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatal("comparison produced an output bundle")
	}
	_, _, wrongLocation := discoveryTestEntry(t, f, "dav_b")
	tampered := bytes.Replace(newReceipt, []byte("added"), []byte("invalid"), 1)
	for _, invalid := range []json.RawMessage{tampered, wrongLocation, unchanged} {
		discoveryTestBundle(t, baseline, unchanged, invalid)
		invoke(false, "--compare-with", baseline)
	}
	discoveryTestBundle(t, baseline, unchanged)
	discoveryTestBundle(t, current, unchanged, tampered)
	invoke(false, "--compare-with", baseline)
}
