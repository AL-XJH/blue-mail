//go:build linux

package storage

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// syncDownloadDirectory 持久化发布后的目录项；文件内容已单独 Sync。
func syncDownloadDirectory(name string) error {
	directory, err := os.Open(name)
	if err != nil {
		return err
	}
	defer directory.Close()
	return syncDirectory(directory)
}

// syncDirectory 持久化目录项；部分文件系统不实现目录 fsync，可安全忽略。
func syncDirectory(directory *os.File) error {
	if err := directory.Sync(); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOTSUP) {
		return err
	}
	return nil
}
