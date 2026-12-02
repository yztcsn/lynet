//go:build windows

package app

import (
	"syscall"
)

// Windows 端性能相关调优：
//   - timeBeginPeriod(1)：把系统定时器精度从默认 15.6ms 提到 1ms，
//     否则用户态转发线程的唤醒会被量化到 15ms 级别，表现为隧道 ping 几十毫秒。
//   - SetPriorityClass(HIGH)：常驻 SYSTEM 进程在 session 0，容易被当成后台任务降优先级。
//   - SetThreadPriority(THREAD_PRIORITY_TIME_CRITICAL)：提高 IO 线程调度优先级。
var (
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procTimeBeginPeriod  = kernel32.NewProc("timeBeginPeriod")
	procSetPriorityClass = kernel32.NewProc("SetPriorityClass")
	procGetCurrentThread = kernel32.NewProc("GetCurrentThread")
	procSetThreadPrio    = kernel32.NewProc("SetThreadPriority")
)

const (
	highPriorityClass  = 0x00000080
	threadPriorityTimeCritical = 15
)

func tuneWindows() {
	_, _, _ = procTimeBeginPeriod.Call(1)
	h, _ := syscall.GetCurrentProcess()
	_, _, _ = procSetPriorityClass.Call(uintptr(h), highPriorityClass)
}

// boostCurrentThread 把当前 goroutine 绑定的系统线程提到最高优先级。
func boostCurrentThread() {
	th, _, _ := procGetCurrentThread.Call()
	_, _, _ = procSetThreadPrio.Call(th, threadPriorityTimeCritical)
}
