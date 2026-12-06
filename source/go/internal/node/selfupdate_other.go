//go:build !linux && !windows

package node

import "errors"

func replaceAndRestart(newPath, exePath string, args []string, env []string, seq int64) error {
	return errors.New("当前平台不支持自动更新")
}
