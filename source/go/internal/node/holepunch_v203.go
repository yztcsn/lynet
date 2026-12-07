// v2.0.3 打洞增强的公共辅助函数。
//
//  1. udpWriteHole：控制包同时从主端口和副端口发出，打开两条 NAT 映射；
//  2. wakeNAT：仿 ZeroTier 的 4 字节垃圾包，先用极小包打开 NAT/状态防火墙，
//     再发真正的加密探测包。垃圾包只有 4 字节，会被对端包分类器直接忽略，
//     不参与会话认证、active 切换与候选打分。
package node

import "net/netip"

var natWakeBytes = []byte{0, 0, 0, 0}

// udpWriteAux 从副端口发包，复用与 udpWrite 相同的安全过滤。
func (n *Node) udpWriteAux(pkt []byte, dst netip.AddrPort) error {
	if n.udpAux == nil || !dst.IsValid() {
		return nil
	}
	if n.isVirtualIP(dst.Addr()) || n.isExcludedIP(dst.Addr()) {
		return nil
	}
	if dst.Addr().Is4In6() {
		dst = netip.AddrPortFrom(dst.Addr().Unmap(), dst.Port())
	}
	_, err := n.udpAux.WriteToUDPAddrPort(pkt, dst)
	return err
}

// udpWriteHole 把打洞控制包从主、副两个 UDP 端口各发一次。
// 数据面（真实 IP 包）仍只走活跃路径，不会因此翻倍。
func (n *Node) udpWriteHole(pkt []byte, dst netip.AddrPort) error {
	err := n.udpWrite(pkt, dst)
	if e := n.udpWriteAux(pkt, dst); e != nil && err == nil {
		err = e
	}
	return err
}

// wakeNAT 向目标地址发一个 4 字节垃圾包，触发网关创建映射/打开过滤规则。
// 直接使用裸 socket 写入，避免污染业务统计与会话状态。
func (n *Node) wakeNAT(dst netip.AddrPort) {
	if !dst.IsValid() || n.isVirtualIP(dst.Addr()) || n.isExcludedIP(dst.Addr()) {
		return
	}
	if dst.Addr().Is4In6() {
		dst = netip.AddrPortFrom(dst.Addr().Unmap(), dst.Port())
	}
	_, _ = n.udp.WriteToUDPAddrPort(natWakeBytes, dst)
	if n.udpAux != nil {
		_, _ = n.udpAux.WriteToUDPAddrPort(natWakeBytes, dst)
	}
}
