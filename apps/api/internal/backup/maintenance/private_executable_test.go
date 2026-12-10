package maintenance

// 决策6：go test 默认把测试二进制构建在共享 /tmp 下，夹具若直接把 os.Executable()
// 当作 DockerPath，会被 trustedParents 的祖先目录校验按设计拒绝。这里把二进制复制
// 到测试私有目录（0700）中再使用，生产校验保持不放宽。

import (
	"io"
	"os"
	"path/filepath"
)

func privateTestExecutable(root string) (string, error) {
	source, err := os.Executable()
	if err != nil {
		return "", err
	}
	directory := filepath.Join(root, "bin")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return "", err
	}
	in, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer in.Close()
	target := filepath.Join(directory, "docker")
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return "", err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return "", err
	}
	return target, out.Close()
}
