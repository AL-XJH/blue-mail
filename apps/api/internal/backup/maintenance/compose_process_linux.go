package maintenance

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func prepareComposeProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return nil
		}
		// 子进程可能先退出并带走整个进程组，此时 Kill 返回 ESRCH。
		// 将“已不存在”视为取消成功，避免 os/exec 用该错误覆盖真实退出状态。
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	command.WaitDelay = 2 * time.Second
}

func composeRootIdentity(name string) (string, error) {
	// 上游 checkedPath 已拒绝符号链接，此处只需确认不是目录。
	before, err := os.Lstat(name)
	if err != nil || !before.IsDir() {
		return "", errCompose
	}
	file, err := os.Open(name)
	if err != nil {
		return "", errCompose
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return "", errCompose
	}
	stat, ok := opened.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errCompose
	}
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino), nil
}
