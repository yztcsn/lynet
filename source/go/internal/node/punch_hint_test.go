package node

import (
	"encoding/hex"
	"testing"
)

// TestUnconnectedIDs 验证只上报"在线但未直连"的对端，已直连和离线的都不上报。
func TestUnconnectedIDs(t *testing.T) {
	n := &Node{peers: map[[8]byte]*Peer{}}
	var idA, idB, idC [8]byte
	idA[0], idB[0], idC[0] = 1, 2, 3
	n.peers[idA] = &Peer{online: true, hasActive: false}  // 未直连 -> 应上报
	n.peers[idB] = &Peer{online: true, hasActive: true}   // 已直连 -> 不上报
	n.peers[idC] = &Peer{online: false, hasActive: false} // 离线 -> 不上报

	got := n.unconnectedIDs()
	if len(got) != 1 {
		t.Fatalf("unconnectedIDs=%v, want exactly 1", got)
	}
	want := hex.EncodeToString(idA[:])
	if got[0] != want {
		t.Fatalf("unconnectedID=%s, want %s", got[0], want)
	}
}
