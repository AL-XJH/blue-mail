package acmedns

// 测试不直接使用共享 /tmp，把 TMPDIR 指到当前用户拥有的 0700 私有目录，并固定时区为 UTC。
// 与 internal/app 的 TestMain 保持一致。

import (
	"os"
	"runtime"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	os.Setenv("TZ", "UTC")
	time.Local = time.UTC
	if runtime.GOOS == "windows" {
		os.Exit(m.Run())
	}
	parent := os.Getenv("HOME")
	if info, err := os.Stat(parent); parent == "" || err != nil || !info.IsDir() {
		parent = os.TempDir()
	}
	dir, err := os.MkdirTemp(parent, ".blue-mail-gotest-")
	if err != nil {
		panic(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		panic(err)
	}
	os.Setenv("TMPDIR", dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
