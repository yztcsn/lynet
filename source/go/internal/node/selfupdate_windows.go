//go:build windows

package node

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// replaceAndRestart 在 Windows 上无法覆盖正在运行的 exe，因此写一个批处理，
// 等本进程退出后用 .new 覆盖原文件并重新启动，随后本进程退出。
func replaceAndRestart(newPath, exePath string, args []string, env []string) error {
	pid := os.Getpid()
	dir := filepath.Dir(exePath)
	bat := filepath.Join(dir, ".lynet-update.bat")
	// 用 ping 做可移植的延时等待；tasklist 按 PID 确认本进程已退出。
	script := "@echo off\r\n" +
		":wait\r\n" +
		"tasklist /FI \"PID eq " + strconv.Itoa(pid) + "\" | findstr /C:\"" + strconv.Itoa(pid) + "\" >nul\r\n" +
		"if not errorlevel 1 (ping -n 2 127.0.0.1 >nul & goto wait)\r\n" +
		"move /Y \"" + newPath + "\" \"" + exePath + "\" >nul\r\n" +
		"start \"\" \"" + exePath + "\""
	for _, a := range args[1:] {
		if strings.ContainsAny(a, " &|<>^\"") {
			a = "\"" + strings.ReplaceAll(a, "\"", "\"\"") + "\""
		}
		script += " " + a
	}
	script += "\r\ndel \"%~f0\"\r\n"
	if err := os.WriteFile(bat, []byte(script), 0o600); err != nil {
		return fmt.Errorf("写更新脚本失败: %w", err)
	}
	cmd := exec.Command("cmd", "/c", bat)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动更新脚本失败: %w", err)
	}
	time.Sleep(200 * time.Millisecond)
	os.Exit(0)
	return nil
}
