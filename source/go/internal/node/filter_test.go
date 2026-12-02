package node

import (
	"testing"

	"lynet/internal/cfg"
)

func makeIPv4UDP(sport, dport int) []byte {
	b := make([]byte, 24)
	b[0] = 0x45
	b[9] = 17
	b[20] = byte(sport >> 8)
	b[21] = byte(sport)
	b[22] = byte(dport >> 8)
	b[23] = byte(dport)
	return b
}

func TestBlockedTUNPort(t *testing.T) {
	n := &Node{Cfg: &cfg.Config{BlockedPorts: []int{9993}}}
	pkt := makeIPv4UDP(12345, 9993)
	if !n.blockedIPv4(pkt) || !n.blockedTUNPort(17, pkt, 20, len(pkt)) {
		t.Fatal("destination port 9993 should be blocked")
	}
	pkt = makeIPv4UDP(9993, 54321)
	if !n.blockedTUNPort(17, pkt, 20, len(pkt)) {
		t.Fatal("source port 9993 should be blocked")
	}
	pkt = makeIPv4UDP(12345, 443)
	if n.blockedTUNPort(17, pkt, 20, len(pkt)) {
		t.Fatal("unrelated port should pass")
	}
	if !n.blockedTUNPort(6, makeIPv4UDP(12345, 9993), 20, 24) {
		t.Fatal("TCP port 9993 should be blocked as well")
	}
	if n.blockedTUNPort(1, makeIPv4UDP(12345, 9993), 20, 24) {
		t.Fatal("ICMP has no TCP/UDP ports")
	}
	n.Cfg.BlockedPorts = nil
	if n.blockedTUNPort(17, makeIPv4UDP(1, 9993), 20, 24) {
		t.Fatal("empty blocklist must disable filtering")
	}
}
