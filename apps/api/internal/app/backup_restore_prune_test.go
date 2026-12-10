package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneBackupRestoreWorkspacesKeepsCurrentNewestAndReady(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	current := "bkj_ffffffffffffffffffffffffffffffff"
	makeDir := func(name string, age time.Duration) {
		path := filepath.Join(root, name, "recovered")
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(root, name), now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	makeDir(current, 0)
	makeDir("bkj_00000000000000000000000000000001", time.Minute)
	makeDir("bkj_00000000000000000000000000000002", 2*time.Minute)
	makeDir("bkj_00000000000000000000000000000003", 3*time.Minute)
	if err := os.WriteFile(filepath.Join(root, "bkj_00000000000000000000000000000003", "recovered", "READY"), []byte("synthetic verified recovery\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	makeDir("bkj_00000000000000000000000000000004", 4*time.Minute)
	if err := os.Mkdir(filepath.Join(root, "not-a-workspace"), 0o700); err != nil {
		t.Fatal(err)
	}

	pruneBackupRestoreWorkspaces(root, current, 3)

	for _, name := range []string{current, "bkj_00000000000000000000000000000001", "bkj_00000000000000000000000000000002", "bkj_00000000000000000000000000000003", "not-a-workspace"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("%s should be kept: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "bkj_00000000000000000000000000000004")); !os.IsNotExist(err) {
		t.Fatalf("oldest workspace survived prune: %v", err)
	}
}
