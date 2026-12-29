package app

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestAttachmentOpenRejectsNonRegularFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "folder")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	// Keep a writer present so an old blocking open also returns during the test.
	peer, err := os.OpenFile(pipe, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	for _, path := range []string{dir, pipe} {
		f, err := openAttachmentUnderRoot(root, path)
		if f != nil {
			f.Close()
		}
		if err == nil || f != nil {
			t.Errorf("accepted non-regular attachment %s", filepath.Base(path))
		}
	}
}
