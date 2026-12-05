package node

import (
	"encoding/base64"
	"net/netip"
	"testing"
	"time"

	"lynet/internal/model"
)

// A server-confirmed public endpoint (port not rewritten by NAT) must outrank
// every other candidate — including same-LAN (4) and private (2) addresses —
// so that the first PONG locks it in as the active direct path and the peer is
// immediately shown as directly connected without hole punching.
func TestPublicEndpointOutranksAllCandidates(t *testing.T) {
	n := newScoreNode("10.1.0.0/16")
	pub := netip.MustParseAddrPort("203.0.113.10:7789")
	p := &Peer{Name: "public-peer", publicEP: pub}
	now := time.Now()

	n.mu.Lock()
	defer n.mu.Unlock()

	if got := n.scoreForLocked(p, pub, now); got != 5 {
		t.Fatalf("public endpoint should score 5, got %d", got)
	}
	if got := n.scoreForLocked(p, netip.MustParseAddrPort("10.1.2.3:7789"), now); got != 4 {
		t.Fatalf("same-LAN should still score 4, got %d", got)
	}
	if got := n.scoreForLocked(p, netip.MustParseAddrPort("192.168.1.9:7789"), now); got != 2 {
		t.Fatalf("private should still score 2, got %d", got)
	}
	// A different public address is not the confirmed endpoint: normal score.
	if got := n.scoreForLocked(p, netip.MustParseAddrPort("203.0.113.99:7789"), now); got != 1 {
		t.Fatalf("other public address should score 1, got %d", got)
	}
}

// applySync must record the PublicEP field delivered by the server and add it
// as a candidate so the direct path can be established at once.
func TestApplySyncSetsPublicEP(t *testing.T) {
	n := newScoreNode()
	pubEP := "203.0.113.10:7789"
	id := "0011223344556677"
	list := []model.PeerInfo{{
		ID:        id,
		Name:      "pub",
		PubKey:    base64.StdEncoding.EncodeToString([]byte{1, 2, 3}),
		IP:        "10.88.0.5",
		Online:    true,
		PublicEP:  pubEP,
		Endpoints: []string{"192.168.1.50:7789", pubEP},
	}}
	n.applySync(list)

	var raw [8]byte
	copy(raw[:], []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77})
	n.mu.RLock()
	p := n.peers[raw]
	if p == nil {
		n.mu.RUnlock()
		t.Fatal("peer was not created")
	}
	got := p.publicEP
	cands := append([]netip.AddrPort(nil), p.candidates...)
	n.mu.RUnlock()

	if got.String() != pubEP {
		t.Fatalf("publicEP = %q, want %q", got, pubEP)
	}
	found := false
	for _, c := range cands {
		if c.String() == pubEP {
			found = true
		}
	}
	if !found {
		t.Fatalf("public endpoint not added as candidate: %v", cands)
	}
}
