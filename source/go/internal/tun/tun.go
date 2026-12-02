// Package tun 提供虚拟网卡抽象。Linux 使用内核 TUN，其他平台不支持。
package tun

// Device 是虚拟网卡。
type Device interface {
	Read(p []byte) (int, error)
	Write(p []byte) error
	Name() string
	Close() error
}
