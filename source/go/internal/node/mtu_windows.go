//go:build windows

package node

import (
	"fmt"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
)

// physicalMTU 读取主物理网卡的 MTU。
// 典型故障：配置里写 mtu=2700，物理网卡只有 1500，TUN 收 2700 字节 IP 包后
// 再加 UDP 封装必然超过物理 MTU，被拆成 IP 分片。分片丢包让 TCP 反复降窗，
// 表现就是"传输开局很慢，慢慢才爬起来"。
func physicalMTU(tunnelIface string, tunnelPrefix netip.Prefix) int {
	idx := primaryPhysicalInterface(tunnelPrefix, tunnelIface)
	if idx == 0 {
		return 0
	}
	// 只输出一个数字，避免 netsh 的本地化表头/中文网卡名造成解析问题。
	expr := fmt.Sprintf("(Get-NetIPInterface -InterfaceIndex %d -AddressFamily IPv4).NlMtu", idx)
	out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", expr).Output()
	if err != nil {
		return 0
	}
	mtu, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || mtu < 576 {
		return 0
	}
	return mtu
}

// effectiveMTU 按物理网卡 MTU 扣掉 100 字节封装开销（raw 24 / 加密 64 + IP/UDP 28）。
// 已写死 2700 的旧配置会被自动降下来，无需改配置文件。
func effectiveMTU(cfgMTU int, tunnelIface string, tunnelPrefix netip.Prefix, probe bool) int {
	mtu := cfgMTU
	if mtu <= 0 {
		mtu = 1380
	}
	if probe {
		if phys := physicalMTU(tunnelIface, tunnelPrefix); phys >= 576 {
			if cap := phys - 100; mtu > cap {
				mtu = cap
			}
		}
	}
	if mtu < 576 {
		mtu = 576
	}
	return mtu
}
