package main

import (
	"testing"
	"time"

	"lynet/internal/proto"
)

// freshNow 返回"刚刚测量"的时间戳，测试里的 RTT 都视为新鲜。
func freshNow() int64 { return time.Now().UnixNano() }

// 相互中继：为开启该模式的节点挑选"与目标延迟最小、可直连、愿意当中继"的第三方。
// 注意：v2.0.13 起选路要求目标与中转"双向"都有新鲜 RTT，因此测试里目标 B
// 也要上报到各候选的 RTT，模拟真实双向打洞成功。
func TestComputeMutualRelaysGlobal(t *testing.T) {
	now := time.Now().Unix()
	ts := freshNow()
	s := &server{st: &state{
		MutualRelay: true,
		Nodes: map[string]*nodeState{
			"B":  {ID: "B", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"R1": 80, "R2": 25, "R3": 50}}, // target
			"A":  {ID: "A", LastSeen: now},                                                                   // 另一个在线节点，让候选成为可达枢纽
			"R1": {ID: "R1", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 80, "A": 10}},
			"R2": {ID: "R2", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 25, "A": 10}},
			"R3": {ID: "R3", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 50, "A": 10}, NoRelay: true},
		},
	}}
	out := s.computeMutualRelaysLocked()
	if out["B"] != "R2" {
		t.Fatalf("应选延迟最小的 R2, got %q (out=%v)", out["B"], out)
	}
}

// NoRelay 节点不得被选作中继；有手动中继的节点不应生成相互中继路由。
func TestComputeMutualRelaysRespectsNoRelayAndManual(t *testing.T) {
	now := time.Now().Unix()
	ts := freshNow()
	s := &server{st: &state{
		MutualRelay: true,
		Relays:      map[string]string{"B": "R3"}, // 手动指定
		Nodes: map[string]*nodeState{
			"B":  {ID: "B", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"R1": 10, "R2": 30}},
			"R1": {ID: "R1", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 10, "C": 10}, NoRelay: true},
			"R2": {ID: "R2", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 30, "C": 10}},
			"C":  {ID: "C", LastSeen: now},
		},
	}}
	out := s.computeMutualRelaysLocked()
	if _, ok := out["B"]; ok {
		t.Fatalf("有手动中继的 B 不应生成相互中继路由, got %v", out)
	}
	delete(s.st.Relays, "B")
	out = s.computeMutualRelaysLocked()
	if out["B"] != "R2" {
		t.Fatalf("NoRelay 的 R1 应被跳过，选 R2, got %q", out["B"])
	}
}

// tri-state：全局开关打开时，未设置的节点默认参与（胶囊点亮）；显式
// 关闭的节点(MutualRelayOff)不参与；全局关闭时仅显式开启的节点参与。
func TestEffectiveMutualRelayTriState(t *testing.T) {
	unset := &nodeState{}
	optIn := &nodeState{MutualRelay: true}
	optOut := &nodeState{MutualRelayOff: true}

	if !effectiveMutualRelay(true, unset) {
		t.Fatal("全局开+未设置应参与（默认点亮）")
	}
	if effectiveMutualRelay(true, optOut) {
		t.Fatal("全局开+显式关闭不应参与")
	}
	if effectiveMutualRelay(false, unset) {
		t.Fatal("全局关+未设置不应参与")
	}
	if !effectiveMutualRelay(false, optIn) {
		t.Fatal("全局关+显式开启应参与")
	}
}

// 全局开时，显式关闭的节点不被撮合，其余节点（含未设置的）都被撮合。
func TestComputeMutualRelaysGlobalWithOptOut(t *testing.T) {
	now := time.Now().Unix()
	ts := freshNow()
	s := &server{st: &state{
		MutualRelay: true,
		Nodes: map[string]*nodeState{
			"B":  {ID: "B", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"R1": 20}},
			"C":  {ID: "C", LastSeen: now, MutualRelayOff: true}, // 显式关闭
			"R1": {ID: "R1", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 20, "C": 10}},
		},
	}}
	out := s.computeMutualRelaysLocked()
	if out["B"] != "R1" {
		t.Fatalf("全局开时未设置的 B 应被撮合, got %v", out)
	}
	if _, ok := out["C"]; ok {
		t.Fatalf("显式关闭的 C 不应被撮合, got %v", out)
	}
}

