//go:build unix

package app

import (
	"os"
	"syscall"
)

// openMaildirMessage 以非阻塞方式打开候选邮件。启动迁移不可取消，路径在
// 打开前被换成 FIFO 时普通 open 会永久阻塞；O_NONBLOCK 让它立即返回，
// 随后由调用方对打开的句柄复查是否为普通文件。
func openMaildirMessage(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
