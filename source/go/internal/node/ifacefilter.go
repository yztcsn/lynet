package node

import "strings"

// virtualIfacePrefixes 是虚拟/隧道网卡名称前缀（小写比较）。
//
// 这些网卡上的 IPv4 地址只在各自的虚拟网络内部有意义，绝不是从公网或
// 普通局域网可达的 UDP 地址。一旦把它们当成"本机局域网地址"上报给服务端，
// 所有对端都会收到一条看起来很近、实际是黑洞的候选：
//   - 打洞包发往它，永远收不到回包，直连状态长期为"否"；
//   - 更糟的是它会进入 localNets，让 sameLAN() 把对端同网段的虚拟地址
//     误判成"同一局域网"，拿到比公网更高的优先级，从而把流量牢牢钉在
//     这条死路上（实测多台机器都装了 Docker/VMware/ZeroTier 时必然发生）。
//
// 典型来源：ZeroTier(10.147.17.x)、Docker(172.17/172.18)、VMware VMnet
// (192.168.200.x)、Hyper-V / WSL vEthernet(172.x)、VirtualBox Host-Only。
var virtualIfacePrefixes = []string{
	"zerotier",
	"zt",
	"vethernet",
	"vmware",
	"vmnet",
	"virtualbox",
	"vbox",
	"docker",
	"br-",
	"veth",
	"virbr",
	"lxcbr",
	"cni",
	"flannel",
	"kube",
	"tap",
	"tun",
	"wg",
	"wintun",
	"openvpn",
	"wireguard",
	"tailscale",
	"isatap",
	"teredo",
	"npcap",
	"loopback",
	"bluetooth",
	"hamachi",
	"radmin",
}

// virtualIfaceKeywords 覆盖名称里带后缀/括号的情况，例如
// "Ethernet 2 (ZeroTier One)"、"以太网 (Hyper-V Virtual Switch)"。
var virtualIfaceKeywords = []string{
	"zerotier",
	"vethernet",
	"virtualbox",
	"hyper-v",
	"vmware",
	"docker",
	"wsl",
	"wireguard",
	"openvpn",
	"tailscale",
}

// isVirtualIface 判断网卡是否是虚拟/隧道网卡。
// 只按名称判断：Go 的 net 包在三个平台上都拿不到 IfType，
// 而这些产品的网卡名称是稳定且可识别的。
func isVirtualIface(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	for _, p := range virtualIfacePrefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	for _, k := range virtualIfaceKeywords {
		if strings.Contains(n, k) {
			return true
		}
	}
	return false
}
