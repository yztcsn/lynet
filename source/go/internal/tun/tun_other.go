//go:build !linux && !windows

package tun

import "errors"

// Open 在非 Linux/Windows 平台不支持 TUN 模式。
func Open(name, cidr string, mtu int) (Device, error) {
	return nil, errors.New("当前平台不支持 TUN 模式")
}

// SetAddr 在非 Linux 平台不支持。
func SetAddr(d Device, cidr string) error {
	return errors.New("当前平台不支持 TUN 模式")
}
