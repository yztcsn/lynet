package node

import (
	"net/netip"
	"testing"

	"lynet/internal/cfg"
	"lynet/internal/proto"
)

// v2.0.0：无服务端明确指令时默认纯 P2P（学习路由/兜底受 relay_enabled 约束）；
// 服务端明确下发的手动中继是管理员指令，即使 relay_enabled=false 也生效。
func TestRelayDisabledByDefaultV200(t *testing.T) {
	var self, target, relay [8]byte
	self[0], target[0], relay[0] = 1, 2, 3
	n := &Node{ID: self, Cfg: &cfg.Config{Name: "self"}, peers: map[[8]byte]*Peer{}}
	n.peers[target] = &Peer{ID: target, online: true}
	n.peers[relay] = &Peer{ID: relay, online: true}

	// 只有默认兜底、没有服务端明确指令时：relay_enabled=false 保持纯 P2P。
	n.defaultServerRelay.Store(true)
	if _, ok := n.relayFor(target); ok {
		t.Fatal("relay_enabled=false 且无明确指令时不应走兜底中继")
	}

	// 服务端下发的手动中继是指令：不受本地开关限制。
	n.applyRelayRoutes(map[string]string{hexID(2): hexID(3)})
	if via, ok := n.relayFor(target); !ok || via != relay {
		t.Fatalf("手动中继应生效, got %x ok=%v", via, ok)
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

// 相互中继：服务端明确下发的路由即使 relay_enabled=false 也应生效。
func TestAutoRelayWorksWithoutLocalSwitch(t *testing.T) {
	var self, target, auto [8]byte
	self[0], target[0], auto[0] = 1, 2, 3
	n := &Node{ID: self, Cfg: &cfg.Config{Name: "self", RelayEnabled: false}, peers: map[[8]byte]*Peer{}}
	n.peers[target] = &Peer{ID: target, online: true}
	n.peers[auto] = &Peer{ID: auto, online: true}
	n.defaultServerRelay.Store(true)
	// 相互中继下发
	n.applyAutoRelayRoutes(map[string]string{hexID(2): hexID(3)})

	if via, ok := n.relayFor(target); !ok || via != auto {
		t.Fatalf("相互中继应生效并忽略 relay_enabled=false, got %x ok=%v", via, ok)
	}
}

// 方案 A：手动/服务器中继优先级高于相互中继，且不受 relay_enabled 限制。
// lynet peers 的策略列必须与之一致（服务器中继，而非相互中继/跟随默认）。
func TestManualRelayWinsOverAuto(t *testing.T) {
	var self, target, auto, manual [8]byte
	self[0], target[0], auto[0], manual[0] = 1, 2, 3, 4
	newNode := func(relayEnabled bool) *Node {
		n := &Node{ID: self, Cfg: &cfg.Config{Name: "self", RelayEnabled: relayEnabled}, peers: map[[8]byte]*Peer{}}
		n.peers[target] = &Peer{ID: target, online: true}
		n.peers[auto] = &Peer{ID: auto, online: true}
		n.peers[manual] = &Peer{ID: manual, online: true}
		n.applyRelayRoutes(map[string]string{hexID(2): hexID(4)})
		n.applyAutoRelayRoutes(map[string]string{hexID(2): hexID(3)})
		return n
	}
	for _, enabled := range []bool{true, false} {
		n := newNode(enabled)
		if via, ok := n.relayFor(target); !ok || via != manual {
			t.Fatalf("relay_enabled=%v: 手动中继应压过相互中继, got %x ok=%v", enabled, via, ok)
		}
		if got := n.relayPolicyFor(target); got != "指定的中继设备" {
			t.Fatalf("relay_enabled=%v: 策略应为指定的中继设备, got %q", enabled, got)
		}
	}
}

// 方案 A：手动"服务器中继"同样压过相互中继，peers 显示"服务器中继"。
func TestManualServerRelayWinsOverAuto(t *testing.T) {
	var self, target, auto [8]byte
	self[0], target[0], auto[0] = 1, 2, 3
	n := &Node{ID: self, Cfg: &cfg.Config{Name: "self", RelayEnabled: false}, peers: map[[8]byte]*Peer{}}
	n.peers[target] = &Peer{ID: target, online: true}
	n.peers[auto] = &Peer{ID: auto, online: true}
	n.applyRelayRoutes(map[string]string{hexID(2): proto.ServerRelayIDHex})
	n.applyAutoRelayRoutes(map[string]string{hexID(2): hexID(3)})

	if via, ok := n.relayFor(target); !ok || via != serverRelayID {
		t.Fatalf("服务器中继应压过相互中继, got %x ok=%v", via, ok)
	}
	if got := n.relayPolicyFor(target); got != "服务器中继" {
		t.Fatalf("策略应为服务器中继, got %q", got)
	}
}
