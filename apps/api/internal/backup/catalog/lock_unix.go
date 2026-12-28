//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly || solaris

package catalog

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// Lock the directory itself so read-only consumers need no extra files.
func lockCatalog(root *os.Root, exclusive bool) (func(), error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	mode := unix.LOCK_SH
	if exclusive {
		mode = unix.LOCK_EX
	}
	for {
		err = unix.Flock(int(f.Fd()), mode|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}
