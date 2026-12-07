//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// spawnDetached 在类 Unix 平台直接后台启动。
func spawnDetached(self, cfgPath string) error {
	cmd := exec.Command(self, "-config", cfgPath, "run")
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// noWindowSysProcAttr 在类 Unix 无需隐藏窗口，返回 nil。
func noWindowSysProcAttr() *syscall.SysProcAttr { return nil }
