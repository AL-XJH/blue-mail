package app

import (
	"os"

	"golang.org/x/sys/unix"
)

// 不同消息的锁互不排斥，外部 IMAP 也可能同时写入，不能先 Stat 再 Rename。
func renameMaildirNoReplace(from, to string) error {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	switch err {
	case nil:
		return nil
	case unix.ENOSYS, unix.EINVAL, unix.EOPNOTSUPP:
		return linkAndRemoveMaildirFile(from, to)
	default:
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
}
