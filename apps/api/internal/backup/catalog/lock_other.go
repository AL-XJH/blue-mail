//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly && !solaris && !windows

package catalog

import "os"

// Without cross-process locking allow reads but never prune.
func lockCatalog(_ *os.Root, exclusive bool) (func(), error) {
	if exclusive {
		return nil, os.ErrInvalid
	}
	return func() {}, nil
}
