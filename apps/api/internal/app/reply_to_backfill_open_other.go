//go:build !unix

package app

import "os"

// openMaildirMessage 的非 unix 版本没有 FIFO 阻塞问题，仍由调用方复查句柄类型。
func openMaildirMessage(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY, 0)
}
