//go:build unix

package online

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// syncSQLiteDirectory 持久化发布后的目录项；文件内容已单独 Sync。
func syncSQLiteDirectory(name string) error {
	directory, err := os.Open(name)
	if err != nil {
		return err
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOTSUP) {
		return err
	}
	return nil
}
