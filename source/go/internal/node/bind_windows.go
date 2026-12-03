//go:build windows

package node

import (
	"net"
	"net/netip"
	"syscall"
)

var ws2 = syscall.NewLazyDLL("ws2_32.dll")

const (
	// IP_UNICAST_IF 绑定 socket 的出站接口（索引，网络字节序）。
	// 该选项属于 IPPROTO_IP 层（0），不是 SOL_SOCKET（0xffff）。
	// 用错层会被内核静默忽略，导致打洞包源 IP 随机选到虚拟网卡地址，
	// 同 NAT 后的两个 Windows 节点观测地址错误、无法直连。
	ipUnicastIf = 31
	ipProtoIP   = 0
)

// bindOutboundInterface 把 UDP socket 的出站接口锁定到主物理网卡。
// 关键：必须让发往服务端和对端公网地址的报文源 IP 是物理网卡地址。
// 若源 IP 变成 lynet 虚拟网卡地址，服务端会把该虚拟 IP 作为观测地址
// 下发给所有节点，其他节点随后把封包发进隧道，形成自激环路并打满上行带宽。
//
// 注意：IP_UNICAST_IF 只影响内核选路，不影响收包，因此不会破坏多路径直连。
// 找不到合适的物理网卡时保持默认行为（不绑定）。
func bindOutboundInterface(conn *net.UDPConn, tunnelPrefix netip.Prefix, tunnelIface string) {
	idx := primaryPhysicalInterface(tunnelPrefix, tunnelIface)
	if idx == 0 {
		return
	}
	rc, err := conn.SyscallConn()
	if err != nil {
		return
	}
	_ = rc.Control(func(fd uintptr) {
		// Windows 要求网络字节序的接口索引。
		v := (idx >> 24) | ((idx >> 8) & 0xff00) | ((idx << 8) & 0xff0000) | ((idx << 24) & 0xff000000)
		_ = syscall.SetsockoptInt(syscall.Handle(fd), ipProtoIP, ipUnicastIf, int(v))
	})
}

// primaryPhysicalInterface 选出主物理网卡索引：跳过回环、down 状态、
// lynet 虚拟网卡本身，以及地址落在虚拟网段内的网卡（如 ZeroTier 虚拟网卡）。
func primaryPhysicalInterface(tunnelPrefix netip.Prefix, tunnelIface string) uint32 {
	ifaces, err := net.Interfaces()
	if err != nil {
		return 0
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		if tunnelIface != "" && ifc.Name == tunnelIface {
			continue
		}
		// ZeroTier/Docker/Hyper-V 等 overlay 网卡也可能排在物理网卡之前；
		// 绑定到它们会让服务端观测到错误的公网地址，甚至形成两个 overlay
		// 互相承载的流量环路。
		if isVirtualIface(ifc.Name) {
			continue
		}
		for _, a := range ifcsAddrs(ifc) {
			ip, ok := netip.AddrFromSlice(a.To4())
			if !ok || !ip.IsValid() || ip.IsLoopback() {
				continue
			}
			if tunnelPrefix.IsValid() && tunnelPrefix.Contains(ip) {
				continue
			}
			return uint32(ifc.Index)
		}
	}
	return 0
}

func ifcsAddrs(ifc net.Interface) []net.IP {
	addrs, err := ifc.Addrs()
	if err != nil {
		return nil
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			out = append(out, ipn.IP)
		}
	}
	return out
}
