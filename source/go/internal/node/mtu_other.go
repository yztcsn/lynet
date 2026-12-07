//go:build !windows

package node

import (
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// physicalMTU 读取承载隧道流量的物理网卡 MTU（Linux）。
// 遍历 /sys/class/net，跳过 TUN/回环/虚拟网卡，取 MTU 最小的活动物理网卡，
// 保证隧道封装加上去后不会超过最窄的一跳。
func physicalMTU(tunnelIface string, tunnelPrefix netip.Prefix) int {
	base := "/sys/class/net"
	ents, err := os.ReadDir(base)
	if err != nil {
		return 0
	}
	best := 0
	for _, e := range ents {
		name := e.Name()
		if name == tunnelIface || name == "lo" {
			continue
		}
		// 跳过常见虚拟网卡：否则 ZeroTier/Docker 的 1500 会掩盖真实物理 MTU。
		if strings.HasPrefix(name, "lynet") || strings.HasPrefix(name, "zt") ||
			strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "veth") ||
			strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "virbr") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(base, name, "mtu"))
		if err != nil {
			continue
		}
		v, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || v < 576 {
			continue
		}
		if best == 0 || v < best {
			best = v
		}
	}
	return best
}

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
