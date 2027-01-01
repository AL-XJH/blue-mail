package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStorageProbeWritableDirectories(t *testing.T) {
	for _, withMaildir := range []bool{false, true} {
		name := "attachments-only"
		if withMaildir {
			name = "attachments-and-maildir"
		}
		t.Run(name, func(t *testing.T) {
			attachmentsDir := t.TempDir()
			maildirRoot := ""
			if withMaildir {
				maildirRoot = t.TempDir()
			}
			for range 2 {
				if err := checkStoragePaths(attachmentsDir, maildirRoot); err != nil {
					t.Fatal(err)
				}
				assertHealthProbeFilesRemoved(t, attachmentsDir)
				if withMaildir {
					assertHealthProbeFilesRemoved(t, maildirRoot)
				}
			}
		})
	}

	t.Run("missing-directory", func(t *testing.T) {
		if err := checkDirectoryWritable(filepath.Join(t.TempDir(), "missing")); !os.IsNotExist(err) {
			t.Fatalf("missing directory error = %v", err)
		}
	})
}

func assertHealthProbeFilesRemoved(t *testing.T, dir string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, ".blue-mail-health-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Errorf("storage probe left %d temporary files", len(files))
	}
}

func BenchmarkStorageDirectoryProbe(b *testing.B) {
	dir := b.TempDir()
	b.ReportAllocs()
	for b.Loop() {
		if err := checkDirectoryWritable(dir); err != nil {
			b.Fatal(err)
		}
	}
}
