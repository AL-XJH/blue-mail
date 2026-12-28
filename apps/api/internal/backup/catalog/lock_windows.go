package catalog

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func lockCatalog(root *os.Root, exclusive bool) (func(), error) {
	// Keep a stable lock file across processes. Removing it can split the lock.
	f, err := root.OpenFile(".catalog.lock", os.O_CREATE|os.O_RDONLY, 0600)
	if err != nil {
		return nil, err
	}
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	handle := windows.Handle(f.Fd())
	if err := windows.LockFileEx(handle, flags, 0, 1, 0, &windows.Overlapped{}); err != nil {
		f.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return func() { windows.UnlockFileEx(handle, 0, 1, 0, &windows.Overlapped{}); f.Close() }, nil
}
