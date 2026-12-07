package node

import (
	"net/netip"
	"testing"

	"lynet/internal/cfg"
)

// v2.0.0：中继默认关闭，纯 P2P；显式开启后才允许中继路由。
func TestRelayDisabledByDefaultV200(t *testing.T) {
	var self, target, relay [8]byte
	self[0], target[0], relay[0] = 1, 2, 3
	n := &Node{ID: self, Cfg: &cfg.Config{Name: "self"}, peers: map[[8]byte]*Peer{}}
	n.peers[target] = &Peer{ID: target, online: true}
	n.peers[relay] = &Peer{ID: relay, online: true}
	n.applyRelayRoutes(map[string]string{hexID(2): hexID(3)})
	n.defaultServerRelay.Store(true)

	if _, ok := n.relayFor(target); ok {
		t.Fatal("relay_enabled 默认 false 时不应走客户端中继")
	}

	n.Cfg.RelayEnabled = true
	if via, ok := n.relayFor(target); !ok || via != relay {
		t.Fatalf("开启中继后应走 %x, got %x ok=%v", relay, via, ok)
	}
}

// v2.0.0：链路 cost 语义——直连 1 / 中继 2 / 未连通 0。
func TestPeerCostV200(t *testing.T) {
	var self, direct, via, offline [8]byte
	self[0], direct[0], via[0], offline[0] = 1, 2, 3, 4
	n := &Node{
		ID:       self,
		Cfg:      &cfg.Config{Name: "self", RelayEnabled: true},
		Identity: &cfg.Identity{ID: "self"},
		peers:    map[[8]byte]*Peer{},
	}
	n.peers[direct] = &Peer{ID: direct, Name: "direct", IP: netip.MustParseAddr("10.88.0.2"), online: true, hasActive: true}
	n.peers[direct].activeSeen.Store(0)
	n.peers[via] = &Peer{ID: via, Name: "via", IP: netip.MustParseAddr("10.88.0.3"), online: true}
	n.peers[offline] = &Peer{ID: offline, Name: "offline", IP: netip.MustParseAddr("10.88.0.4")}
	n.applyRelayRoutes(map[string]string{hexID(2): hexID(3)})

	st := n.Snapshot()
	costs := map[string]int{}
	for _, p := range st.Peers {
		costs[p.Name] = p.Cost
	}
	// direct 的 activeSeen 是 0（很久没回包），Snapshot 判定 direct=false，
	// 但 applyRelayRoutes 给它配了中继，因此 cost=2；via 未连通=0。
	if costs["direct"] != 2 {
		t.Fatalf("中继链路 cost 应为 2, got %d", costs["direct"])
	}
	if costs["via"] != 0 {
		t.Fatalf("未连通链路 cost 应为 0, got %d", costs["via"])
	}
}

// v2.0.0：MTU 探测开关关闭时不按物理网卡下调。
func TestMTUProbeToggleV200(t *testing.T) {
	if got := effectiveMTU(1380, "lynet-no-such-iface", netip.Prefix{}, false); got != 1380 {
		t.Fatalf("probe=false 应保持配置 MTU 1380, got %d", got)
	}
	if got := effectiveMTU(0, "lynet-no-such-iface", netip.Prefix{}, false); got != 1380 {
		t.Fatalf("probe=false 且未配置时应为默认 1380, got %d", got)
	}
	if got := effectiveMTU(100, "lynet-no-such-iface", netip.Prefix{}, false); got != 576 {
		t.Fatalf("MTU 下限应钳制到 576, got %d", got)
	}
}

// 相互中继：服务端明确下发的路由即使 relay_enabled=false 也应生效，
// 且优先级高于手动中继/学习路由/服务器中继。
func TestAutoRelayWorksWithoutLocalSwitch(t *testing.T) {
	var self, target, auto, manual [8]byte
	self[0], target[0], auto[0], manual[0] = 1, 2, 3, 4
	n := &Node{ID: self, Cfg: &cfg.Config{Name: "self", RelayEnabled: false}, peers: map[[8]byte]*Peer{}}
	n.peers[target] = &Peer{ID: target, online: true}
	n.peers[auto] = &Peer{ID: auto, online: true}
	n.peers[manual] = &Peer{ID: manual, online: true}
	// 手动中继存在但本地开关关闭 -> 不生效
	n.applyRelayRoutes(map[string]string{hexID(2): hexID(4)})
	n.defaultServerRelay.Store(true)
	// 相互中继下发
	n.applyAutoRelayRoutes(map[string]string{hexID(2): hexID(3)})

	if via, ok := n.relayFor(target); !ok || via != auto {
		t.Fatalf("相互中继应优先生效并忽略 relay_enabled=false, got %x ok=%v", via, ok)
	}
}
