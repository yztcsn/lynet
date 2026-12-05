package main

import (
	"encoding/hex"
	"net"
	"net/netip"
	"testing"
	"time"

	"lynet/internal/proto"
)

// TestForwardRelayDirectRelayOverridesDefault verifies the core regression:
// once an admin selects "direct only" for a node, the server must stop relaying
// its traffic even while the global default-server-relay switch is ON. Before
// the fix, "clear relay" deleted the map entry and fell through to the default
// branch, so traffic kept flowing through the server.
func TestForwardRelayDirectRelayOverridesDefault(t *testing.T) {
	targetConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer targetConn.Close()
	targetAddr := targetConn.LocalAddr().(*net.UDPAddr)
	srvConn, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer srvConn.Close()

	originID := hex.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	targetID := hex.EncodeToString([]byte{8, 7, 6, 5, 4, 3, 2, 1})
	now := time.Now().Unix()
	newS := func(relayTarget, relayOrigin string) *server {
		rels := map[string]string{}
		if relayTarget != "" {
			rels[targetID] = relayTarget
		}
		if relayOrigin != "" {
			rels[originID] = relayOrigin
		}
		return &server{st: &state{
			Nodes: map[string]*nodeState{
				originID: {ID: originID, Token: "right", LastSeen: now},
				targetID: {ID: targetID, LastSeen: now,
					Observed: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(targetAddr.Port)).String()},
			},
			Relays:             rels,
			DefaultServerRelay: true, // global fallback ON
		}}
	}

	// Direct on target blocks even with the default switch on.
	newS(proto.DirectRelayIDHex, "").forwardRelay(srvConn, buildTestRelayUp("right"), false)
	targetConn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	if _, err := targetConn.Read(make([]byte, 1024)); err == nil {
		t.Fatal("frame forwarded while target selected direct-only")
	}

	// Direct on origin blocks as well (reverse route must also be revoked).
	newS("", proto.DirectRelayIDHex).forwardRelay(srvConn, buildTestRelayUp("right"), false)
	targetConn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	if _, err := targetConn.Read(make([]byte, 1024)); err == nil {
		t.Fatal("frame forwarded while origin selected direct-only")
	}

	// With no explicit setting the default switch still forwards (control case).
	newS("", "").forwardRelay(srvConn, buildTestRelayUp("right"), false)
	targetConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := targetConn.Read(make([]byte, 1024)); err != nil {
		t.Fatalf("default fallback should forward: %v", err)
	}
}

// TestRelayActionsBumpEpoch verifies every relay edit advances the generation.
func TestRelayActionsBumpEpoch(t *testing.T) {
	s := newTestServer()
	addRelayTestNode(s, "a", "Alpha", "10.88.0.2", true)
	addRelayTestNode(s, "b", "Bravo", "10.88.0.3", true)

	if err := s.applyActionLocked("setrelay", "a", "b"); err != nil {
		t.Fatal(err)
	}
	if s.st.RelayEpoch != 1 {
		t.Fatalf("setrelay epoch=%d, want 1", s.st.RelayEpoch)
	}
	// Selecting direct only is a real state, not a delete.
	if err := s.applyActionLocked("setrelay", "a", proto.DirectRelayIDHex); err != nil {
		t.Fatal(err)
	}
	if got := s.st.Relays["a"]; got != proto.DirectRelayIDHex {
		t.Fatalf("relay=%q, want direct sentinel", got)
	}
	if s.st.RelayEpoch != 2 {
		t.Fatalf("direct epoch=%d, want 2", s.st.RelayEpoch)
	}
	// Follow default removes the override and bumps again.
	if err := s.applyActionLocked("clearrelay", "a", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.st.Relays["a"]; ok {
		t.Fatal("follow-default must remove the override")
	}
	if s.st.RelayEpoch != 3 {
		t.Fatalf("clearrelay epoch=%d, want 3", s.st.RelayEpoch)
	}
	// Toggling the global switch also advances the generation.
	if err := s.applyActionLocked("setdefaultrelay", "", "1"); err != nil {
		t.Fatal(err)
	}
	if s.st.RelayEpoch != 4 {
		t.Fatalf("setdefaultrelay epoch=%d, want 4", s.st.RelayEpoch)
	}
}

// TestRelayMapDeliversDirectSentinel ensures the explicit-direct instruction
// reaches clients instead of being filtered out as an unknown node.
func TestRelayMapDeliversDirectSentinel(t *testing.T) {
	s := newTestServer()
	addRelayTestNode(s, "a", "Alpha", "10.88.0.2", true)
	s.st.Relays = map[string]string{"a": proto.DirectRelayIDHex}
	got := s.relayMapLocked()
	if got["a"] != proto.DirectRelayIDHex {
		t.Fatalf("relayMapLocked=%v, want direct sentinel delivered", got)
	}
}
