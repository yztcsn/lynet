//go:build !windows

package node

import "fmt"

// execRoutePrint 在非 Windows 平台不使用；/proc/net/route 或 UDP 推断即可。
func execRoutePrint() (string, error) {
	return "", fmt.Errorf("unsupported")
}
