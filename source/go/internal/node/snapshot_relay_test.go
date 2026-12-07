package node

import (
	"net/netip"
	"testing"
	"time"

	"lynet/internal/cfg"
	"lynet/internal/proto"
)

func TestSnapshotReportsRelayName(t *testing.T) {
	var self, target, relay [8]byte
	self[0], target[0], relay[0] = 1, 2, 3
	n := &Node{
		ID:       self,
		Cfg:      &cfg.Config{Name: "self", RelayEnabled: true},
		Identity: &cfg.Identity{ID: "self"},
		peers:    map[[8]byte]*Peer{},
	}
	n.peers[target] = &Peer{ID: target, Name: "target", IP: netip.MustParseAddr("10.88.0.2"), online: true}
	n.peers[relay] = &Peer{ID: relay, Name: "relaybox", IP: netip.MustParseAddr("10.88.0.3"), online: true}
	n.applyRelayRoutes(map[string]string{hexID(2): hexID(3)})

	st := n.Snapshot()
	if len(st.Peers) != 2 {
		t.Fatalf("期望 2 个对端，实际 %d", len(st.Peers))
	}
	for _, p := range st.Peers {
		switch p.Name {
		case "target":
			if p.Relay != "relaybox" {
				t.Fatalf("客户端中继名称错误: %q", p.Relay)
			}
		case "relaybox":
			if p.Relay != "" {
				t.Fatalf("未配置中继的对端不应显示中继: %q", p.Relay)
			}
		}
	}

	n.defaultServerRelay.Store(true)
	n.applyRelayRoutes(nil)
	st = n.Snapshot()
	for _, p := range st.Peers {
		if p.Name == "target" && p.Relay != "服务端" {
			t.Fatalf("服务器中继应显示为服务端，实际 %q", p.Relay)
		}
	}
}

func TestSnapshotRelayPolicy(t *testing.T) {
	newTargetNode := func(relayEnabled bool) (*Node, [8]byte) {
		var self, target [8]byte
		self[0], target[0] = 1, 2
		n := &Node{
			ID:       self,
			Cfg:      &cfg.Config{Name: "self", RelayEnabled: relayEnabled},
			Identity: &cfg.Identity{ID: "self"},
			peers:    map[[8]byte]*Peer{},
		}
		n.peers[target] = &Peer{ID: target, Name: "target", IP: netip.MustParseAddr("10.88.0.2"), online: true}
		return n, target
	}
	policyOf := func(n *Node) string {
		for _, p := range n.Snapshot().Peers {
			if p.Name == "target" {
				return p.RelayPolicy
			}
		}
		return ""
	}

	t.Run("explicit direct", func(t *testing.T) {
		n, _ := newTargetNode(true)
		n.applyRelayRoutes(map[string]string{hexID(2): proto.DirectRelayIDHex})
		if got := policyOf(n); got != "直连（拒绝中继）" {
			t.Fatalf("显式直连策略错误: %q", got)
		}
	})
	t.Run("mutual relay ignores local switch", func(t *testing.T) {
		n, _ := newTargetNode(false)
		n.applyAutoRelayRoutes(map[string]string{hexID(2): hexID(3)})
		if got := policyOf(n); got != "相互中继" {
			t.Fatalf("相互中继策略错误: %q", got)
		}
	})
	t.Run("manual relay", func(t *testing.T) {
		n, _ := newTargetNode(true)
		n.applyRelayRoutes(map[string]string{hexID(2): hexID(3)})
		if got := policyOf(n); got != "指定的中继设备" {
			t.Fatalf("指定中继策略错误: %q", got)
		}
	})
	t.Run("server relay", func(t *testing.T) {
		n, _ := newTargetNode(true)
		n.applyRelayRoutes(map[string]string{hexID(2): proto.ServerRelayIDHex})
		if got := policyOf(n); got != "服务器中继" {
			t.Fatalf("服务器中继策略错误: %q", got)
		}
	})
	t.Run("default server relay", func(t *testing.T) {
		n, _ := newTargetNode(true)
		n.defaultServerRelay.Store(true)
		if got := policyOf(n); got != "服务器中继" {
			t.Fatalf("默认服务器中继策略错误: %q", got)
		}
	})
	t.Run("follow default", func(t *testing.T) {
		n, _ := newTargetNode(false)
		if got := policyOf(n); got != "跟随默认" {
			t.Fatalf("默认策略错误: %q", got)
		}
	})
}

// 回归：active 端点还热着但已超过 confirmedRxTTL 没有数据/PONG 确认时，
// relayFor 会选中继。快照必须同步把 Direct 改成 false，否则会出现
// “直连=是、Cost=1，却显示中继且整行蓝色”的自相矛盾输出。
func TestSnapshotDirectMatchesRelayRoute(t *testing.T) {
	var self, target, relay [8]byte
	self[0], target[0], relay[0] = 1, 2, 3
	newNode := func(confirmed bool) *Node {
		n := &Node{
			ID:       self,
			Cfg:      &cfg.Config{Name: "self", RelayEnabled: false},
			Identity: &cfg.Identity{ID: "self"},
			peers:    map[[8]byte]*Peer{},
		}
		p := &Peer{
			ID:        target,
			Name:      "target",
			IP:        netip.MustParseAddr("10.88.0.2"),
			online:    true,
			hasActive: true,
			active:    netip.AddrPortFrom(netip.MustParseAddr("1.2.3.4"), 7789),
		}
		p.activeSeen.Store(time.Now().UnixNano())
		if confirmed {
			p.confirmedRx.Store(time.Now().UnixNano())
		}
		n.peers[target] = p
		n.peers[relay] = &Peer{ID: relay, Name: "relaybox", IP: netip.MustParseAddr("10.88.0.3"), online: true}
		n.applyAutoRelayRoutes(map[string]string{hexID(2): hexID(3)})
		return n
	}
	targetStatus := func(n *Node) PeerStatus {
		for _, p := range n.Snapshot().Peers {
			if p.Name == "target" {
				return p
			}
		}
		t.Fatal("未找到 target 对端")
		return PeerStatus{}
	}

	t.Run("unconfirmed active with mutual relay is not direct", func(t *testing.T) {
		p := targetStatus(newNode(false))
		if p.Direct {
			t.Fatal("实际数据已走中继，Direct 不应为 true")
		}
		if p.Relay != "relaybox" {
			t.Fatalf("中继名称错误: %q", p.Relay)
		}
		if p.Cost != 2 {
			t.Fatalf("中继链路 Cost 应为 2，实际 %d", p.Cost)
		}
		if p.RelayPolicy != "相互中继" {
			t.Fatalf("策略错误: %q", p.RelayPolicy)
		}
	})
	t.Run("confirmed direct still wins", func(t *testing.T) {
		p := targetStatus(newNode(true))
		if !p.Direct {
			t.Fatal("确认直连应显示直连")
		}
		if p.Relay != "" {
			t.Fatalf("确认直连不应显示中继: %q", p.Relay)
		}
		if p.Cost != 1 {
			t.Fatalf("直连 Cost 应为 1，实际 %d", p.Cost)
		}
		if p.RelayPolicy != "相互中继" {
			t.Fatalf("策略列仍应显示相互中继: %q", p.RelayPolicy)
		}
	})
}
