package preservation

// 决策6：测试不直接使用共享 /tmp（其属主可能既非 root 也非当前 euid，会被生产侧
// 私有性/祖先目录校验按设计拒绝）。这里为整个测试进程创建属主为当前进程的私有父
// 目录，并固定时区为 UTC。生产校验（如 trustedMaintenanceParent）保持不放宽。
// 维护配置会逐级校验祖先目录（trustedParents），共享的 /tmp、/var/tmp 不满足，
// 因此放在 $HOME 下并设为 0700。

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
