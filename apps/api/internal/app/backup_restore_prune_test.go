package app

import (
	"fmt"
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

func seedRestoreWorkspaces(tb testing.TB, a *App, n, ready int) string {
	tb.Helper()
	root := tb.TempDir()
	entry, records, _ := backupJobFixture(tb, a)
	dest := records[0].Config.ID
	tx, err := a.db.BeginTx(tb.Context(), nil)
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Rollback()
	for i := range n {
		id := fmt.Sprintf("bkj_%032x", i)
		name := id + "-workspace"
		path := filepath.Join(root, name, "recovered")
		if err := os.MkdirAll(path, 0700); err != nil {
			tb.Fatal(err)
		}
		if i < ready {
			if err := os.WriteFile(filepath.Join(path, "READY"), nil, 0600); err != nil {
				tb.Fatal(err)
			}
		}
		job := backupJob{Version: 1, ID: id, Kind: "restore", Phase: "completed", Status: "interrupted", Artifact: entry, Targets: []backupTarget{{ID: dest}}, Restore: &backupRestoreState{SourceJobID: "bkj_ffffffffffffffffffffffffffffffff", DestinationID: dest, Root: root, Directory: name}}
		if err := a.backupCAS(tb.Context(), tx, backupJobPrefix+id, "", job); err != nil {
			tb.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	return root
}

func BenchmarkPruneBackupRestoreWorkspaces(b *testing.B) {
	a, counts := countedAdminApp(b)
	root := seedRestoreWorkspaces(b, a, 200, 198)
	*counts = adminSQLCounts{}
	for b.Loop() {
		a.pruneBackupRestoreWorkspaces(b.Context(), root, "current", 3)
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 200 {
		b.Fatalf("remaining=%d err=%v", len(entries), err)
	}
}

func TestPruneBackupRestoreWorkspacesBoundedReads(t *testing.T) {
	a, counts := countedAdminApp(t)
	root := seedRestoreWorkspaces(t, a, 105, 4)
	// Duplicate prefixes cannot confer ownership, even on the oldest directories.
	for i := 4; i < 105; i++ {
		if err := os.Mkdir(filepath.Join(root, fmt.Sprintf("bkj_%032x-other", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	bad := fmt.Sprintf("bkj_%032x", 104)
	if _, err := a.db.Exec("UPDATE system_settings SET value='invalid' WHERE key=?", backupJobPrefix+bad); err != nil {
		t.Fatal(err)
	}
	*counts = adminSQLCounts{}
	a.pruneBackupRestoreWorkspaces(t.Context(), root, "current", 1)
	entries, err := os.ReadDir(root)
	if err != nil || counts.reads != 2 || counts.writes != 0 || len(entries) != 106 {
		t.Fatalf("remaining=%d SQL=%+v err=%v", len(entries), *counts, err)
	}
	for i := range 105 {
		suffix := "-other"
		if i < 4 {
			suffix = "-workspace"
		}
		if _, err := os.Stat(filepath.Join(root, fmt.Sprintf("bkj_%032x%s", i, suffix))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, bad+"-workspace")); err != nil {
		t.Fatal(err)
	}
}

func TestPruneBackupRestoreWorkspacesBelowLimitSkipsSQL(t *testing.T) {
	a, counts := countedAdminApp(t)
	root := seedRestoreWorkspaces(t, a, 6, 4)
	if err := os.Mkdir(filepath.Join(root, fmt.Sprintf("bkj_%032x-duplicate", 5)), 0700); err != nil {
		t.Fatal(err)
	}
	*counts = adminSQLCounts{}
	a.pruneBackupRestoreWorkspaces(t.Context(), root, "current", 3)
	if counts.reads != 0 || counts.writes != 0 {
		t.Fatalf("unexpected SQL=%+v", *counts)
	}
}
