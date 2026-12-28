package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		if _, err := readDiscoverySelection(bundle, d, entry.ObjectKey, discoveryTestKey()); err == nil {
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
