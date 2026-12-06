package node

import (
	"io"
	"log"
	"net/netip"
	"testing"

	"lynet/internal/cfg"
)

// newExcludeNode 构造一个带默认 overlay 排除网段的节点，用于验证候选过滤。
func newExcludeNode() *Node {
	n := &Node{
		Cfg:         &cfg.Config{},
		log:         log.New(io.Discard, "", 0),
		peers:       map[[8]byte]*Peer{},
		stop:        make(chan struct{}),
		excludeNets: mustPrefixes([]string{"172.16.0.0/12", "10.147.0.0/16", "10.242.0.0/16"}),
	}
	if pfx, err := netip.ParsePrefix("10.88.0.0/16"); err == nil {
		n.tunnelPrefix.Store(pfx.Masked())
	}
	return n
}

// TestExcludeOverlayCandidates 验证第三方 overlay/容器网段地址不会成为打洞候选。
// 这是「ZeroTier 能直连、lynet 不能」以及双 overlay 隧道套隧道问题的回归测试。
func TestExcludeOverlayCandidates(t *testing.T) {
	n := newExcludeNode()
	p := &Peer{ID: [8]byte{1}}
	n.peers[p.ID] = p

	cases := []struct {
		addr string
		want bool // 是否应被 addCandidateLocked 接受
	}{
		{"172.16.0.4:7789", false},      // ZeroTier/Docker 默认段
		{"172.31.255.1:7789", false},    // 172.16/12 上界
		{"10.147.17.5:7789", false},     // ZeroTier 默认段
		{"10.242.0.2:7789", false},      // 新版 ZeroTier 段
		{"10.88.0.9:7789", false},       // lynet 自己的虚拟网段
		{"121.229.117.167:55803", true}, // 公网候选必须保留
		{"192.168.1.150:7789", true},    // 真实局域网候选必须保留
	}
	for _, tc := range cases {
		ap := netip.MustParseAddrPort(tc.addr)
		got := n.addCandidateLocked(p, ap)
		if got != tc.want {
			t.Errorf("候选 %s: 接受=%v，期望 %v", tc.addr, got, tc.want)
		}
	}
}

// TestIsExcludedIPV4Mapped 验证 IPv4-mapped IPv6 地址也能被正确排除，
// 避免双栈 socket 下 172.16.x 以 ::ffff: 形式绕过过滤。
func TestIsExcludedIPV4Mapped(t *testing.T) {
	n := newExcludeNode()
	mapped := netip.MustParseAddr("::ffff:172.16.0.4")
	if !n.isExcludedIP(mapped) {
		t.Fatal("IPv4-mapped 的 172.16.0.4 应被排除")
	}
}
