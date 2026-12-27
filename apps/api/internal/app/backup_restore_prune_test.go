package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneBackupRestoreWorkspacesKeepsCurrentNewestAndReady(t *testing.T) {
	a := newTestApp(t)
	entry, records, _ := backupJobFixture(t, a)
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

	for _, name := range []string{"bkj_00000000000000000000000000000001", "bkj_00000000000000000000000000000002", "bkj_00000000000000000000000000000003", "bkj_00000000000000000000000000000004"} {
		id := records[0].Config.ID
		job := backupJob{Version: 1, ID: name, Kind: "restore", Phase: "completed", Status: "interrupted", Artifact: entry, Targets: []backupTarget{{ID: id}}, Restore: &backupRestoreState{SourceJobID: current, DestinationID: id, Root: root, Directory: name}}
		if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+name, "", job); err != nil {
			t.Fatal(err)
		}
	}
	unrelated := []string{"bkj_manual-copy", "bkj_00000000000000000000000000000004-backup", "bkj_00000000000000000000000000000005-1234"}
	for _, name := range unrelated {
		makeDir(name, 10*time.Minute)
	}
	a.pruneBackupRestoreWorkspaces(t.Context(), root, current, 3)
	for _, name := range unrelated {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("unowned workspace %s: %v", name, err)
		}
	}

	for _, name := range []string{current, "bkj_00000000000000000000000000000001", "bkj_00000000000000000000000000000002", "bkj_00000000000000000000000000000003", "not-a-workspace"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("%s should be kept: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "bkj_00000000000000000000000000000004")); !os.IsNotExist(err) {
		t.Fatalf("oldest workspace survived prune: %v", err)
	}
}
