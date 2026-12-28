package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func TestArchiveReceiptOfflineDrillAndRestore(t *testing.T) {
	for _, mode := range []string{"identity", "password"} {
		t.Run(mode, func(t *testing.T) {
			snapshot := newOnlineCLIFixture(t)
			create := snapshot.args()
			secret := snapshot.identity.String()
			if mode == "password" {
				secret = "synthetic archive password"
			}
			credential := passwordFileFixture(t, secret+"\n")
			if mode == "password" {
				create = snapshot.args("--recipient=", "--password-file", credential)
			}
			var out, stderr bytes.Buffer
			if err := run(t.Context(), create, &out, &stderr); err != nil {
				t.Fatal(err)
			}
			_, digest, ok := strings.Cut(strings.TrimSpace(out.String()), "sha256=")
			info, err := os.Stat(snapshot.out)
			if !ok || err != nil {
				t.Fatal("cannot read archive receipt", err)
			}
			f := newFetchFixture(t)
			d, entry, _ := discoveryTestEntry(t, f, "drive_c")
			t.Setenv(d.Drive.AccessTokenEnv, "")
			original := d
			original.ID = entry.DestinationID
			key := base64.StdEncoding.EncodeToString(discoveryTestKey())
			t.Setenv(discoveryTestKeyEnv, key)
			bundle := filepath.Join(t.TempDir(), "receipts.json")
			seal := func(object, hash string, n int64) json.RawMessage {
				t.Helper()
				doc, err := storage.SealRecoveryIndex(original, object, hash, n, entry.CompletedAt, discoveryTestKey())
				if err != nil {
					t.Fatal(err)
				}
				return doc
			}
			doc := seal(entry.ObjectKey, digest, info.Size())
			discoveryTestBundle(t, bundle, doc)
			index := []string{"--config", f.config, "--destination", d.ID, "--index-key-env", discoveryTestKeyEnv, "--recovery-index-file", bundle}
			byObject := append(index[:len(index):len(index)], "--object-key", entry.ObjectKey)
			invoke := func(command string, flags []string, success bool) string {
				t.Helper()
				staged := filepath.Join(t.TempDir(), "recovered")
				args := []string{command, "--in", snapshot.out, "--" + mode + "-file", credential}
				if command == "verify" {
					args = append(args, "--workspace", snapshot.work)
				} else {
					args = append(args, "--out", staged)
				}
				out.Reset()
				err := run(t.Context(), append(args, flags...), &out, &stderr)
				if (err == nil) != success || (out.Len() > 0) != success || stderr.Len() != 0 {
					t.Fatalf("unexpected %s outcome %v", command, err)
				}
				for _, value := range []string{key, secret, credential, f.config, bundle, entry.ObjectKey, snapshot.out, string(snapshot.raw)} {
					if strings.Contains(out.String()+fmt.Sprint(err), value) {
						t.Fatal("private data in report")
					}
				}
				if entries, err := os.ReadDir(snapshot.work); err != nil || len(entries) != 0 {
					t.Fatal("drill workspace left behind")
				}
				if !success {
					if _, err := os.Stat(filepath.Join(staged, "READY")); !os.IsNotExist(err) {
						t.Fatal("invalid receipt marked ready")
					}
				}
				return staged
			}
			invoke("verify", append(index, "--sha256", strings.ToUpper(digest)), true)
			var report struct {
				Verified bool
				SHA256   string
			}
			if err := json.Unmarshal(out.Bytes(), &report); err != nil || !report.Verified || report.SHA256 != digest {
				t.Fatal("missing authenticated drill receipt", err)
			}
			staged := invoke("restore", byObject, true)
			got, err := os.ReadFile(filepath.Join(staged, "snapshot", "mail", snapshot.relative))
			if err != nil || !bytes.Equal(got, snapshot.raw) || !strings.Contains(out.String(), "report-sha256=") {
				t.Fatal("restored mail or report mismatch", err)
			}
			// No object name or digest is needed for a local archive. The
			// unrelated signed entry has the same size but a different digest.
			local := append(index[:len(index):len(index)], "--match-input")
			unrelated := seal("another-file", strings.Repeat("0", 64), info.Size())
			discoveryTestBundle(t, bundle, unrelated, doc)
			invoke("verify", local, true)
			staged = invoke("restore", local, true)
			if got, err := os.ReadFile(filepath.Join(staged, "snapshot", "mail", snapshot.relative)); err != nil || !bytes.Equal(got, snapshot.raw) {
				t.Fatal("input match restored different mail", err)
			}
			if mode == "password" {
				return
			}
			// Reuse the fetch cutoff offline. A newer signed upload for the
			// same source must never fall back to an older matching local file.
			later, err := storage.SealRecoveryIndex(original, "later", strings.Repeat("0", 64), info.Size(), entry.CompletedAt.Add(time.Hour), discoveryTestKey())
			if err != nil {
				t.Fatal(err)
			}
			discoveryTestBundle(t, bundle, later, doc)
			source := "--original-destination=" + entry.DestinationID
			stamp := entry.CompletedAt.Format(time.RFC3339Nano)
			cut := "--as-of=" + stamp
			byTime := append(index[:len(index):len(index)], source, cut)
			invoke("verify", byTime, true)
			var selectedTime struct{ UploadCompletedAt string }
			if json.Unmarshal(out.Bytes(), &selectedTime) != nil || selectedTime.UploadCompletedAt != stamp {
				t.Fatal("missing verified upload timestamp")
			}
			staged = invoke("restore", byTime, true)
			if got, err := os.ReadFile(filepath.Join(staged, "snapshot", "mail", snapshot.relative)); err != nil || !bytes.Equal(got, snapshot.raw) || !strings.Contains(out.String(), stamp) {
				t.Fatal("time-selected restore or receipt mismatch", err)
			}
			for _, cmd := range []string{"verify", "restore"} {
				invoke(cmd, append(index, cut), false)
				invoke(cmd, append(byTime, "--match-input"), false)
				invoke(cmd, append(byTime, "--expected-sha256", digest), false)
				invoke(cmd, append(index, source, "--as-of="+entry.CompletedAt.Add(time.Hour).Format(time.RFC3339Nano)), false)
			}
			discoveryTestBundle(t, bundle, unrelated, doc)
			invoke("verify", byTime, false)
			invoke("restore", byTime, false)
			invoke("verify", []string{"--expected-sha256", digest, "--expected-bytes", fmt.Sprint(info.Size())}, true)
			for _, cmd := range []string{"verify", "restore"} {
				invoke(cmd, []string{"--expected-sha256", strings.Repeat("0", 64), "--expected-sha256", digest}, false)
				invoke(cmd, append(byObject, "--expected-sha256="), false)
				invoke(cmd, append(byObject, "--recovery-index-file", bundle), false)
				invoke(cmd, append(byObject, "--index-key-env", discoveryTestKeyEnv), false)
			}
			invoke("restore", []string{"--expected-sha256", digest, "--expected-bytes=1"}, false)
			invoke("verify", index, false)
			invoke("verify", []string{"--expected-sha256", digest, "--match-input"}, false)
			invoke("verify", append(local, "--match-input"), false)
			invoke("verify", append(local, "--sha256", strings.Repeat("0", 64)), false)
			invoke("verify", append(local, "--original-destination", d.ID), false)
			invoke("verify", append(local, "--expected-bytes", fmt.Sprint(info.Size())), false)
			discoveryTestBundle(t, bundle, doc, bytes.Replace(unrelated, []byte(strings.Repeat("0", 64)), []byte(strings.Repeat("1", 64)), 1))
			invoke("restore", local, false)
			discoveryTestBundle(t, bundle, doc)
			invoke("restore", append(byObject, "--expected-sha256", digest), false)
			invoke("verify", append(byObject, "--expected-bytes", fmt.Sprint(info.Size())), false)
			invoke("restore", append(byObject, "--destination=dav_b"), false)
			invoke("verify", append(byObject, "--original-destination", d.ID), false)
			discoveryTestBundle(t, bundle, seal(entry.ObjectKey, digest, info.Size()+1))
			if _, err := os.Stat(invoke("restore", local, false)); !os.IsNotExist(err) {
				t.Fatal("wrong signed size reached staging")
			}
			if _, err := os.Stat(invoke("restore", byObject, false)); !os.IsNotExist(err) {
				t.Fatal("size mismatch reached staging")
			}
			invoke("verify", byObject, false)
			discoveryTestBundle(t, bundle, seal(entry.ObjectKey, strings.Repeat("0", 64), info.Size()))
			invoke("verify", byObject, false)
			invoke("restore", byObject, false)
			discoveryTestBundle(t, bundle, doc, seal("other-file", digest, info.Size()))
			invoke("restore", append(index, "--sha256", digest), false)
			invoke("restore", local, false)
			invoke("verify", append(local, "--object-key", entry.ObjectKey), true)
			// Narrow the ambiguous inventory to one copy, then use the saved
			// bundle without the original inventory or provider credentials.
			exported := filepath.Join(t.TempDir(), "selected.json")
			args := append([]string{"inspect-index"}, byObject...)
			if err := run(t.Context(), append(args, "--match-file", snapshot.out, "--out", exported), &out, &stderr); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(bundle); err != nil {
				t.Fatal(err)
			}
			selected := []string{"--config", f.config, "--destination", d.ID, "--index-key-env", discoveryTestKeyEnv, "--recovery-index-file", exported, "--sha256", digest}
			invoke("verify", selected, true)
			invoke("restore", selected, true)
			t.Setenv(discoveryTestKeyEnv, base64.StdEncoding.EncodeToString(make([]byte, 32)))
			invoke("verify", selected, false)
		})
	}
}
