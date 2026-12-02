//go:build windows

// 托盘实现（Windows）。
package app

import (
	"lynet/internal/node"
	"lynet/internal/tray"
)

func startTray(n *node.Node, shutdown func(), logf func(string, ...any)) {
	tray.Start("lynet 虚拟局域网", func() string { return StatusText(n) }, shutdown, logf)
}