// 手动中继是"该节点自己走哪条路"的指令，不代表它不能给别人当路由：
// 只要该节点没点"不当中继"(NoRelay)，仍可被撮合为别人的中转。
func TestManualRelayNodeCanStillRelayOthers(t *testing.T) {
	now := time.Now().Unix()
	ts := freshNow()
	s := &server{st: &state{
		MutualRelay: true,
		Relays:      map[string]string{"DELL": proto.ServerRelayIDHex}, // DELL 自己手动选服务器中继
		Nodes: map[string]*nodeState{
			"DELL": {ID: "DELL", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 15, "C": 10}}, // DELL 到 B 有直连 RTT
			"B":    {ID: "B", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"DELL": 15}},
			"C":    {ID: "C", LastSeen: now},
		},
	}}
	out := s.computeMutualRelaysLocked()
	if out["B"] != "DELL" {
		t.Fatalf("手动中继的 DELL 未点不当中继，仍应作为 B 的中转, got %v", out)
	}
	if _, ok := out["DELL"]; ok {
		t.Fatalf("DELL 自己有手动中继，不应再生成相互中继路由, got %v", out)
	}
}

// 设备级相互中继：全局关闭时，仅开启了 per-node 开关的目标被撮合。
func TestComputeMutualRelaysPerNode(t *testing.T) {
	now := time.Now().Unix()
	ts := freshNow()
	s := &server{st: &state{
		MutualRelay: false,
		Nodes: map[string]*nodeState{
			"B":  {ID: "B", LastSeen: now, MutualRelay: true, RttsAt: ts, Rtts: map[string]int64{"R1": 40}},
			"C":  {ID: "C", LastSeen: now},
			"R1": {ID: "R1", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 40, "C": 40}},
		},
	}}
	out := s.computeMutualRelaysLocked()
	if out["B"] != "R1" {
		t.Fatalf("设备级开启的 B 应被撮合, got %v", out)
	}
	if _, ok := out["C"]; ok {
		t.Fatalf("未开启相互中继的 C 不应被撮合, got %v", out)
	}
}

// 无有效延迟报告时不撮合，避免把流量引向不可达的中继。
func TestComputeMutualRelaysNoRtt(t *testing.T) {
	now := time.Now().Unix()
	s := &server{st: &state{
		MutualRelay: true,
		Nodes: map[string]*nodeState{
			"B":  {ID: "B", LastSeen: now},
			"R1": {ID: "R1", LastSeen: now}, // 无 RTT
		},
	}}
	out := s.computeMutualRelaysLocked()
	if len(out) != 0 {
		t.Fatalf("无有效 RTT 时不应产生中继, got %v", out)
	}
}

func testMutualRelayServer(target string, candidates map[string]int64) *server {
	now := time.Now().Unix()
	ts := freshNow()
	// "A" 是额外的在线邻居，让每个候选满足"至少两个可达邻居"的枢纽门槛。
	nodes := map[string]*nodeState{
		target: {ID: target, LastSeen: now, RttsAt: ts, Rtts: map[string]int64{}},
		"A":    {ID: "A", LastSeen: now},
	}
	for id, rtt := range candidates {
		nodes[id] = &nodeState{ID: id, LastSeen: now, RttsAt: ts, Rtts: map[string]int64{target: rtt, "A": 10}}
		nodes[target].Rtts[id] = rtt // 双向：目标也要确认到候选可达
	}
	return &server{st: &state{MutualRelay: true, Nodes: nodes}}
}

