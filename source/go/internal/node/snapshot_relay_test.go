package node

import (
	"net/netip"
	"testing"

	"lynet/internal/cfg"
)

func TestSnapshotReportsRelayName(t *testing.T) {
	var self, target, relay [8]byte
	self[0], target[0], relay[0] = 1, 2, 3
	n := &Node{
		ID:       self,
		Cfg:      &cfg.Config{Name: "self"},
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
