package node

import (
	"crypto/ecdh"
	"crypto/rand"
	"io"
	"log"
	"net"
	"net/netip"
	"testing"
	"time"

	"lynet/internal/cfg"
	"lynet/internal/proto"
)

func newScanNode(t *testing.T) *Node {
	t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	n := &Node{
		Cfg:   &cfg.Config{AggressivePunch: true},
		priv:  priv,
		udp:   c,
		log:   log.New(io.Discard, "", 0),
		peers: map[[8]byte]*Peer{},
		stop:  make(chan struct{}),
	}
	n.ID = [8]byte{1}
	t.Cleanup(func() { _ = c.Close() })
	return n
}

func newScanPeer(t *testing.T, n *Node, id [8]byte) *Peer {
	t.Helper()
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := &Peer{ID: id, Name: "peer", Pub: priv.PublicKey().Bytes()}
	// 测试里的对端视为"早已上线"，默认越过首次发现宽限期，方便直接测扫描逻辑。
	p.firstSeenNano.Store(time.Now().Add(-time.Hour).UnixNano())
	if _, err := n.session(p); err != nil {
		t.Fatal(err)
	}
	return p
}

// 一轮探测端口必须覆盖"观测端口 ±1"这种最常见的 NAT 分配规律，
// 且全部落在非特权端口范围内。
func TestPredictPorts(t *testing.T) {
	const base = 7789
	got := predictPorts(base)
	if len(got) != scanBatch {
		t.Fatalf("端口数量应为 %d，得到 %d", scanBatch, len(got))
	}
	seen := make(map[uint16]bool, len(got))
	for _, p := range got {
		if p < 1024 {
			t.Fatalf("不应探测特权端口 %d", p)
		}
		seen[p] = true
	}
	if !seen[base+1] || !seen[base-1] {
		t.Fatal("预测端口应包含观测端口 ±1")
	}
	if len(seen) < scanBatch/2 {
		t.Fatalf("随机端口重复过多：%d/%d 唯一", len(seen), scanBatch)
	}
}

// 只有私网候选时属于局域网场景，不应发起扫描（否则会在局域网里乱扫）。
func TestScanPeerSkipsPrivateCandidates(t *testing.T) {
	n := newScanNode(t)
	p := newScanPeer(t, n, [8]byte{2})
	cands := []netip.AddrPort{netip.MustParseAddrPort("192.168.1.5:7789")}
	n.scanPeer(p, cands, p.sess, time.Now())
	if got := n.txPkts.Load(); got != 0 {
		t.Fatalf("私网候选不应发包，实际发出 %d 包", got)
	}
}

// 关闭激进打洞后完全不发包。
func TestScanPeerDisabledByConfig(t *testing.T) {
	n := newScanNode(t)
	n.Cfg.AggressivePunch = false
	p := newScanPeer(t, n, [8]byte{2})
	cands := []netip.AddrPort{netip.MustParseAddrPort("61.1.2.3:7789")}
	n.scanPeer(p, cands, p.sess, time.Now())
	if got := n.txPkts.Load(); got != 0 {
		t.Fatalf("关闭激进打洞后不应发包，实际发出 %d 包", got)
	}
}

// 扫描窗口外的冷却期不再发包，避免无限扫描。
func TestScanPeerCooldown(t *testing.T) {
	n := newScanNode(t)
	p := newScanPeer(t, n, [8]byte{2})
	p.lastRecv.Store(time.Now().UnixNano())
	cands := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.10:7789")} // TEST-NET，不会是私网
	start := time.Now()
	n.mu.Lock()
	p.scanStart = start
	p.scanRound = 10
	n.mu.Unlock()

	// 窗口已过、但还没到冷却结束：直接返回，不发包。
	n.scanPeer(p, cands, p.sess, start.Add(scanRunFor+time.Second))
	if got := n.txPkts.Load(); got != 0 {
		t.Fatalf("冷却期内不应发包，实际发出 %d 包", got)
	}
}

// 公网候选 + 对端有过收发时才真正扫描：一轮应发出 scanBatch 个包。
func TestScanPeerSendsToPublicCandidate(t *testing.T) {
	n := newScanNode(t)
	p := newScanPeer(t, n, [8]byte{2})
	p.lastRecv.Store(time.Now().UnixNano())
	cands := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.10:7789")}
	n.scanPeer(p, cands, p.sess, time.Now())
	// 沙箱/无外网环境下 sendto 会失败（计到 sendDrop），这里只验证"确实
	// 尝试发出了 scanBatch 个包"——逻辑正确性不依赖网络是否可达。
	if got := n.txPkts.Load() + n.sendDrop.Load(); got != scanBatch {
		t.Fatalf("一轮应发出 %d 包，实际 %d", scanBatch, got)
	}
}

// 首次发现后的宽限期内不扫描，避免开局高频打洞阶段的瞬时突发。
func TestScanPeerInFirstGrace(t *testing.T) {
	n := newScanNode(t)
	p := newScanPeer(t, n, [8]byte{2})
	// 刚被发现：firstSeen 就是当前时刻。
	p.firstSeenNano.Store(time.Now().UnixNano())
	cands := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.10:7789")}
	n.scanPeer(p, cands, p.sess, time.Now())
	if got := n.txPkts.Load(); got != 0 {
		t.Fatalf("首次发现宽限期内不应扫描，实际发出 %d 包", got)
	}
}

// 关键回归：对称 NAT 下双方 lastRecv 恒为 0、互相等待对方先发包。
// 若扫描以 lastRecv!=0 为硬门槛就会永远不启动（HASEE 异地连不上的根因）。
// 超过首次发现宽限期后，即便从未收到过对端任何包，也必须主动扫描。
func TestScanPeerWithoutAnyRecvAfterGrace(t *testing.T) {
	n := newScanNode(t)
	p := newScanPeer(t, n, [8]byte{2})
	// 确保从未收到过对端包。
	p.lastRecv.Store(0)
	cands := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.10:7789")}
	n.scanPeer(p, cands, p.sess, time.Now())
	if got := n.txPkts.Load() + n.sendDrop.Load(); got != scanBatch {
		t.Fatalf("零回包但已过宽限期，应主动扫描 %d 包，实际 %d", scanBatch, got)
	}
}

// 关键修复：对端从"未知源端口"发来 PING 时，PONG 必须回到该源地址，
// 而不是旧 active——否则端口扫描永远收不到确认。
func TestReplyToUsesSourceAddress(t *testing.T) {
	n := newScanNode(t)
	p := newScanPeer(t, n, [8]byte{2})

	recv, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	ua := recv.LocalAddr().(*net.UDPAddr)
	src := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(ua.Port))

	// 已有 active 且是另一个地址：旧逻辑会把回包发给它，导致扫描方收不到。
	p.hasActive = true
	p.active = netip.MustParseAddrPort("127.0.0.1:9")

	if err := recv.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	inner := []byte{proto.InnerPong, 1, 2, 3, 4, 5, 6, 7, 8}
	if err := n.replyTo(p, src, inner); err != nil {
		t.Fatalf("回包失败: %v", err)
	}
	buf := make([]byte, 512)
	nn, _, err := recv.ReadFromUDPAddrPort(buf)
	if err != nil {
		t.Fatalf("没有收到回包: %v", err)
	}
	typ, got, err := proto.OpenInto(nil, buf[:nn], p.sess)
	if err != nil {
		t.Fatalf("回包无法解密: %v", err)
	}
	if typ != proto.TypeData || len(got) != len(inner) || got[0] != proto.InnerPong {
		t.Fatalf("回包内容不符: type=%d inner=%v", typ, got)
	}
}
