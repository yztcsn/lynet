package main

import (
	"testing"
	"time"

	"lynet/internal/model"
)

// TestPunchHintsLockedBidirectional 验证服务端为"互相想连"的两个节点
// 计算出的 hint 指向彼此，并带上最新观测地址。
func TestPunchHintsLockedBidirectional(t *testing.T) {
	now := time.Now().Unix()
	s := &server{
		st:        &state{Nodes: map[string]*nodeState{}},
		wantPunch: map[string]map[string]int64{},
	}
	const a, b, c = "nodeA", "nodeB", "nodeC"
	s.st.Nodes[a] = &nodeState{ID: a, LastSeen: now, Observed: "1.1.1.1:1000", ObservedAt: now}
	s.st.Nodes[b] = &nodeState{ID: b, LastSeen: now, Observed: "2.2.2.2:2000", ObservedAt: now}
	s.st.Nodes[c] = &nodeState{ID: c, LastSeen: now, Observed: "3.3.3.3:3000", ObservedAt: now}

	// A 想连 B（单向）：A 和 B 都应收到指向对方的 hint。
	s.wantPunch[a] = map[string]int64{b: now}
	hintsA := s.punchHintsLocked(a, 12345)
	hintsB := s.punchHintsLocked(b, 12345)
	assertHint(t, hintsA, b, "2.2.2.2:2000", 12345)
	assertHint(t, hintsB, a, "1.1.1.1:1000", 12345)
	if len(s.punchHintsLocked(c, 12345)) != 0 {
		t.Fatal("unrelated node C must receive no hint")
	}

	// 过期观测地址不应作为 hint 端点。
	s.st.Nodes[b].ObservedAt = now - 200
	if len(s.punchHintsLocked(a, 12345)) != 0 {
		t.Fatal("stale observed endpoint must be skipped")
	}
}

// TestPunchHintsIncludePeerReflexiveEndpoints verifies that an endpoint observed
// by the requesting node is returned as a fresh punch candidate.
func TestPunchHintsIncludePeerReflexiveEndpoints(t *testing.T) {
	now := time.Now().Unix()
	s := &server{
		st:        &state{Nodes: map[string]*nodeState{}},
		wantPunch: map[string]map[string]int64{},
		prflx:     map[string]map[string]map[string]int64{},
	}
	const a, b = "nodeA", "nodeB"
	s.st.Nodes[a] = &nodeState{ID: a, LastSeen: now, Observed: "1.1.1.1:1000", ObservedAt: now}
	s.st.Nodes[b] = &nodeState{ID: b, LastSeen: now, Observed: "2.2.2.2:2000", ObservedAt: now}
	s.wantPunch[b] = map[string]int64{a: now}

	s.recordPrflxLocked(b, []string{"nodeA=9.9.9.9:9001"}, now)
	hints := s.punchHintsLocked(b, 12345)
	assertHint(t, hints, a, "9.9.9.9:9001", 12345)
	assertHint(t, hints, a, "1.1.1.1:1000", 12345)
	if got := s.prflxForLocked(b, a, now); len(got) != 1 || got[0] != "9.9.9.9:9001" {
		t.Fatalf("prflx endpoints=%v, want [9.9.9.9:9001]", got)
	}
	s.prunePrflxLocked(now + prflxTTL + 1)
	if got := s.prflxForLocked(b, a, now+prflxTTL+1); len(got) != 0 {
		t.Fatalf("stale prflx endpoints must be removed, got %v", got)
	}
}

func assertHint(t *testing.T, hints []model.PunchHint, target, endpoint string, at int64) {
	t.Helper()
	for _, h := range hints {
		if h.TargetID == target {
			if h.At != at {
				t.Fatalf("hint %s at=%d, want %d", target, h.At, at)
			}
			for _, e := range h.Endpoints {
				if e == endpoint {
					return
				}
			}
			t.Fatalf("hint %s endpoints=%v, want %s", target, h.Endpoints, endpoint)
		}
	}
	t.Fatalf("no hint for target %s (hints=%v)", target, hints)
}

// TestPunchHintsAnchorV200 验证 v2.0.0 的公网锚点自动撮合：
// NeedP2P 节点无需客户端上报 Unconnected，服务端也会给同网段节点下发打向它的 hint。
func TestPunchHintsAnchorV200(t *testing.T) {
	now := time.Now().Unix()
	s := &server{
		st:        &state{Nodes: map[string]*nodeState{}},
		wantPunch: map[string]map[string]int64{},
	}
	const anchor, inner = "anchor", "inner"
	// anchor 既是 NeedP2P 又是真公网节点（观测端口 == 监听端口）。
	s.st.Nodes[anchor] = &nodeState{ID: anchor, LastSeen: now, Observed: "8.8.8.8:7789", UDPPort: 7789, ObservedAt: now, NeedP2P: true}
	s.st.Nodes[inner] = &nodeState{ID: inner, LastSeen: now, Observed: "9.9.9.9:7789", UDPPort: 7789, ObservedAt: now}

	// 无需任何 wantPunch：inner 应自动收到打向 anchor 的 hint。
	hintsInner := s.punchHintsLocked(inner, 54321)
	assertHint(t, hintsInner, anchor, "8.8.8.8:7789", 54321)

	// anchor 也自动收到打向 inner 的 hint。
	hintsAnchor := s.punchHintsLocked(anchor, 54321)
	assertHint(t, hintsAnchor, inner, "9.9.9.9:7789", 54321)
}
