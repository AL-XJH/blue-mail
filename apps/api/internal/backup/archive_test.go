package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

func snapshotFixture(t testing.TB) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"data", "mail", "dkim"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "data", "blue-mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE synthetic_messages(body TEXT); INSERT INTO synthetic_messages VALUES('synthetic mail only')`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "mail", "synthetic.eml"), []byte("Synthetic private message"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dkim", "synthetic.txt"), []byte("Synthetic DKIM sample, not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func identityFixture(t testing.TB) *age.X25519Identity {
	t.Helper()
	key, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func restoreTest(ctx context.Context, src io.Reader, destination, identity string, limits Limits) (Manifest, error) {
	data, err := io.ReadAll(src)
	if err != nil {
		return Manifest{}, err
	}
	digest := sha256.Sum256(data)
	return Restore(ctx, bytes.NewReader(data), destination, identity, hex.EncodeToString(digest[:]), limits)
}

func TestSnapshotRoundTrip(t *testing.T) {
	source := snapshotFixture(t)
	key := identityFixture(t)
	var encrypted bytes.Buffer
	manifest, err := Write(t.Context(), source, &encrypted, key.Recipient().String(), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted.Bytes(), []byte("Synthetic private message")) || bytes.Contains(encrypted.Bytes(), []byte("synthetic.eml")) {
		t.Fatal("ciphertext exposes content or filenames")
	}
	destination := filepath.Join(t.TempDir(), "restored")
	restored, err := restoreTest(t.Context(), bytes.NewReader(encrypted.Bytes()), destination, key.String(), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if manifest != restored {
		t.Fatal("manifest changed during round trip")
	}
	for _, name := range []string{"data/blue-mail.db", "mail/synthetic.eml", "dkim/synthetic.txt"} {
		want, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(destination, "snapshot", name)
		got, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(want, got) {
			t.Fatalf("round trip differs for synthetic file: %v", err)
		}
		if info, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("restored file is not private: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(destination, "READY")); err != nil {
		t.Fatal("verified restore has no READY marker")
	}
	if _, err := restoreTest(t.Context(), bytes.NewReader(encrypted.Bytes()), destination, key.String(), DefaultLimits()); err == nil {
		t.Fatal("existing restore directory was overwritten")
	}
}

func TestRestoreDoesNotReplaceConcurrentReady(t *testing.T) {
	source := snapshotFixture(t)
	// Force a second encrypted frame after the staging directory is created.
	if err := os.WriteFile(filepath.Join(source, "mail", "large.eml"), make([]byte, 128<<10), 0600); err != nil {
		t.Fatal(err)
	}
	key := identityFixture(t)
	var buf bytes.Buffer
	if _, err := Write(t.Context(), source, &buf, key.Recipient().String(), DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(buf.Bytes())
	dest := filepath.Join(t.TempDir(), "restored")
	marker := filepath.Join(dest, "READY")
	interleave := &markerMutationWriter{mutate: func() {
		if _, err := os.Stat(filepath.Join(dest, ".partial")); err != nil {
			t.Fatal("expected restore to have started staging", err)
		}
		if err := os.WriteFile(marker, []byte("concurrent owner"), 0600); err != nil {
			t.Fatal(err)
		}
	}}
	last := buf.Len() - 1
	reader := io.MultiReader(bytes.NewReader(buf.Bytes()[:last]), io.TeeReader(bytes.NewReader(buf.Bytes()[last:]), interleave))
	if _, err := Restore(t.Context(), reader, dest, key.String(), hex.EncodeToString(digest[:]), DefaultLimits()); err == nil {
		t.Error("restore reported success with an occupied READY path")
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "concurrent owner" {
		t.Error("restore overwrote another file at READY")
	}
	if _, err := os.Stat(filepath.Join(dest, "snapshot")); !os.IsNotExist(err) {
		t.Error("restore exposed snapshot alongside an unrelated READY")
	}
}

func TestWrongKeyTamperingAndTruncationNeverPublish(t *testing.T) {
	key := identityFixture(t)
	other := identityFixture(t)
	var output bytes.Buffer
	if _, err := Write(t.Context(), snapshotFixture(t), &output, key.Recipient().String(), DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	data := output.Bytes()
	tampered := bytes.Clone(data)
	tampered[len(tampered)-1] ^= 1
	for _, test := range []struct {
		name, identity string
		data           []byte
	}{
		{"wrong key", other.String(), data},
		{"truncated final frame", key.String(), data[:len(data)-1]},
		{"modified final frame", key.String(), tampered},
		{"appended ciphertext", key.String(), append(bytes.Clone(data), 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			destination := filepath.Join(t.TempDir(), "restore")
			if _, err := restoreTest(t.Context(), bytes.NewReader(test.data), destination, test.identity, DefaultLimits()); err == nil {
				t.Fatal("unauthenticated restore succeeded")
			}
			for _, name := range []string{"READY", "snapshot"} {
				if _, err := os.Stat(filepath.Join(destination, name)); !os.IsNotExist(err) {
					t.Fatal("invalid backup was published")
				}
			}
		})
	}
}

func maliciousArchive(t *testing.T, key *age.X25519Identity, headers []*tar.Header, trailing bool) []byte {
	t.Helper()
	var out bytes.Buffer
	encrypted, err := age.Encrypt(&out, key.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	archive := tar.NewWriter(encrypted)
	manifest, _ := json.Marshal(Manifest{Version: 1, Scope: "offline-data", Driver: "sqlite", Created: time.Now().UTC()})
	if err := archive.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Typeflag: tar.TypeReg, Size: int64(len(manifest))}); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Write(manifest); err != nil {
		t.Fatal(err)
	}
	for _, header := range headers {
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Size > 0 {
			if _, err := io.CopyN(archive, strings.NewReader(strings.Repeat("x", int(header.Size))), header.Size); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if trailing {
		if _, err := encrypted.Write([]byte("extra plaintext after tar EOF")); err != nil {
			t.Fatal(err)
		}
	}
	if err := encrypted.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestRestoreStagingErrorsKeepMailPathsPrivate(t *testing.T) {
	key := identityFixture(t)
	const mailbox = "mail/private-synthetic-mailbox"
	for _, tc := range []struct {
		name          string
		first, second *tar.Header
	}{
		{"directory over file", &tar.Header{Name: mailbox, Typeflag: tar.TypeReg}, &tar.Header{Name: mailbox + "/cur", Typeflag: tar.TypeDir}},
		{"parent is file", &tar.Header{Name: mailbox, Typeflag: tar.TypeReg}, &tar.Header{Name: mailbox + "/message.eml", Typeflag: tar.TypeReg}},
		{"file over implicit directory", &tar.Header{Name: mailbox + "/message.eml", Typeflag: tar.TypeReg}, &tar.Header{Name: mailbox, Typeflag: tar.TypeReg}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := maliciousArchive(t, key, []*tar.Header{tc.first, tc.second}, false)
			out := filepath.Join(t.TempDir(), "restore")
			_, err := restoreTest(t.Context(), bytes.NewReader(data), out, key.String(), DefaultLimits())
			if err == nil || strings.Contains(err.Error(), "private-synthetic-mailbox") || strings.Contains(err.Error(), out) {
				t.Fatal("staging conflict accepted or private path in diagnostic")
			}
			if _, err := os.Stat(filepath.Join(out, "READY")); !os.IsNotExist(err) {
				t.Fatal("staging conflict produced a READY marker")
			}
		})
	}
}

func TestUntrustedArchivePathsAndTypes(t *testing.T) {
	key := identityFixture(t)
	for _, name := range []string{"../escape", "/absolute", "data/../../escape", "data\\escape", "C:/escape", "secrets/env", "data/./file", "mail/control\nname"} {
		t.Run(name, func(t *testing.T) {
			data := maliciousArchive(t, key, []*tar.Header{{Name: name, Typeflag: tar.TypeReg}}, false)
			if _, err := restoreTest(t.Context(), bytes.NewReader(data), filepath.Join(t.TempDir(), "out"), key.String(), DefaultLimits()); err == nil {
				t.Fatal("unsafe path accepted")
			}
		})
	}
	for _, kind := range []byte{tar.TypeSymlink, tar.TypeLink, tar.TypeFifo, tar.TypeChar} {
		data := maliciousArchive(t, key, []*tar.Header{{Name: "data/unsafe", Typeflag: kind, Linkname: "../../escape"}}, false)
		if _, err := restoreTest(t.Context(), bytes.NewReader(data), filepath.Join(t.TempDir(), "out"), key.String(), DefaultLimits()); err == nil {
			t.Fatal("link or special file accepted")
		}
	}
	duplicate := maliciousArchive(t, key, []*tar.Header{{Name: "data/same", Typeflag: tar.TypeReg}, {Name: "data/same", Typeflag: tar.TypeReg}}, false)
	if _, err := restoreTest(t.Context(), bytes.NewReader(duplicate), filepath.Join(t.TempDir(), "out"), key.String(), DefaultLimits()); err == nil {
		t.Fatal("duplicate path accepted")
	}
	trailing := maliciousArchive(t, key, nil, true)
	if _, err := restoreTest(t.Context(), bytes.NewReader(trailing), filepath.Join(t.TempDir(), "out"), key.String(), DefaultLimits()); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("trailing plaintext was not rejected: %v", err)
	}
}

func TestSnapshotPreflightLimitsAndCancellation(t *testing.T) {
	key := identityFixture(t)
	source := snapshotFixture(t)
	for _, limits := range []Limits{{}, {MaxBytes: 1, MaxEntries: 100}, {MaxBytes: 1 << 30, MaxEntries: 1}} {
		if _, err := Write(t.Context(), source, io.Discard, key.Recipient().String(), limits); err == nil {
			t.Fatal("export resource limit was ignored")
		}
	}
	var encrypted bytes.Buffer
	if _, err := Write(t.Context(), source, &encrypted, key.Recipient().String(), DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	for _, limits := range []Limits{{MaxBytes: 1, MaxEntries: 100}, {MaxBytes: 1 << 30, MaxEntries: 1}} {
		if _, err := restoreTest(t.Context(), bytes.NewReader(encrypted.Bytes()), filepath.Join(t.TempDir(), "out"), key.String(), limits); err == nil {
			t.Fatal("restore resource limit was ignored")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Write(ctx, source, io.Discard, key.Recipient().String(), DefaultLimits()); err == nil {
		t.Fatal("cancelled export succeeded")
	}
	if err := os.WriteFile(filepath.Join(source, "data", "blue-mail.db-wal"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(t.Context(), source, io.Discard, key.Recipient().String(), DefaultLimits()); err == nil {
		t.Fatal("database with WAL accepted as a closed snapshot")
	}
}

func TestSnapshotSQLiteSizePreflight(t *testing.T) {
	key := identityFixture(t)
	for _, scenario := range []string{"empty", "over limit"} {
		t.Run(scenario, func(t *testing.T) {
			root := snapshotFixture(t)
			limits := DefaultLimits()
			if scenario == "empty" {
				if err := os.Truncate(filepath.Join(root, "data", "blue-mail.db"), 0); err != nil {
					t.Fatal(err)
				}
			} else {
				limits.MaxBytes = 1
			}
			var dst bytes.Buffer
			if _, err := Write(t.Context(), root, &dst, key.Recipient().String(), limits); err == nil || dst.Len() != 0 {
				t.Fatalf("invalid SQLite size passed preflight, wrote %d bytes, err=%v", dst.Len(), err)
			}
		})
	}
	t.Run("restore empty database", func(t *testing.T) {
		data := maliciousArchive(t, key, []*tar.Header{
			{Name: "data/blue-mail.db", Typeflag: tar.TypeReg},
			{Name: "mail", Typeflag: tar.TypeDir},
			{Name: "dkim", Typeflag: tar.TypeDir},
		}, false)
		out := filepath.Join(t.TempDir(), "out")
		if _, err := restoreTest(t.Context(), bytes.NewReader(data), out, key.String(), DefaultLimits()); err == nil {
			t.Error("restore verified an empty database")
		}
		for _, name := range []string{"READY", "snapshot"} {
			if _, err := os.Lstat(filepath.Join(out, name)); !os.IsNotExist(err) {
				t.Errorf("empty database published %s", name)
			}
		}
	})
}

func TestSnapshotRejectsUnscopedFilesAndInvalidDatabase(t *testing.T) {
	key := identityFixture(t)
	t.Run("unexpected root file", func(t *testing.T) {
		source := snapshotFixture(t)
		if err := os.WriteFile(filepath.Join(source, ".env"), []byte("SYNTHETIC_ONLY=value"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Write(t.Context(), source, io.Discard, key.Recipient().String(), DefaultLimits()); err == nil {
			t.Fatal("unscoped configuration file exported")
		}
	})
	t.Run("invalid SQLite", func(t *testing.T) {
		source := snapshotFixture(t)
		if err := os.WriteFile(filepath.Join(source, "data", "blue-mail.db"), []byte("not a SQLite database"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Write(t.Context(), source, io.Discard, key.Recipient().String(), DefaultLimits()); err == nil {
			t.Fatal("invalid database exported")
		}
	})
	t.Run("source symlink", func(t *testing.T) {
		source := snapshotFixture(t)
		if err := os.Symlink("synthetic.eml", filepath.Join(source, "mail", "link")); err != nil {
			t.Skip("symlink creation is unavailable on this host")
		}
		if _, err := Write(t.Context(), source, io.Discard, key.Recipient().String(), DefaultLimits()); err == nil {
			t.Fatal("source symlink exported")
		}
	})
}

func TestSnapshotRequiresPreflightLayoutInExport(t *testing.T) {
	key := identityFixture(t)
	for _, scenario := range []string{"remove-db", "remove-mail", "replace-dkim", "add-wal"} {
		t.Run(scenario, func(t *testing.T) {
			root := snapshotFixture(t)
			output := &markerMutationWriter{mutate: func() {
				var err error
				switch scenario {
				case "remove-db":
					err = os.Remove(filepath.Join(root, "data", "blue-mail.db"))
				case "remove-mail":
					err = os.RemoveAll(filepath.Join(root, "mail"))
				case "replace-dkim":
					dir := filepath.Join(root, "dkim")
					if err = os.RemoveAll(dir); err == nil {
						err = os.WriteFile(dir, nil, 0600)
					}
				case "add-wal":
					err = os.WriteFile(filepath.Join(root, "data", "blue-mail.db-wal"), nil, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}}
			if _, err := Write(t.Context(), root, output, key.Recipient().String(), DefaultLimits()); err == nil || output.mutate != nil {
				t.Fatalf("expected rejection after preflight, got %v", err)
			}
		})
	}
}

func BenchmarkArchiveMaildir(b *testing.B) {
	source := snapshotFixture(b)
	key := identityFixture(b)
	data := bytes.Repeat([]byte("synthetic mail body\n"), 1024)
	for i := range 128 {
		if err := os.WriteFile(filepath.Join(source, "mail", strconv.Itoa(i)+".eml"), data, 0600); err != nil {
			b.Fatal(err)
		}
	}
	limits := DefaultLimits()
	recipient := key.Recipient().String()
	b.Run("export", func(b *testing.B) {
		for b.Loop() {
			if _, err := Write(b.Context(), source, io.Discard, recipient, limits); err != nil {
				b.Fatal(err)
			}
		}
	})
	var encrypted bytes.Buffer
	if _, err := Write(b.Context(), source, &encrypted, recipient, limits); err != nil {
		b.Fatal(err)
	}
	sum := sha256.Sum256(encrypted.Bytes())
	receipt := hex.EncodeToString(sum[:])
	identity := key.String()
	b.Run("restore", func(b *testing.B) {
		dest := filepath.Join(b.TempDir(), "restored")
		for b.Loop() {
			if _, err := Restore(b.Context(), bytes.NewReader(encrypted.Bytes()), dest, identity, receipt, limits); err != nil {
				b.Fatal(err)
			}
			if err := os.RemoveAll(dest); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestArchiveBufferEntryBounds(t *testing.T) {
	var buf archiveBuffer
	src := strings.NewReader("abcdef")
	var dst bytes.Buffer
	for _, size := range []int64{0, 3, 0, 2} {
		if err := buf.copyEntry(t.Context(), &dst, src, size); err != nil {
			t.Fatal(err)
		}
	}
	if dst.String() != "abcde" || src.Len() != 1 {
		t.Fatal("read across entry boundary")
	}
	if err := buf.copyEntry(t.Context(), &dst, src, 2); err != io.ErrUnexpectedEOF {
		t.Fatal("accepted short input", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := buf.copyEntry(ctx, io.Discard, strings.NewReader("x"), 1); err != context.Canceled {
		t.Fatal(err)
	}
}
