package node

import (
	"encoding/hex"
	"sort"
	"testing"
	"time"
)

// TestUnconnectedIDs verifies that only online peers without a confirmed
// bidirectional path are reported, including one-sided false-direct peers.
func TestUnconnectedIDs(t *testing.T) {
	n := &Node{peers: map[[8]byte]*Peer{}}
	var idA, idB, idC, idD [8]byte
	idA[0], idB[0], idC[0], idD[0] = 1, 2, 3, 4
	n.peers[idA] = &Peer{online: true, hasActive: false}
	n.peers[idB] = &Peer{online: true, hasActive: true}
	n.peers[idB].confirmedRx.Store(time.Now().UnixNano())
	n.peers[idC] = &Peer{online: false, hasActive: false}
	n.peers[idD] = &Peer{online: true, hasActive: true}
	n.peers[idD].confirmedRx.Store(time.Now().Add(-confirmedRxTTL - time.Second).UnixNano())

	got := n.unconnectedIDs()
	if len(got) != 2 {
		t.Fatalf("unconnectedIDs=%v, want exactly 2", got)
	}
	sort.Strings(got)
	want := []string{hex.EncodeToString(idA[:]), hex.EncodeToString(idD[:])}
	sort.Strings(want)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("unconnectedIDs=%v, want %v", got, want)
		}
	}
}