// 相同 RTT 必须按 relay ID 固定打平，不能因 Go map 遍历顺序随机翻转。
func TestMutualRelayDeterministicTieBreak(t *testing.T) {
	s := testMutualRelayServer("B", map[string]int64{"R2": 10, "R1": 10})
	for i := 0; i < 20; i++ {
		if got := s.computeMutualRelaysLocked()["B"]; got != "R1" {
			t.Fatalf("第 %d 次选路 = %q，相同 RTT 应固定选 R1", i, got)
		}
	}
}

// 1ms 抖动不足以换路；达到绝对+相对双阈值且保持时间已过才切换。
func TestMutualRelayHysteresis(t *testing.T) {
	s := testMutualRelayServer("B", map[string]int64{"R1": 25, "R2": 30})
	if got := s.computeMutualRelaysLocked()["B"]; got != "R1" {
		t.Fatalf("初始应选 R1, got %q", got)
	}
	// 同时更新双向 RTT。
	s.st.Nodes["R2"].Rtts["B"] = 24
	s.st.Nodes["B"].Rtts["R2"] = 24 // 只快 1ms
	s.autoRelayPrev["B"] = autoRelayPick{via: "R1", at: time.Now().Add(-time.Hour)}
	if got := s.computeMutualRelaysLocked()["B"]; got != "R1" {
		t.Fatalf("1ms 差异不应换路, got %q", got)
	}
	s.st.Nodes["R2"].Rtts["B"] = 20
	s.st.Nodes["B"].Rtts["R2"] = 20 // 快 5ms = 20%
	if got := s.computeMutualRelaysLocked()["B"]; got != "R2" {
		t.Fatalf("达到双阈值且保持时间已过应换到 R2, got %q", got)
	}
}

// 明显更优也要等保持时间；同一中继持续获胜不能刷新保持计时器。
func TestMutualRelayHoldTime(t *testing.T) {
	s := testMutualRelayServer("B", map[string]int64{"R1": 80})
	if got := s.computeMutualRelaysLocked()["B"]; got != "R1" {
		t.Fatalf("初始应选 R1, got %q", got)
	}
	ts := freshNow()
	s.st.Nodes["R2"] = &nodeState{ID: "R2", LastSeen: time.Now().Unix(), RttsAt: ts, Rtts: map[string]int64{"B": 20, "A": 10}}
	s.st.Nodes["B"].Rtts["R2"] = 20
	if got := s.computeMutualRelaysLocked()["B"]; got != "R1" {
		t.Fatalf("保持时间内不应换路, got %q", got)
	}
	firstAt := s.autoRelayPrev["B"].at
	// 同一中继再次获胜时不能刷新时间戳，否则保持计时器永远到不了期。
	delete(s.st.Nodes, "R2")
	delete(s.st.Nodes["B"].Rtts, "R2")
	_ = s.computeMutualRelaysLocked()
	if got := s.autoRelayPrev["B"].at; !got.Equal(firstAt) {
		t.Fatalf("同一获胜者刷新了时间戳: %v != %v", got, firstAt)
	}
	s.st.Nodes["R2"] = &nodeState{ID: "R2", LastSeen: time.Now().Unix(), RttsAt: ts, Rtts: map[string]int64{"B": 20, "A": 10}}
	s.st.Nodes["B"].Rtts["R2"] = 20
	s.autoRelayPrev["B"] = autoRelayPick{via: "R1", at: time.Now().Add(-mutualRelayHoldTime - time.Second)}
	if got := s.computeMutualRelaysLocked()["B"]; got != "R2" {
		t.Fatalf("保持时间过后应换到更快的 R2, got %q", got)
	}
}

// 当前中继不再可用时立即切换，不受保持时间限制。
func TestMutualRelaySwitchesWhenPrevInvalid(t *testing.T) {
	s := testMutualRelayServer("B", map[string]int64{"R1": 10, "R2": 30})
	if got := s.computeMutualRelaysLocked()["B"]; got != "R1" {
		t.Fatalf("初始应选 R1, got %q", got)
	}
	s.st.Nodes["R1"].NoRelay = true
	if got := s.computeMutualRelaysLocked()["B"]; got != "R2" {
		t.Fatalf("原中继不可用时立即切到 R2, got %q", got)
	}
}

