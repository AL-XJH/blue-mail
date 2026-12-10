//go:build unix

package catalog

import "os"

// syncDirectory 持久化新建目录项；文件内容已单独 Sync。
func syncDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
