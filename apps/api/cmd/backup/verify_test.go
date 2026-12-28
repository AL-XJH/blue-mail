package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"blue-mail-api/internal/backup"
)

func TestVerifyCLIRestoreDrill(t *testing.T) {
	for _, mode := range []string{"identity", "password"} {
		t.Run(mode, func(t *testing.T) {
			f := newOnlineCLIFixture(t)
			args := f.args()
			secret := f.identity.String()
			if mode == "password" {
				secret = "  verification 密码  "
			}
			credential := passwordFileFixture(t, secret+"\n")
			if mode == "password" {
				args = f.args("--recipient=", "--password-file", credential)
			}
			var out, stderr bytes.Buffer
			if err := run(t.Context(), args, &out, &stderr); err != nil {
				t.Fatal(err)
			}
			_, receipt, ok := strings.Cut(strings.TrimSpace(out.String()), "sha256=")
			if !ok || len(receipt) != 64 {
				t.Fatal("no receipt")
			}
			sentinel := filepath.Join(f.work, "existing")
			if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			checkClean := func() {
				t.Helper()
				if files, err := os.ReadDir(f.work); err != nil || len(files) != 1 {
					t.Fatalf("unexpected workspace after drill %v %v", files, err)
				}
				if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep" {
					t.Fatal("overwrote workspace contents")
				}
			}
			verify := []string{"verify", "--workspace", f.work, "--in", f.out, "--" + mode + "-file", credential, "--expected-sha256", strings.ToUpper(receipt)}
			out.Reset()
			if err := run(t.Context(), verify, &out, &stderr); err != nil {
				t.Fatal(err)
			}
			checkClean()
			if bytes.Count(out.Bytes(), []byte("\n")) != 1 || !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
				t.Fatal("redirected verification report must remain a single JSON line")
			}
			var report struct {
				Verified bool
				SHA256   string
				Manifest backup.Manifest
			}
			if err := json.Unmarshal(out.Bytes(), &report); err != nil || !report.Verified || report.SHA256 != receipt || report.Manifest.Driver != "sqlite" || report.Manifest.Scope != "online-data" || report.Manifest.Created.IsZero() {
				t.Fatal(err, report)
			}
			for _, private := range []string{secret, credential, f.out, f.work, f.data, f.mail, string(f.raw), f.relative, "sender@example.test"} {
				if strings.Contains(out.String()+stderr.String(), private) {
					t.Fatal("leaked private data")
				}
			}
			if mode == "password" {
				return
			}
			reject := func(extra ...string) {
				t.Helper()
				out.Reset()
				// Replace existing arguments so invalid archives still reach decryption.
				args := append([]string{}, verify...)
				for len(extra) > 0 {
					found := false
					for i := 1; i < len(args); i += 2 {
						if args[i] == extra[0] {
							args[i+1] = extra[1]
							found = true
							break
						}
					}
					if !found {
						args = append(args, extra[:2]...)
					}
					extra = extra[2:]
				}
				if err := run(t.Context(), args, &out, &stderr); err == nil || out.Len() != 0 || stderr.Len() != 0 || strings.Contains(err.Error(), f.work) || strings.Contains(err.Error(), secret) {
					t.Fatal("unexpected success or diagnostic", err)
				}
				checkClean()
			}
			reject("--out", f.work)
			reject("--workspace", "")
			reject("--password-file", credential)
			reject("--expected-sha256", strings.Repeat("0", 64))
			reject("--max-entries", "1")
			reject("--max-bytes", "1")
			reject("--identity-file", passwordFileFixture(t, "wrong"))
			if runtime.GOOS != "windows" {
				link := filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(f.work, link); err != nil {
					t.Fatal(err)
				}
				reject("--workspace", link)
				public := t.TempDir()
				if err := os.Chmod(public, 0755); err != nil {
					t.Fatal(err)
				}
				reject("--workspace", public)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := run(ctx, verify, &out, &stderr); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			// Supply the matching digest of a corrupt file to exercise full decryption.
			data, err := os.ReadFile(f.out)
			if err != nil {
				t.Fatal(err)
			}
			data[len(data)-1] ^= 1
			sum := sha256.Sum256(data)
			damaged := filepath.Join(t.TempDir(), "bad.age")
			if err := os.WriteFile(damaged, data, 0600); err != nil {
				t.Fatal(err)
			}
			reject("--in", damaged, "--expected-sha256", hex.EncodeToString(sum[:]))
		})
	}
}
