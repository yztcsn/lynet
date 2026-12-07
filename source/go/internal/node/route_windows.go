//go:build windows

package node

import "os/exec"

// execRoutePrint 读取 Windows 路由表，仅使用数字字段，不受系统语言影响。
func execRoutePrint() (string, error) {
	out, err := exec.Command("route", "print", "0.0.0.0").CombinedOutput()
	return string(out), err
}
