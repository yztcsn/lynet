//go:build windows

package app

import "syscall"

// Windows timer tuning only: timeBeginPeriod(1) raises timer resolution from
// ~15.6ms to 1ms. Thread affinity and priority tuning is intentionally disabled.
var (
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	procTimeBeginPeriod = kernel32.NewProc("timeBeginPeriod")
)

func tuneWindows() {
	_, _, _ = procTimeBeginPeriod.Call(1)
}
