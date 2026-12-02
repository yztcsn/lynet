package node

import (
	"io"
	"log"
	"net/netip"
	"testing"
	"time"

	"lynet/internal/cfg"
)

func newScoreNode(lan ...string) *Node {
	return &Node{
		Cfg:     &cfg.Config{LanNetworks: lan},
		log:     log.New(io.Discard, "", 0),
		peers:   map[[8]byte]*Peer{},
		stop:    make(chan struct{}),
		lanNets: mustPrefixes(lan),
	}
}

func mustPrefixes(items []string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range items {
		out = append(out, netip.MustParsePrefix(s).Masked())
	}
	return out
}

func TestEndpointScoreBasics(t *testing.T) {
	n := newScoreNode("10.1.0.0/16")
	if got := n.endpointScore(netip.MustParseAddrPort("10.1.2.3:7789")); got != 4 {
		t.Fatalf("lan_networks 地址应为 4 分，得到 %d", got)
	}
	if got := n.endpointScore(netip.MustParseAddrPort("192.168.1.9:7789")); got != 2 {
		t.Fatalf("普通私网地址应为 2 分，得到 %d", got)
	}
	if got := n.endpointScore(netip.MustParseAddrPort("61.1.2.3:7789")); got != 1 {
		t.Fatalf("公网地址应为 1 分，得到 %d", got)
	}
}

// 私网候选连续 6 秒只有出包、没有回包时必须降级到 0 分，
// 让公网地址（1 分）接管；冷却结束后重新给机会。
func TestPrivateCandidateDemotedWithoutReply(t *testing.T) {
	n := newScoreNode()
	p := &Peer{Name: "peer"}
	priv := netip.MustParseAddrPort("192.168.1.23:7789")
	base := time.Now()

	n.mu.Lock()
	defer n.mu.Unlock()

	if got := n.scoreForLocked(p, priv, base); got != 2 {
		t.Fatalf("初始应为 2 分，得到 %d", got)
	}
	// 4 秒内持续探测：还没到阈值，不降级。
	for i := 0; i < 3; i++ {
		n.noteProbeLocked(p, priv, base.Add(time.Duration(i)*2*time.Second))
	}
	if got := n.scoreForLocked(p, priv, base.Add(4*time.Second)); got != 2 {
		t.Fatalf("未达 6 秒阈值不应降级，得到 %d", got)
	}
	// 第 6 秒触发降级。
	n.noteProbeLocked(p, priv, base.Add(privProbeTimeout))
	if got := n.scoreForLocked(p, priv, base.Add(privProbeTimeout)); got != 0 {
		t.Fatalf("连续无回包应降级到 0 分，得到 %d", got)
	}
	// 冷却期内保持降级，且权重低于公网地址。
	if got := n.scoreForLocked(p, priv, base.Add(privProbeTimeout+10*time.Second)); got != 0 {
		t.Fatalf("冷却期内应保持 0 分，得到 %d", got)
	}
	// 冷却结束后恢复原本分数。
	if got := n.scoreForLocked(p, priv, base.Add(privProbeTimeout+privProbeCooldown+time.Second)); got != 2 {
		t.Fatalf("冷却结束应恢复 2 分，得到 %d", got)
	}
}

// 公网候选永远不降级：它是最后的兜底路径。
func TestPublicCandidateNeverDemoted(t *testing.T) {
	n := newScoreNode()
	p := &Peer{Name: "peer"}
	pub := netip.MustParseAddrPort("61.1.2.3:7789")
	base := time.Now()

	n.mu.Lock()
	defer n.mu.Unlock()

	for i := 0; i < 20; i++ {
		n.noteProbeLocked(p, pub, base.Add(time.Duration(i)*time.Second))
	}
	if got := n.scoreForLocked(p, pub, base.Add(20*time.Second)); got != 1 {
		t.Fatalf("公网候选应保持 1 分，得到 %d", got)
	}
	if len(p.candStat) != 0 {
		t.Fatalf("公网候选不应产生降级状态，得到 %d 条", len(p.candStat))
	}
}

// 收到 PONG / 真实数据后立即清除降级，并重新开始观察窗口。
func TestAliveClearsDemotion(t *testing.T) {
	n := newScoreNode()
	p := &Peer{Name: "peer"}
	priv := netip.MustParseAddrPort("192.168.1.23:7789")
	base := time.Now()

	n.mu.Lock()
	defer n.mu.Unlock()

	n.noteProbeLocked(p, priv, base)
	n.noteProbeLocked(p, priv, base.Add(privProbeTimeout))
	if got := n.scoreForLocked(p, priv, base.Add(privProbeTimeout)); got != 0 {
		t.Fatalf("应先降级到 0 分，得到 %d", got)
	}

	alive := base.Add(privProbeTimeout + time.Second)
	n.noteAliveLocked(p, priv, alive)
	if got := n.scoreForLocked(p, priv, alive); got != 2 {
		t.Fatalf("收到回包后应恢复 2 分，得到 %d", got)
	}
	// 恢复后重新计时，不会立刻再次降级。
	n.noteProbeLocked(p, priv, alive.Add(2*time.Second))
	if got := n.scoreForLocked(p, priv, alive.Add(2*time.Second)); got != 2 {
		t.Fatalf("恢复后 2 秒不应再次降级，得到 %d", got)
	}
}

// 被淘汰的候选要连带清掉探测状态，避免 map 无限增长。
func TestCandidateTrimDropsProbeState(t *testing.T) {
	n := newScoreNode()
	p := &Peer{Name: "peer"}
	base := time.Now()

	n.mu.Lock()
	defer n.mu.Unlock()

	for i := 0; i < 40; i++ {
		ap := netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 168, 1, byte(i)}), 7789)
		n.addCandidateLocked(p, ap)
		n.noteProbeLocked(p, ap, base)
	}
	if len(p.candidates) > 17 {
		t.Fatalf("候选表长度应受控，得到 %d", len(p.candidates))
	}
	for _, c := range p.candidates {
		if p.candStat[c] == nil {
			// 老条目被淘汰后其状态也应及时删除
			continue
		}
	}
	if len(p.candStat) > len(p.candidates)+1 {
		t.Fatalf("探测状态条目应随候选淘汰收敛，候选 %d 状态 %d", len(p.candidates), len(p.candStat))
	}
}
