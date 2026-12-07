//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// spawnDetached 以完全无控制台窗口、独立进程组的方式拉起常驻进程。
// 关键：不要用 DETACHED_PROCESS（0x00000008）。从控制台启动 lynet 时，
// 它会让新进程脱离控制台却仍可能闪出一个黑窗；CREATE_NO_WINDOW（0x08000000）
// 才是"控制台程序后台运行不弹窗"的正确标志。
func spawnDetached(self, cfgPath string) error {
	cmd := exec.Command(self, "-config", cfgPath, "run")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000 | 0x00000200, // CREATE_NO_WINDOW | CREATE_NEW_PROCESS_GROUP
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// noWindowSysProcAttr 返回让控制台子进程不弹窗的属性，供 taskkill 使用。
func noWindowSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
