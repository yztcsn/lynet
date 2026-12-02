//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// spawnDetached 以不弹窗、独立进程组的方式拉起常驻进程。
func spawnDetached(self, cfgPath string) error {
	cmd := exec.Command(self, "-config", cfgPath, "run")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x00000008 | 0x00000200, // DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
