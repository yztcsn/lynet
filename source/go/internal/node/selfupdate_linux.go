//go:build linux

package node

import (
	"fmt"
	"os"
	"syscall"
)

// replaceAndRestart 用已下载的新二进制替换当前进程映像。
// Linux 允许 rename 覆盖正在运行的可执行文件，随后 syscall.Exec 原地换成新程序，
// systemd 跟踪的 PID 不变，不会触发重启循环。
func replaceAndRestart(newPath, exePath string, args []string, env []string, seq int64) error {
	// Linux 的 rename + exec 是原子的；exec 成功后不会返回，必须在替换前标记，
	// 否则新进程重启后会重复应用同一 seq。
	markAppliedUpdateSeq(seq)
	if err := os.Chmod(newPath, 0o755); err != nil {
		return fmt.Errorf("设置执行权限失败: %w", err)
	}
	if err := os.Rename(newPath, exePath); err != nil {
		return fmt.Errorf("替换可执行文件失败: %w", err)
	}
	if err := syscall.Exec(exePath, args, env); err != nil {
		return fmt.Errorf("重启失败: %w", err)
	}
	return nil
}
