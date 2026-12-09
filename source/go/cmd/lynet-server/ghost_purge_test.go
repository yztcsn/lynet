package main

import (
	"io"
	"log"
	"testing"
	"time"
)

func newGhostTestServer(t *testing.T) *server {
	t.Helper()
	return &server{st: &state{
		Nodes:  map[string]*nodeState{},
		Leases: map[string]*leaseState{},
		Relays: map[string]string{},
	}, lg: log.New(io.Discard, "", 0)}
}

// 反复 init 残留：离线超过 5 分钟、与在线节点同名且同公网出口 -> 应判定为幽灵；
// 在线的真实同名节点（哪怕同名）与仅是离线的独立节点都不应被误判。
func TestDetectGhosts(t *testing.T) {
	now := time.Now().Unix()
	s := newGhostTestServer(t)
	s.st.Nodes = map[string]*nodeState{
		// 当前有效的 DELL（在线），出口 222.94.164.199:42716。
		"d6633cde55730ab5": {ID: "d6633cde55730ab5", Name: "DELL", IP: "10.88.0.53", Observed: "222.94.164.199:42716", LastSeen: now},
		// 幽灵：旧身份 DELL，离线 601s，同名 + 同出口。
		"76145e69c3b7a28c": {ID: "76145e69c3b7a28c", Name: "DELL", IP: "10.88.0.244", Observed: "222.94.164.199:45583", LastSeen: now - 601},
		// 两台真实在线的同名节点：永远不算幽灵。
		"3fde66181896899e": {ID: "3fde66181896899e", Name: "DESKTOP-B7QAR30", IP: "10.88.0.54", Observed: "222.94.164.199:43333", LastSeen: now},
		"c991c4e049e6ea76": {ID: "c991c4e049e6ea76", Name: "DESKTOP-B7QAR30", IP: "10.88.0.164", Observed: "222.94.164.199:46002", LastSeen: now},
		// 离线但未超时（刚断线 40s）：不算幽灵。
		"short_offline": {ID: "short_offline", Name: "DELL", IP: "10.88.0.55", Observed: "222.94.164.199:40000", LastSeen: now - 40},
		// 离线很久但既不同名也不同出口：不是同一台机器的旧身份，不清除。
		"unrelated": {ID: "unrelated", Name: "OtherBox", IP: "10.88.0.77", Observed: "1.2.3.4:7789", LastSeen: now - 3600},
		// 离线很久、同出口但无同名在线节点名的匹配场景（出口集合仍含 222.94.164.199）。
		"samehost_only": {ID: "samehost_only", Name: "Ghost2", IP: "10.88.0.78", Observed: "222.94.164.199:49999", LastSeen: now - 700},
	}

	ghosts := s.detectGhostsLocked()
	got := map[string]bool{}
	for _, g := range ghosts {
		got[g.ID] = true
	}
	want := map[string]bool{"76145e69c3b7a28c": true, "samehost_only": true}
	if len(got) != len(want) {
		t.Fatalf("ghosts=%v, want %v", got, want)
	}
	for id := range want {
		if !got[id] {
			t.Errorf("expected ghost %s not found", id)
		}
	}
	for _, id := range []string{"d6633cde55730ab5", "3fde66181896899e", "c991c4e049e6ea76", "short_offline", "unrelated"} {
		if got[id] {
			t.Errorf("node %s must NOT be a ghost", id)
		}
	}
}

// 清除后：幽灵节点/租约消失，Seq 递增，下发的 ID 列表包含被删节点。
func TestAdminPurgeGhostsAndPush(t *testing.T) {
	now := time.Now().Unix()
	s := newGhostTestServer(t)
	s.st.Nodes = map[string]*nodeState{
		"live":  {ID: "live", Name: "DELL", IP: "10.88.0.53", Observed: "222.94.164.199:42716", LastSeen: now},
		"ghost": {ID: "ghost", Name: "DELL", IP: "10.88.0.244", Observed: "222.94.164.199:45583", LastSeen: now - 601},
	}
	s.st.Leases = map[string]*leaseState{
		"live":  {IP: "10.88.0.53"},
		"ghost": {IP: "10.88.0.244"},
	}
	s.st.Relays = map[string]string{"ghost": "live"}

	removed, ids, err := s.adminPurgeGhostsLocked()
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 || len(ids) != 1 || ids[0] != "ghost" {
		t.Fatalf("removed=%d ids=%v", removed, ids)
	}
	if s.st.Nodes["ghost"] != nil || s.st.Leases["ghost"] != nil {
		t.Fatal("ghost node/lease must be deleted")
	}
	if s.st.Nodes["live"] == nil {
		t.Fatal("live node must be kept")
	}
	if s.st.GhostPurge == nil || s.st.GhostPurge.Seq != 1 {
		t.Fatalf("purge state not bumped: %+v", s.st.GhostPurge)
	}
	p := s.purgeForClient()
	if p == nil || p.Seq != 1 || len(p.IDs) != 1 || p.IDs[0] != "ghost" {
		t.Fatalf("purgeForClient=%+v", p)
	}

	// 连续两次清除（新幽灵）Seq 递增且 ID 累积。
	s.st.Nodes["ghost2"] = &nodeState{ID: "ghost2", Name: "DELL", IP: "10.88.0.245", Observed: "222.94.164.199:49999", LastSeen: now - 700}
	s.st.Leases["ghost2"] = &leaseState{IP: "10.88.0.245"}
	if _, _, err := s.adminPurgeGhostsLocked(); err != nil {
		t.Fatal(err)
	}
	p = s.purgeForClient()
	if p.Seq != 2 || len(p.IDs) != 2 {
		t.Fatalf("want seq=2 with 2 accumulated ids, got %+v", p)
	}
}
