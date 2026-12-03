package main

import (
	"io"
	"log"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

func newTestServer() *server {
	return &server{
		cfg: Config{CIDR: "10.88.0.0/16", LeaseTTLHours: 168},
		st:  &state{Nodes: map[string]*nodeState{}, Leases: map[string]*leaseState{}},
		lg:  log.New(io.Discard, "", 0),
	}
}

// TestRandomAllocation 段内地址必须随机取，而不是按 .1/.2/.3 顺序增长。
func TestRandomAllocation(t *testing.T) {
	s := newTestServer()
	got := map[string]bool{}
	for i := 0; i < 200; i++ {
		ip, err := s.allocIPLocked("new-"+string(rune('A'+i%26))+"-"+string(rune('a'+i/26)), "")
		if err != nil {
			t.Fatalf("alloc failed: %v", err)
		}
		if !strings.HasPrefix(ip, "10.88.") {
			t.Fatalf("unexpected subnet: %s", ip)
		}
		got[ip] = true
	}
	if len(got) != 200 {
		t.Fatalf("expected 200 distinct IPs, got %d", len(got))
	}
	// 顺序分配时必然先出现 .1；随机分配下 200 个地址的头部不应是 .1/.2/.3。
	first := s.st.Leases["new-A-a"].IP
	if first == "10.88.0.1" || first == "10.88.0.2" || first == "10.88.0.3" {
		t.Fatalf("首个地址 %s 看起来是顺序分配", first)
	}
}

// TestAllocPacksBySlash24 按 /24 成段填充：先填满 10.88.0.x，再开 10.88.1.x。
func TestAllocPacksBySlash24(t *testing.T) {
	s := newTestServer()
	seen := map[string]bool{}
	for i := 0; i < 300; i++ {
		id := "node-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		ip, err := s.allocIPLocked(id, "n")
		if err != nil {
			t.Fatalf("alloc %d: %v", i, err)
		}
		if seen[ip] {
			t.Fatalf("地址重复分配: %s", ip)
		}
		seen[ip] = true
		a := netip.MustParseAddr(ip).As4()
		if a[3] == 0 || a[3] == 255 {
			t.Fatalf("分配到网络/广播地址: %s", ip)
		}
		if i < 254 {
			if a[2] != 0 {
				t.Fatalf("第 %d 个地址 %s 未落在 10.88.0.x", i+1, ip)
			}
		} else if a[2] != 1 {
			t.Fatalf("第 %d 个地址 %s 未进入 10.88.1.x", i+1, ip)
		}
	}
}

// TestLeaseReuseSameID 同一节点 ID 重连必须拿回原 IP，其它节点不会占用它。
func TestLeaseReuseSameID(t *testing.T) {
	s := newTestServer()
	ip1, err := s.allocIPLocked("node-A", "")
	if err != nil {
		t.Fatal(err)
	}
	ip2, err := s.allocIPLocked("node-A", "")
	if err != nil {
		t.Fatal(err)
	}
	if ip1 != ip2 {
		t.Fatalf("同一 ID 未复用地址: %s -> %s", ip1, ip2)
	}
	ip3, err := s.allocIPLocked("node-B", "")
	if err != nil {
		t.Fatal(err)
	}
	if ip3 == ip1 {
		t.Fatalf("已租出的地址 %s 被另一个节点拿到", ip1)
	}
}

// TestSweepReleasesOrphanLease 节点已不存在时，租约会被回收，地址回到池子。
func TestSweepReleasesOrphanLease(t *testing.T) {
	s := newTestServer()
	ip, err := s.allocIPLocked("gone", "Old")
	if err != nil {
		t.Fatal(err)
	}
	if n := s.sweepLeases(time.Now().Unix(), 168*3600); n != 1 {
		t.Fatalf("孤儿租约未被回收，removed=%d", n)
	}
	if _, ok := s.st.Leases["gone"]; ok {
		t.Fatalf("孤儿租约 %s 仍然存在", ip)
	}
}

// TestSweepReleasesExpiredNode 长期离线的节点连同租约一起被清理。
func TestSweepReleasesExpiredNode(t *testing.T) {
	s := newTestServer()
	ip, _ := s.allocIPLocked("idle", "Idle")
	now := time.Now().Unix()
	s.st.Nodes["idle"] = &nodeState{ID: "idle", Name: "Idle", IP: ip, LastSeen: now - 100*3600}
	// 未到期不回收
	if n := s.sweepLeases(now, 168*3600); n != 0 {
		t.Fatalf("未到期却被回收，removed=%d", n)
	}
	// 到期回收节点与租约
	s.st.Nodes["idle"].LastSeen = now - 169*3600
	if n := s.sweepLeases(now, 168*3600); n != 1 {
		t.Fatalf("到期未回收，removed=%d", n)
	}
	if _, ok := s.st.Nodes["idle"]; ok {
		t.Fatal("到期节点未删除")
	}
	if _, ok := s.st.Leases["idle"]; ok {
		t.Fatal("到期租约未释放")
	}
}

// TestReleaseLease 显式释放租约后，地址回到池子。
func TestReleaseLease(t *testing.T) {
	s := newTestServer()
	if _, err := s.allocIPLocked("node-A", ""); err != nil {
		t.Fatal(err)
	}
	s.releaseLease("node-A")
	if _, ok := s.st.Leases["node-A"]; ok {
		t.Fatal("lease still present after release")
	}
}

// TestSmallPool 小网段下分配不会越界或死循环。/30 只有 .1/.2 两个可用地址。
func TestSmallPool(t *testing.T) {
	s := &server{cfg: Config{CIDR: "10.9.0.0/30"}, st: &state{Nodes: map[string]*nodeState{}, Leases: map[string]*leaseState{}}}
	got := map[string]bool{}
	for i := 0; i < 2; i++ {
		ip, err := s.allocIPLocked("n"+string(rune('1'+i)), "")
		if err != nil {
			t.Fatalf("small pool alloc %d: %v", i, err)
		}
		if ip != "10.9.0.1" && ip != "10.9.0.2" {
			t.Fatalf("越界分配: %s", ip)
		}
		got[ip] = true
	}
	if len(got) != 2 {
		t.Fatalf("/30 应恰好分配 .1 与 .2，实际 %v", got)
	}
	if _, err := s.allocIPLocked("n3", ""); err == nil {
		t.Fatal("expected pool exhausted")
	}
}

// TestLeaseListAndBatchRelease 租约列表包含孤儿租约，批量释放对已删除节点同样有效。
func TestLeaseListAndBatchRelease(t *testing.T) {
	s := newTestServer()
	ipA, _ := s.allocIPLocked("node-A", "Alpha")
	ipB, _ := s.allocIPLocked("node-B", "Beta")
	// node-A 仍在册，node-B 删除后成为孤儿租约
	s.st.Nodes["node-A"] = &nodeState{ID: "node-A", Name: "Alpha", IP: ipA, LastSeen: time.Now().Unix()}
	s.releaseLease("node-A") // A 租约保留在测试外单独构造
	s.st.Leases["node-A"] = &leaseState{IP: ipA, Name: "Alpha", CreatedAt: time.Now().Unix()}
	delete(s.st.Nodes, "node-B")

	list := s.adminLeases()
	leases, ok := list["leases"].([]adminLease)
	if !ok || len(leases) != 2 {
		t.Fatalf("lease list: %#v", list["leases"])
	}
	foundOrphan := false
	for _, l := range leases {
		if l.ID == "node-B" && !l.HasNode && l.IP == ipB {
			foundOrphan = true
		}
	}
	if !foundOrphan {
		t.Fatal("orphan lease for deleted node not listed")
	}

	n, err := s.adminReleaseLeases([]string{"node-A", "node-B"})
	if err != nil || n != 2 {
		t.Fatalf("batch release: n=%d err=%v", n, err)
	}
	if len(s.st.Leases) != 0 {
		t.Fatalf("leases remain after batch release: %#v", s.st.Leases)
	}
}

// TestLoadLegacyLeases 旧版 state.json 中 leases 为字符串映射，升级后应正确继承。
func TestLoadLegacyLeases(t *testing.T) {
	p := t.TempDir() + "/state.json"
	body := `{"nodes":{"aaaa":{"id":"aaaa","name":"Old","ip":"10.88.1.5","last_seen":1700000000}},"leases":{"aaaa":"10.88.1.5"}}`
	if err := writeTestFile(p, body); err != nil {
		t.Fatal(err)
	}
	s := newTestServer()
	s.cfg.StatePath = p
	s.load()
	lease := s.st.Leases["aaaa"]
	if lease == nil || lease.IP != "10.88.1.5" {
		t.Fatalf("legacy lease not loaded: %#v", s.st.Leases)
	}
	if lease.Name != "Old" {
		t.Fatalf("legacy lease name not inherited: %#v", lease)
	}
}

func writeTestFile(p, body string) error {
	return os.WriteFile(p, []byte(body), 0o600)
}
