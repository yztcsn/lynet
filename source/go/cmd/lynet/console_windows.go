//go:build windows
// +build windows

package main

import (
	"os"
	"syscall"
)

// Windows 终端默认可能没开虚拟终端序列，命令行里的绿色文字需要先开启。
var (
	kernel32DLL          = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleMode   = kernel32DLL.NewProc("SetConsoleMode")
	procSetConsoleOutput = kernel32DLL.NewProc("SetConsoleOutputCP")
)

func stdoutIsTerminal() bool {
	h := syscall.Handle(os.Stdout.Fd())
	var mode uint32
	if err := syscall.GetConsoleMode(h, &mode); err != nil {
		// 输出被重定向到管道/文件时 GetConsoleMode 会失败，此时不加颜色码。
		return false
	}
	const enableVirtualTerminalProcessing = 0x0004
	if mode&enableVirtualTerminalProcessing == 0 {
		r, _, _ := procSetConsoleMode.Call(uintptr(h), uintptr(mode|enableVirtualTerminalProcessing))
		if r == 0 {
			return false
		}
	}
	// 确保 UTF-8 中文在非 UTF-8 代码页的控制台里也能正常显示。
	_, _, _ = procSetConsoleOutput.Call(65001)
	return true
}
