package node

import (
	"encoding/hex"
	"io"
	"log"
	"net/netip"
	"testing"
	"time"

	"lynet/internal/model"
)

func purgedID(t *testing.T, s string) [8]byte {
	t.Helper()
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != 8 {
		t.Fatalf("bad id %q", s)
	}
	var id [8]byte
	copy(id[:], raw)
	return id
}

func TestApplyPurgeClearsCaches(t *testing.T) {
	self := purgedID(t, "0011223344556677")
	ghost := purgedID(t, "76145e69c3b7a28c")
	relay := purgedID(t, "aabbccddeeff0011")

	n := &Node{
		ID:       self,
		peers:    map[[8]byte]*Peer{},
		relayVia: map[[8]byte]relayRoute{},
		memPaths: map[string][]netip.AddrPort{},
		log:      log.New(io.Discard, "", 0),
	}
	n.peers[ghost] = &Peer{ID: ghost}
	n.peers[relay] = &Peer{ID: relay}
	n.relayVia[ghost] = relayRoute{via: relay, at: time.Now()}
	n.relayVia[relay] = relayRoute{via: self, at: time.Now()}
	n.memPaths[hex.EncodeToString(ghost[:])] = nil

	p := &model.PurgeInfo{Seq: 5, IDs: []string{hex.EncodeToString(ghost[:])}}
	n.applyPurge(p)
	if n.purgeSeq.Load() != 5 {
		t.Fatalf("purgeSeq=%d, want 5", n.purgeSeq.Load())
	}
	if _, ok := n.peers[ghost]; ok {
		t.Fatal("ghost peer must be removed")
	}
	if _, ok := n.peers[relay]; !ok {
		t.Fatal("unrelated peer must be kept")
	}
	if _, ok := n.relayVia[ghost]; ok {
		t.Fatal("ghost relayVia must be removed")
	}
	if _, ok := n.memPaths[hex.EncodeToString(ghost[:])]; ok {
		t.Fatal("ghost memorized path must be removed")
	}

	// 同一 Seq 重复下发：即使 ID 列表不同也不应再处理（幂等去重）。
	n.peers[relay] = &Peer{ID: relay}
	n.applyPurge(&model.PurgeInfo{Seq: 5, IDs: []string{hex.EncodeToString(relay[:])}})
	if _, ok := n.peers[relay]; !ok {
		t.Fatal("duplicate Seq must be ignored")
	}
	// 更大的 Seq 生效。
	n.applyPurge(&model.PurgeInfo{Seq: 6, IDs: []string{hex.EncodeToString(relay[:])}})
	if _, ok := n.peers[relay]; ok {
		t.Fatal("newer Seq must be applied")
	}
}

func TestApplyPurgeNoop(t *testing.T) {
	n := &Node{log: log.New(io.Discard, "", 0)}
	n.applyPurge(nil)
	n.applyPurge(&model.PurgeInfo{Seq: 0, IDs: []string{"0011223344556677"}})
	if n.purgeSeq.Load() != 0 {
		t.Fatalf("purgeSeq must stay 0, got %d", n.purgeSeq.Load())
	}
}
