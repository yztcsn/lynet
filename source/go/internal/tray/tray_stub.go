//go:build !windows

package tray

// Start 在非 Windows 平台是空实现。
func Start(tip string, status func() string, onExit func(), logf func(string, ...any)) {}
