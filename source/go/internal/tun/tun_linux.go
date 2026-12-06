//go:build linux

package tun

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	iffTUN    = 0x0001
	iffNoPI   = 0x1000
	tunsetIFF = 0x400454ca
)

type linuxDevice struct {
	f    *os.File
	name string
}

// Open 打开（或创建）名为 name 的 TUN 设备，并配置地址与 MTU。
// cidr 形如 10.88.0.2/16。
func Open(name, cidr string, mtu int) (Device, error) {
	// O_CLOEXEC 必须设置：自更新走 syscall.Exec 原地替换进程，若 TUN fd
	// 被继承下来，新进程按同名 TUNSETIFF 会失败（device or resource busy），
	// 导致升级后 TUN 打不开、只能以代理模式运行（ping 虚拟 IP 不通）。
	// 设置 close-on-exec 后，exec 时内核自动关闭旧 fd，新进程可正常重建网卡。
	fd, err := syscall.Open("/dev/net/tun", syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("打开 /dev/net/tun 失败: %w", err)
	}
	var ifr [40]byte
	copy(ifr[:], name)
	*(*uint16)(unsafe.Pointer(&ifr[16])) = iffTUN | iffNoPI
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(tunsetIFF), uintptr(unsafe.Pointer(&ifr[0])))
	if errno != 0 {
		syscall.Close(fd)
		return nil, fmt.Errorf("TUNSETIFF 失败: %v", errno)
	}
	f := os.NewFile(uintptr(fd), "/dev/net/tun")

	steps := [][]string{
		{"link", "set", "dev", name, "mtu", strconv.Itoa(mtu)},
		{"addr", "add", cidr, "dev", name},
		{"link", "set", "dev", name, "up"},
	}
	for _, args := range steps {
		out, err := exec.Command("ip", args...).CombinedOutput()
		if err != nil && !strings.Contains(string(out), "File exists") {
			f.Close()
			return nil, fmt.Errorf("ip %s 失败: %v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	// 放宽反向路径校验，避免虚拟网段报文被内核丢弃
	_ = exec.Command("sysctl", "-w", "net.ipv4.conf."+name+".rp_filter=0").Run()
	_ = exec.Command("sysctl", "-w", "net.ipv4.conf.all.rp_filter=0").Run()
	_ = exec.Command("ip", "link", "set", "dev", name, "multicast", "off").Run()
	tuneRoute(name, cidr)

	return &linuxDevice{f: f, name: name}, nil
}

// tuneRoute 给虚拟网段设置更大的 TCP 初始拥塞窗口。
// 默认值只有 10 个 MSS，在高 RTT 的隧道上下载前十几秒会卡在几百 KB/s。
func tuneRoute(name, cidr string) {
	_, ipn, err := net.ParseCIDR(cidr)
	if err != nil {
		return
	}
	_ = exec.Command("ip", "route", "change", ipn.String(), "dev", name,
		"initcwnd", "256", "initrwnd", "256").Run()
}

func (d *linuxDevice) Name() string { return d.name }

func (d *linuxDevice) Read(p []byte) (int, error) { return d.f.Read(p) }

func (d *linuxDevice) Write(p []byte) error {
	_, err := d.f.Write(p)
	return err
}

func (d *linuxDevice) Close() error { return d.f.Close() }

// SetAddr 在线修改设备地址（用于服务端重新分配 IP）。
func SetAddr(d Device, cidr string) error {
	out, err := exec.Command("ip", "addr", "replace", cidr, "dev", d.Name()).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ip addr replace 失败: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
