//go:build !linux && !windows

package tun

import "errors"

// Open 在非 Linux 平台不支持，客户端会退回代理模式。
func Open(name, cidr string, mtu int) (Device, error) {
	return nil, errors.New("当前平台不支持 TUN 模式，请使用 proxy 模式")
}

// SetAddr 在非 Linux 平台不支持。
func SetAddr(d Device, cidr string) error {
	return errors.New("当前平台不支持 TUN 模式")
}
