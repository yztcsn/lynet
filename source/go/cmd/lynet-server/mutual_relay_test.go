package main

import (
	"testing"
	"time"
)

// 相互中继：为开启该模式的节点挑选"与目标延迟最小、可直连、愿意当中继"的第三方。
func TestComputeMutualRelaysGlobal(t *testing.T) {
	now := time.Now().Unix()
	s := &server{st: &state{
		MutualRelay: true,
		Nodes: map[string]*nodeState{
			"B":  {ID: "B", LastSeen: now}, // target
			"R1": {ID: "R1", LastSeen: now, Rtts: map[string]int64{"B": 80}},
			"R2": {ID: "R2", LastSeen: now, Rtts: map[string]int64{"B": 25}},
			"R3": {ID: "R3", LastSeen: now, Rtts: map[string]int64{"B": 50}, NoRelay: true},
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
	s := &server{st: &state{
		MutualRelay: true,
		Relays:      map[string]string{"B": "R3"}, // 手动指定
		Nodes: map[string]*nodeState{
			"B":  {ID: "B", LastSeen: now},
			"R1": {ID: "R1", LastSeen: now, Rtts: map[string]int64{"B": 10}, NoRelay: true},
			"R2": {ID: "R2", LastSeen: now, Rtts: map[string]int64{"B": 30}},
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

// 设备级相互中继：全局关闭时，仅开启了 per-node 开关的目标被撮合。
func TestComputeMutualRelaysPerNode(t *testing.T) {
	now := time.Now().Unix()
	s := &server{st: &state{
		MutualRelay: false,
		Nodes: map[string]*nodeState{
			"B":  {ID: "B", LastSeen: now, MutualRelay: true},
			"C":  {ID: "C", LastSeen: now},
			"R1": {ID: "R1", LastSeen: now, Rtts: map[string]int64{"B": 40, "C": 40}},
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
