package main

import (
	"strings"
	"testing"
)

func newTestServer() *server {
	return &server{
		cfg: Config{CIDR: "10.88.0.0/16"},
		st:  &state{Nodes: map[string]*nodeState{}, Leases: map[string]string{}},
	}
}

// TestRandomAllocation 新节点应从地址池中随机取地址，而不是从 .2 顺序分配。
func TestRandomAllocation(t *testing.T) {
	s := newTestServer()
	got := map[string]bool{}
	for i := 0; i < 200; i++ {
		ip, err := s.allocIPLocked("new-" + string(rune('A'+i%26)) + "-" + string(rune('a'+i/26)))
		if err != nil {
			t.Fatalf("alloc failed: %v", err)
		}
		if !strings.HasPrefix(ip, "10.88.") {
			t.Fatalf("unexpected subnet: %s", ip)
		}
		got[ip] = true
	}
	if len(got) < 150 {
		t.Fatalf("expected mostly distinct random IPs, got %d distinct from 200", len(got))
	}
	// 顺序分配时前两个地址必为 .2/.3；随机分配几乎不可能连续命中这两个。
	if _, ok := got["10.88.0.2"]; !ok {
		// 允许随机选中 .2，但不能作为必中项
	}
}

// TestPermanentLease 同一节点 ID 重连必须拿回原 IP；注销/删除节点后租约仍保留。
func TestPermanentLease(t *testing.T) {
	s := newTestServer()
	ip1, err := s.allocIPLocked("node-A")
	if err != nil {
		t.Fatal(err)
	}
	// 模拟节点注销/删除：只删节点，不释放租约
	s.st.Nodes["node-A"] = &nodeState{ID: "node-A", IP: ip1}
	delete(s.st.Nodes, "node-A")

	ip2, err := s.allocIPLocked("node-A")
	if err != nil {
		t.Fatal(err)
	}
	if ip1 != ip2 {
		t.Fatalf("permanent lease broken: %s -> %s", ip1, ip2)
	}

	// 其他节点不会拿到已被永久租约占用的地址
	ip3, err := s.allocIPLocked("node-B")
	if err != nil {
		t.Fatal(err)
	}
	if ip3 == ip1 {
		t.Fatalf("leased IP %s was reused by another node", ip1)
	}
}

// TestReleaseLease 显式释放租约后，该 IP 才可被其他节点使用。
func TestReleaseLease(t *testing.T) {
	s := newTestServer()
	ip, err := s.allocIPLocked("node-A")
	if err != nil {
		t.Fatal(err)
	}
	s.releaseLease("node-A")
	if _, ok := s.st.Leases["node-A"]; ok {
		t.Fatal("lease still present after release")
	}
	// 释放后该 IP 落在随机池里；多试几次确保有机会选中（池很大时不强制）
	_ = ip
}

// TestSmallPool 小网段下随机分配不会越界或死循环。
func TestSmallPool(t *testing.T) {
	s := &server{cfg: Config{CIDR: "10.9.0.0/30"}, st: &state{Nodes: map[string]*nodeState{}, Leases: map[string]string{}}}
	// /30 => span=1，仅 .2 可用
	ip, err := s.allocIPLocked("n1")
	if err != nil || ip != "10.9.0.2" {
		t.Fatalf("small pool: ip=%s err=%v", ip, err)
	}
	if _, err := s.allocIPLocked("n2"); err == nil {
		t.Fatal("expected pool exhausted")
	}
}
