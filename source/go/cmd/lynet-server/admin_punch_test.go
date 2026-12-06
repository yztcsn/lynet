package main

import (
	"io"
	"log"
	"testing"
	"time"
)

// TestAdminPunchPairsAndLogs 验证 Web 管理端「双向撮合」数据源：
// 待撮合节点对与一次 hint 下发日志都能正确返回。
func TestAdminPunchPairsAndLogs(t *testing.T) {
	now := time.Now().Unix()
	s := &server{
		st:          &state{Nodes: map[string]*nodeState{}},
		wantPunch:   map[string]map[string]int64{},
		punchLogged: map[string]int64{},
		lg:          log.New(io.Discard, "", 0),
	}
	const a, b = "nodeA", "nodeB"
	s.st.Nodes[a] = &nodeState{ID: a, Name: "alpha", IP: "10.88.0.2", LastSeen: now, Observed: "1.1.1.1:1000", ObservedAt: now}
	s.st.Nodes[b] = &nodeState{ID: b, Name: "beta", IP: "10.88.0.3", LastSeen: now, Observed: "2.2.2.2:2000", ObservedAt: now}
	s.wantPunch[a] = map[string]int64{b: now}

	if hints := s.punchHintsLocked(a, now+10); len(hints) != 1 {
		t.Fatalf("hints=%d, want 1", len(hints))
	}

	res := s.adminPunch()
	pairs, ok := res["pairs"].([]adminPunchPair)
	if !ok || len(pairs) != 1 {
		t.Fatalf("pairs=%v, want 1 pair", res["pairs"])
	}
	p := pairs[0]
	if p.FromID != a || p.ToID != b || !p.FromOnline || !p.ToOnline {
		t.Fatalf("unexpected pair: %+v", p)
	}
	if len(p.Endpoints) != 1 || p.Endpoints[0] != "2.2.2.2:2000" {
		t.Fatalf("endpoints=%v", p.Endpoints)
	}
	if p.LastHintAt != now+10 {
		t.Fatalf("last_hint_at=%d, want %d", p.LastHintAt, now+10)
	}

	logs, ok := res["logs"].([]punchLogEntry)
	if !ok || len(logs) != 1 {
		t.Fatalf("logs=%v, want 1 log", res["logs"])
	}
	if logs[0].SelfID != a || logs[0].TargetID != b {
		t.Fatalf("unexpected log: %+v", logs[0])
	}
	if logs[0].At != now+10 {
		t.Fatalf("log at=%d, want %d", logs[0].At, now+10)
	}
}

// TestCleanupPunchLogsLocked 验证定时清理逻辑：日志最多保留 3000 条，
// 并回收超过 TTL 的去重键。
func TestCleanupPunchLogsLocked(t *testing.T) {
	now := time.Now().Unix()
	s := &server{punchLogged: map[string]int64{
		"old":   now - punchDedupeTTL - 1,
		"fresh": now,
	}}
	for i := 0; i < maxPunchLog+50; i++ {
		s.punchLog = append(s.punchLog, punchLogEntry{At: now})
	}
	before, after := s.cleanupPunchLogsLocked(now)
	if before != maxPunchLog+50 || after != maxPunchLog {
		t.Fatalf("cleanup before=%d after=%d, want %d -> %d", before, after, maxPunchLog+50, maxPunchLog)
	}
	if len(s.punchLog) != maxPunchLog {
		t.Fatalf("len(punchLog)=%d, want %d", len(s.punchLog), maxPunchLog)
	}
	if _, ok := s.punchLogged["old"]; ok {
		t.Fatal("expired dedupe key must be removed")
	}
	if _, ok := s.punchLogged["fresh"]; !ok {
		t.Fatal("fresh dedupe key must be kept")
	}
}

// TestAdminNodesUnconnected 验证管理页节点列表携带客户端上报的未直连对端，
// 供中继选择弹窗隐藏无法直连的机器；过期记录不得返回。
func TestAdminNodesUnconnected(t *testing.T) {
	now := time.Now().Unix()
	s := &server{
		cfg:       Config{CIDR: "10.88.0.0/16"},
		st:        &state{Nodes: map[string]*nodeState{}},
		wantPunch: map[string]map[string]int64{},
		lg:        log.New(io.Discard, "", 0),
	}
	const a, b = "nodeA", "nodeB"
	s.st.Nodes[a] = &nodeState{ID: a, Name: "alpha", IP: "10.88.0.2", LastSeen: now}
	s.st.Nodes[b] = &nodeState{ID: b, Name: "beta", IP: "10.88.0.3", LastSeen: now}
	s.wantPunch[a] = map[string]int64{b: now, "stale": now - 60}

	list, ok := s.adminNodes()["nodes"].([]adminNode)
	if !ok || len(list) != 2 {
		t.Fatalf("nodes=%v", s.adminNodes()["nodes"])
	}
	for _, n := range list {
		if n.ID != a {
			continue
		}
		if len(n.Unconnected) != 1 || n.Unconnected[0] != b {
			t.Fatalf("unconnected=%v, want [nodeB]", n.Unconnected)
		}
		return
	}
	t.Fatal("nodeA not found")
}
