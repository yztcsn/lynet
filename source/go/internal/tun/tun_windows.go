//go:build windows

package tun

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// 通过 wintun.dll（L3 驱动，按需自动安装驱动）实现 Windows 虚拟网卡。
// wintun.dll 必须与 lynet.exe 放在同一目录。
var (
	modWintun = syscall.NewLazyDLL("wintun.dll")

	procCreateAdapter  = modWintun.NewProc("WintunCreateAdapter")
	procOpenAdapter    = modWintun.NewProc("WintunOpenAdapter")
	procCloseAdapter   = modWintun.NewProc("WintunCloseAdapter")
	procStartSession   = modWintun.NewProc("WintunStartSession")
	procEndSession     = modWintun.NewProc("WintunEndSession")
	procReceivePacket  = modWintun.NewProc("WintunReceivePacket")
	procReleaseReceive = modWintun.NewProc("WintunReleaseReceivePacket")
	procAllocateSend   = modWintun.NewProc("WintunAllocateSendPacket")
	procSendPacket     = modWintun.NewProc("WintunSendPacket")
	procGetReadEvent   = modWintun.NewProc("WintunGetReadWaitEvent")
	modKernel32        = syscall.NewLazyDLL("kernel32.dll")
	procResetEvent     = modKernel32.NewProc("ResetEvent")
)

const (
	ringCapacity   = 0x1000000 // 16 MiB
	errorNoMore    = 259       // ERROR_NO_MORE_ITEMS
	errorHandleEOF = 38        // ERROR_HANDLE_EOF
)

type winDevice struct {
	mu      sync.RWMutex // 保护 session 句柄，Close 必须等在途 Read/Write 完成
	adapter uintptr
	session uintptr
	event   uintptr
	name    string
}

func utf16Ptr(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return nil
	}
	return p
}

// Open 创建（或复用）名为 name 的 wintun 网卡并配置地址。
// cidr 形如 10.88.0.2/16。
func Open(name, cidr string, mtu int) (Device, error) {
	if err := modWintun.Load(); err != nil {
		return nil, fmt.Errorf("加载 wintun.dll 失败（请确认它与 lynet.exe 同目录）: %w", err)
	}

	nameP := utf16Ptr(name)
	tunnelP := utf16Ptr("lynet")
	var adapter uintptr
	if r, _, _ := procCreateAdapter.Call(uintptr(unsafe.Pointer(nameP)), uintptr(unsafe.Pointer(tunnelP)), 0); r != 0 {
		adapter = r
	} else if r, _, _ := procOpenAdapter.Call(uintptr(unsafe.Pointer(nameP))); r != 0 {
		adapter = r
	} else {
		return nil, fmt.Errorf("创建虚拟网卡 %q 失败（需要管理员权限）: %v", name, syscall.GetLastError())
	}

	session, _, _ := procStartSession.Call(adapter, uintptr(ringCapacity))
	if session == 0 {
		procCloseAdapter.Call(adapter)
		return nil, fmt.Errorf("启动 wintun 会话失败: %v", syscall.GetLastError())
	}
	event, _, _ := procGetReadEvent.Call(session)

	d := &winDevice{adapter: adapter, session: session, event: event, name: name}
	if err := setAddress(name, cidr); err != nil {
		d.Close()
		return nil, err
	}
	setMTU(name, mtu)
	setHighMetric(name)
	return d, nil
}

func (d *winDevice) Name() string { return d.name }

func (d *winDevice) Read(p []byte) (int, error) {
	for {
		// 每轮只在真正调用 Wintun 期间持读锁：Close 拿写锁后把 session 置 0，
		// 下一轮立刻退出，既不会 use-after-free，也不会把 Close 卡在等待事件上。
		d.mu.RLock()
		if d.session == 0 {
			d.mu.RUnlock()
			return 0, errors.New("wintun 会话已结束")
		}
		var size uint32
		// 必须用 LazyProc.Call 返回的 Errno：再调一次 GetLastError() 会拿到
		// 运行时其它 syscall 覆盖过的值，空队列被误判成错误后 tunLauncher
		// 会 sleep 100ms，造成 ICMP 时延呈锯齿状（实测 30~100ms）。
		pkt, _, lastErr := procReceivePacket.Call(d.session, uintptr(unsafe.Pointer(&size)))
		if pkt != 0 {
			src := unsafe.Slice((*byte)(unsafe.Pointer(pkt)), int(size))
			n := copy(p, src)
			procReleaseReceive.Call(d.session, pkt)
			d.mu.RUnlock()
			return n, nil
		}
		d.mu.RUnlock()
		if lastErr == syscall.Errno(errorHandleEOF) {
			return 0, errors.New("wintun 会话已结束")
		}
		if lastErr != syscall.Errno(errorNoMore) {
			return 0, fmt.Errorf("wintun 读取失败: %v", lastErr)
		}
		// 队列空时事件可能仍处于 signaled（Wintun 不会自动清），
		// 直接 WaitForSingleObject 会立刻返回，形成每包一次 cgo 忙等。
		// 先清事件再等；短超时兜底，避免清事件与包到达之间丢唤醒。
		_, _, _ = procResetEvent.Call(d.event)
		_, _ = syscall.WaitForSingleObject(syscall.Handle(d.event), 50)
	}
}

