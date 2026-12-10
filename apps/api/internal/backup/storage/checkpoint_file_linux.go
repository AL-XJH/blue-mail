//go:build linux

package storage

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func checkpointPrivateDirectory(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0o077 == 0
}

func checkpointLock(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}

func checkpointReplace(root *os.Root, from, to string) error {
	if err := root.Rename(from, to); err != nil {
		return err
	}
	// Rename 已经提交，之后的目录同步只能尽力而为。把它报告为失败会让调用方
	// 认为文件尚未落盘，从而留下没有索引的 checkpoint。
	if directory, err := root.Open("."); err == nil {
		_ = syncDirectory(directory)
		_ = directory.Close()
	}
	return nil
}