// 孤岛节点不得被选作中转：候选只和目标 B 直连、没有任何其它可达邻居时，
// 其他请求方根本连不上这个中转，下发的路由是死路。必须排除。
func TestMutualRelaySkipsIsolatedHop(t *testing.T) {
	now := time.Now().Unix()
	ts := freshNow()
	s := &server{st: &state{
		MutualRelay: true,
		Nodes: map[string]*nodeState{
			"B":   {ID: "B", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"ISO": 10, "HUB": 40}},
			"ISO": {ID: "ISO", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 10}},          // 只有 B 一个邻居
			"HUB": {ID: "HUB", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 40, "A": 10}}, // 枢纽
			"A":   {ID: "A", LastSeen: now},
		},
	}}
	out := s.computeMutualRelaysLocked()
	if out["B"] != "HUB" {
		t.Fatalf("孤岛 ISO 应被排除，应选枢纽 HUB, got %q (out=%v)", out["B"], out)
	}
}

// 管理员改中继配置后清空历史，下一次心跳立刻按新拓扑选路。
func TestMutualRelayEpochReset(t *testing.T) {
	s := testMutualRelayServer("B", map[string]int64{"R1": 10, "R2": 30})
	if got := s.computeMutualRelaysLocked()["B"]; got != "R1" {
		t.Fatalf("初始应选 R1, got %q", got)
	}
	s.bumpRelayEpochLocked()
	if s.autoRelayPrev != nil {
		t.Fatalf("epoch 递增后应清空迟滞历史, got %v", s.autoRelayPrev)
	}
	s.st.Nodes["R2"].Rtts["B"] = 9
	s.st.Nodes["B"].Rtts["R2"] = 9
	if got := s.computeMutualRelaysLocked()["B"]; got != "R2" {
		t.Fatalf("清历史后应立刻选最优 R2, got %q", got)
	}
}

// 根治回归：单向 RTT（对称 NAT 半通）不得被选作相互中继。
// 目标 B 从没收到过中转 HALF 的包（B.Rtts 无 HALF），尽管 HALF 上报了到 B 的
// RTT，这条末跳实际是断的，绝不能下发路由。
func TestMutualRelayRejectsOneWayRtt(t *testing.T) {
	now := time.Now().Unix()
	ts := freshNow()
	s := &server{st: &state{
		MutualRelay: true,
		Nodes: map[string]*nodeState{
			"B":    {ID: "B", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"GOOD": 30}},         // 只确认到 GOOD
			"HALF": {ID: "HALF", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 5, "A": 10}}, // 单向宣称很快
			"GOOD": {ID: "GOOD", LastSeen: now, RttsAt: ts, Rtts: map[string]int64{"B": 30, "A": 10}},
			"A":    {ID: "A", LastSeen: now},
		},
	}}
	out := s.computeMutualRelaysLocked()
	if out["B"] != "GOOD" {
		t.Fatalf("单向 HALF(5ms) 应被排除，选双向的 GOOD(30ms), got %q (out=%v)", out["B"], out)
	}
}

// 根治回归：陈旧的 RTT 批次（超过 mutualRelayRttMaxAge）不得参与选路。
func TestMutualRelayRejectsStaleRtt(t *testing.T) {
	now := time.Now().Unix()
	stale := time.Now().Add(-mutualRelayRttMaxAge - time.Second).UnixNano()
	s := &server{st: &state{
		MutualRelay: true,
		Nodes: map[string]*nodeState{
			"B":  {ID: "B", LastSeen: now, RttsAt: stale, Rtts: map[string]int64{"R1": 10}},
			"R1": {ID: "R1", LastSeen: now, RttsAt: stale, Rtts: map[string]int64{"B": 10, "A": 10}},
			"A":  {ID: "A", LastSeen: now},
		},
	}}
	out := s.computeMutualRelaysLocked()
	if len(out) != 0 {
		t.Fatalf("陈旧 RTT 不应产生中继路由, got %v", out)
	}
}