func (d *winDevice) Write(p []byte) error {
	d.mu.RLock()
	if d.session == 0 {
		d.mu.RUnlock()
		return errors.New("wintun 会话已结束")
	}
	size := uint32(len(p))
	pkt, _, _ := procAllocateSend.Call(d.session, uintptr(size))
	if pkt == 0 {
		d.mu.RUnlock()
		return fmt.Errorf("wintun 分配发送缓冲区失败: %v", syscall.GetLastError())
	}
	dst := unsafe.Slice((*byte)(unsafe.Pointer(pkt)), len(p))
	copy(dst, p)
	procSendPacket.Call(d.session, pkt)
	d.mu.RUnlock()
	return nil
}

func (d *winDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.session != 0 {
		procEndSession.Call(d.session)
		d.session = 0
	}
	if d.adapter != 0 {
		procCloseAdapter.Call(d.adapter)
		d.adapter = 0
	}
	return nil
}

// SetAddr 在线修改网卡地址（服务端重新分配 IP 时）。
func SetAddr(d Device, cidr string) error { return setAddress(d.Name(), cidr) }

func setAddress(name, cidr string) error {
	ip, mask, err := splitCIDR(cidr)
	if err != nil {
		return err
	}
	// 已存在同网段地址时 netsh 会报错，先清空再设置
	_, _ = hideRun("netsh", "interface", "ipv4", "set", "address", "name="+name, "source=dhcp")
	out, err := hideRun("netsh", "interface", "ipv4", "set", "address", "name="+name, "source=static", "address="+ip, "mask="+mask, "gateway=none")
	if err != nil && !strings.Contains(string(out), "already") {
		return fmt.Errorf("配置网卡地址失败: %v %s", err, strings.TrimSpace(string(out)))
	}
	// gateway=none 时 Windows 通常会生成 on-link 路由，但全新网卡/异常路由表下
	// 可能缺失，导致"有虚拟 IP 却访问不了同网段其他节点"。显式加一条确保封包进入 Wintun。
	// 与 C++ 客户端保持一致。
	_ = addVirtualRoute(cidr, name)
	return nil
}

// addVirtualRoute 为虚拟网段添加指向 Wintun 网卡的路由。
func addVirtualRoute(cidr, name string) error {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return err
	}
	winDir := os.Getenv("WINDIR")
	if winDir == "" {
		winDir = `C:\Windows`
	}
	netsh := winDir + `\System32\netsh.exe`
	ones, _ := ipnet.Mask.Size()
	route := ipnet.IP.String() + "/" + strconv.Itoa(ones)
	out, err := hideRun(netsh, "interface", "ipv4", "add", "route", route,
		"interface="+name, "metric=5", "store=active")
	if err != nil && !strings.Contains(string(out), "already") && !strings.Contains(string(out), "已存在") {
		return fmt.Errorf("添加虚拟网段路由失败: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// setHighMetric 把虚拟网卡的路由指标调高，确保系统在选择出站接口时
// 永远不会选中它（没有默认网关也可能被自动路由选中）。一旦 lynet 的
// UDP socket 源 IP 变成虚拟 IP，发往服务端的注册包会被服务端当成对端
// 候选地址回传，进而形成隧道自激环路，瞬间打满上行带宽。
func setHighMetric(name string) {
	winDir := os.Getenv("WINDIR")
	if winDir == "" {
		winDir = `C:\Windows`
	}
	netsh := winDir + `\System32\netsh.exe`
	// interface metric 影响所有路由的优先级；9999 为可用最大值。
	_, _ = hideRun(netsh, "interface", "ipv4", "set", "interface", name, "metric=9999")
}

func setMTU(name string, mtu int) {
	if mtu <= 0 {
		return
	}
	// 刚创建 wintun 适配器时 netsh 偶尔还查不到它，直接设 MTU 会静默失败。
	// 优先用 PowerShell 的 Set-NetIPInterface（可靠），netsh 作为兜底。
	// 否则会出现一端 2700、另一端仍 1400 的 MSS 不匹配，吞吐腰斩。
	// SYSTEM 计划任务的 PATH 可能不含 System32，必须用绝对路径。
	winDir := os.Getenv("WINDIR")
	if winDir == "" {
		winDir = `C:\Windows`
	}
	psExe := winDir + `\System32\WindowsPowerShell\v1.0\powershell.exe`
	netshExe := winDir + `\System32\netsh.exe`
	ps := fmt.Sprintf("Set-NetIPInterface -InterfaceAlias '%s' -NlMtuBytes %d -ErrorAction Stop", name, mtu)
	for i := 0; i < 6; i++ {
		if _, err := hideRun(psExe, "-NoProfile", "-NonInteractive", "-Command", ps); err == nil {
			return
		}
		out, err := hideRun(netshExe, "interface", "ipv4", "set", "subinterface", name, "mtu="+strconv.Itoa(mtu), "store=persistent")
		if err == nil && (strings.Contains(string(out), "确定") || strings.Contains(string(out), "OK")) {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func splitCIDR(cidr string) (ip, mask string, err error) {
	ipAddr, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return "", "", fmt.Errorf("地址格式错误 %q: %w", cidr, err)
	}
	ones, _ := ipnet.Mask.Size()
	m := net.CIDRMask(ones, 32)
	return ipAddr.String(), net.IP(m).String(), nil
}

// hideRun 静默执行外部命令（不弹窗）。
func hideRun(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return cmd.CombinedOutput()
}
