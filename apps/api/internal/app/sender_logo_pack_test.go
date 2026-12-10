package app

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func writeLogoPack(t *testing.T, entries []tar.Header, bodies map[string]string) (string, logoPackManifest) {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "pack-*.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	var bytes int64
	files := 0
	for _, header := range entries {
		body := bodies[header.Name]
		header.Size = int64(len(body))
		if err := tw.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg || header.Typeflag == tar.TypeRegA {
			files++
		}
		bytes += int64(len(body))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	manifest := logoPackManifest{
		Version: "test-1",
		URL:     "https://raw.githubusercontent.com/AL-XJH/Email/ui/dense/assets/logos/test.tar.gz",
		SHA256:  hex.EncodeToString(hash.Sum(nil)),
		Files:   files,
		Bytes:   bytes,
	}
	return file.Name(), manifest
}

func TestApplyLogoPackReplacesAndPrunes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "old.svg"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".pack.json"), []byte(`{"version":"old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	archive, manifest := writeLogoPack(t, []tar.Header{
		{Name: "logos/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "logos/alpha.svg", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "logos/beta.png", Typeflag: tar.TypeReg, Mode: 0o644},
	}, map[string]string{
		"logos/alpha.svg": "<svg>alpha</svg>",
		"logos/beta.png":  "png",
	})

	files, err := applyLogoPack(dir, archive, manifest)
	if err != nil {
		t.Fatalf("applyLogoPack: %v", err)
	}
	if files != 2 {
		t.Fatalf("files = %d, want 2", files)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.svg")); !os.IsNotExist(err) {
		t.Fatalf("old.svg should have been pruned, stat err = %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "alpha.svg")); err != nil || string(data) != "<svg>alpha</svg>" {
		t.Fatalf("alpha.svg = %q, err = %v", data, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, logoPackMetaFile))
	if err != nil {
		t.Fatal(err)
	}
	var meta installedLogoPack
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Version != "test-1" || meta.Files != 2 {
		t.Fatalf("meta = %+v", meta)
	}
}

func TestApplyLogoPackRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	archive, manifest := writeLogoPack(t, []tar.Header{
		{Name: "logos/../evil.svg", Typeflag: tar.TypeReg, Mode: 0o644},
	}, map[string]string{"logos/../evil.svg": "evil"})

	if _, err := applyLogoPack(dir, archive, manifest); err == nil {
		t.Fatal("expected traversal to be rejected")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil.svg")); !os.IsNotExist(err) {
		t.Fatalf("evil.svg escaped the target dir, stat err = %v", err)
	}
}

func TestApplyLogoPackRejectsCountMismatch(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "keep.svg"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	archive, manifest := writeLogoPack(t, []tar.Header{
		{Name: "logos/alpha.svg", Typeflag: tar.TypeReg, Mode: 0o644},
	}, map[string]string{"logos/alpha.svg": "alpha"})
	manifest.Files = 2

	if _, err := applyLogoPack(dir, archive, manifest); err == nil {
		t.Fatal("expected count mismatch to be rejected")
	}
	if _, err := os.Stat(filepath.Join(dir, "alpha.svg")); !os.IsNotExist(err) {
		t.Fatalf("alpha.svg should not be applied on mismatch, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.svg")); err != nil {
		t.Fatalf("existing files must survive a rejected pack: %v", err)
	}
}

func TestApplyLogoPackRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	archive, manifest := writeLogoPack(t, []tar.Header{
		{Name: "logos/link.svg", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0o777},
	}, map[string]string{"logos/link.svg": ""})

	if _, err := applyLogoPack(dir, archive, manifest); err == nil {
		t.Fatal("expected symlink entry to be rejected")
	}
}
