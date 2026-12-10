//go:build unix

package online

import (
	"path/filepath"
	"syscall"
	"testing"
)

// A FIFO or socket in new/cur must not abort the inventory of every mailbox.
func TestMaildirInventorySkipsSpecialFilesInNewAndCur(t *testing.T) {
	dir, root := maildirTestRoot(t)
	maildirTestWrite(t, dir, "example.test/alice/Maildir/new/stable")
	fifo := filepath.Join(dir, "example.test", "alice", "Maildir", "new", "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("FIFO creation unavailable: %v", err)
	}
	entries, err := ScanMaildir(t.Context(), root, DefaultMaildirLimits())
	if err != nil {
		t.Fatalf("special file aborted the whole inventory: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "example.test/alice/Maildir/new/stable" {
		t.Fatalf("unexpected inventory: %v", entries)
	}
}
