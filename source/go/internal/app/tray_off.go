//go:build !windows

package app

import "lynet/internal/node"

// startTray 在非 Windows 平台为空实现。
func startTray(n *node.Node, shutdown func(), logf func(string, ...any)) {}
