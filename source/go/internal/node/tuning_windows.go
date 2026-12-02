//go:build windows

package node

import "syscall"

var (
	k32              = syscall.NewLazyDLL("kernel32.dll")
	procGetCurThread = k32.NewProc("GetCurrentThread")
	procSetThreadP   = k32.NewProc("SetThreadPriority")
)

// boostIOThread 把当前线程提到 THREAD_PRIORITY_TIME_CRITICAL，降低收包唤醒延迟。
func boostIOThread() {
	// 常驻 TIME_CRITICAL 会让两个收包线程长期抢占调度器，实测 112MB/s 时
	// CPU 翻倍。参考 ZeroTier：线程保持普通优先级，由内核 I/O 完成时提升。
}
