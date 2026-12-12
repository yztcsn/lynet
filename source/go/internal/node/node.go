// Package node 实现 lynet 客户端节点：与服务端同步、NAT 打洞、加密数据面、
// 虚拟网卡收发。
package node

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lynet/internal/cfg"
	"lynet/internal/discover"
	"lynet/internal/model"
	"lynet/internal/proto"
	"lynet/internal/tun"
)

// Version 当前版本号。
const Version = "2.0.14"

const (
	prflxTTL                 = 120 * time.Second
	maxPrflxEndpointsPerPeer = 8
	confirmedRxTTL           = 12 * time.Second
	relayRouteTTL            = 5 * time.Minute
)

// serverRelayID is the reserved [8]byte marker (all 0xff) for routing traffic
// through the coordination server. It can never be a real node ID.
var serverRelayID = [8]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}

// relayRoute is a locally learned reverse route: origin -> via.
// It is refreshed by every forwarded packet and expires when traffic stops.
type relayRoute struct {
	via [8]byte
	at  time.Time
}

// Peer 是一个对端节点。
type Peer struct {
	ID       [8]byte
	Name     string
	Platform string
	IP       netip.Addr
	Pub      []byte

	candidates  []netip.AddrPort
	active      netip.AddrPort
	hasActive   bool
	activeScore int
	// publicEP is the server-observed endpoint whose port equals the peer's
	// listening port (public IP, no NAT port rewrite). Such a peer is directly
	// reachable without hole punching, so it outranks every other candidate.
	// Protected by n.mu.
	publicEP netip.AddrPort
	// candStat 记录每个候选地址的"我们发过探测 / 它回过包"时间，
	// 用于把长期零回包的私网候选降级（受 n.mu 保护）。
	candStat map[netip.AddrPort]*candProbe
	// 数据面每包都要碰的时间戳和当前地址用原子变量，避免和打洞/状态协程抢 n.mu。
	activeFast atomic.Value // netip.AddrPort，只在路径切换时更新
	activeSeen atomic.Int64 // UnixNano
	lastRecv   atomic.Int64
	lastSend   atomic.Int64
	lastSwLog  atomic.Int64
	// confirmedRx is the last time a PONG or real data proved that this peer
	// can receive our packets. Control packets must not silence punching.
	confirmedRx atomic.Int64
	// 激进打洞的扫描窗口状态，受 n.mu 保护。
	scanStart time.Time
	scanRound int
	// lastPort 是对端最近一次打进来的源端口。对称 NAT 每换一个目标就重新
	// 分配端口（通常 +1 递增），这是预测它"分配给我们"的端口的最佳基线，
	// 比服务端记录的朝服务器方向映射更新。
	lastPort atomic.Uint32
	// burstAt 会合打洞突发限速，受 n.mu 保护。
	burstAt time.Time
	// firstSeenNano 是该对端首次出现在同步列表中的时间（UnixNano，原子读写）。
	// 对称 NAT / CGNAT 下双方从服务端拿到的都只是"朝服务器方向"的映射，
	// 互打全部落空、lastRecv 恒为 0。若扫描以 lastRecv 为硬前提，就会形成
	// 双方互相等待对方先发包、扫描永不启动的死锁。用"上线后经过宽限期"
	// 作为兜底触发条件，单方面主动扫描即可撞开对端映射。
	firstSeenNano atomic.Int64
	rtt           time.Duration
	online        bool

	sess *proto.Session

	// fastOK 表示对端在保活包里声明支持高速模式。旧版节点不认识这个标记，
	// 因此只有双方都声明后才启用，保证新老版本混跑时仍能互通。
	fastOK bool

	// rawOK 表示双方都声明支持明文模式，此时数据面不再做任何加密/认证。
	rawOK bool

	// 多路径接收重排状态。
	mpMu   sync.Mutex
	mpInit bool
	mpNext uint32
	mpBuf  map[uint32][]byte
}

// sharedHTTPClient 复用 TCP 连接，避免每 10 秒同步都新建 Client。
var sharedHTTPClient = &http.Client{Timeout: 12 * time.Second}

// Node 是客户端节点。
type Node struct {
	Cfg      *cfg.Config
	Identity *cfg.Identity

	ID   [8]byte
	priv *ecdh.PrivateKey
	pub  []byte

	udp  *net.UDPConn
	udp6 *net.UDPConn // 可选 IPv6 辅助通道；无 IPv6 时为 nil
	// udpAux 是随机端口的副 UDP 通道。同一 NAT 下多台机器常使用相同内网
	// 端口（例如都监听 7789），副端口可显著提高双方映射撞上的概率。
	udpAux     *net.UDPConn
	udpAuxPort atomic.Int32
	// natPMPResp 接收网关回给主 UDP 端口的 NAT-PMP 应答。
	natPMPResp chan []byte
	// natMappings 保存成功的端口映射（公网端点），随 KEEP/SyncReq 上报。
	natMappings atomic.Value // []netip.AddrPort
	serverUDP   atomic.Value // netip.AddrPort
	// serverAddr is the normalized heartbeat server host:port currently in use.
	// It can change at runtime when the admin pushes a migration or the client
	// falls back to the public discovery page.
	serverAddr atomic.Value // string
	token      atomic.Value // string
	localPort  atomic.Int32

	// migrationMu serializes server switches. syncFails/lastDiscovery drive the
	// fallback discovery when the configured server stays unreachable.
	migrationMu   sync.Mutex
	syncFails     atomic.Int32
	lastDiscovery atomic.Int64

	myIP atomic.Value // string
	cidr atomic.Value // string

	mu    sync.RWMutex
	peers map[[8]byte]*Peer
	// ipIndex 是虚拟 IP -> Peer 的读索引，只在 applySync 持 n.mu 写锁时维护。
	// 仅供 TUN 出包快速定位对端；未命中时 peerByIP 会回退原来的线性扫描，
	// 所以索引短暂滞后也绝不会丢包，不改变任何转发行为。
	ipIndex map[netip.Addr]*Peer

	tunDev tun.Device
	log    *log.Logger

	serverOK atomic.Bool
	// purgeSeq 记录已应用的服务端"清除幽灵节点"指令版本，避免重复清理。
	purgeSeq       atomic.Int64
	lastSync       atomic.Int64
	rendezvousAt   atomic.Int64 // 服务端下发的下一个全局会合时刻（Unix 秒）
	lastRendez     atomic.Int64 // 本节点上次执行会合脉冲的时刻，避免同一时隙重复触发
	punchHints     atomic.Value // []model.PunchHint，服务端下发的定向打洞任务
	lastDirectedAt atomic.Int64 // 上次定向打洞的 at，避免同一时隙被 sync 与会合循环重复打
	// clockOffset 是"服务端 Unix 秒 - 本机 Unix 秒"，由每次心跳的 resp.Now 测得。
	// 会合时隙 at 来自服务端时钟，本机若时钟不准，直接用 time.Now().Unix()
	// 比对会永远错位——定向打洞时对面不开门，正是"双方在线却连不上"的隐患。
	clockOffset atomic.Int64
	lastErr     atomic.Value // string

	// prflxMu protects peer-reflexive endpoints observed in inbound packets.
	// They are reported to the server and reused as punch candidates.
	prflxMu   sync.Mutex
	prflxSeen map[[8]byte]map[netip.AddrPort]int64

	// 记忆直连路径：只加候选，不改变 active/中继优先级。
	memMu    sync.Mutex
	memPaths map[string][]netip.AddrPort
	memDirty bool

	// relayRoutes is the server-configured target -> relay map, and relayVia is
	// the reverse route learned from forwarded packets. Both are consulted only
	// when a direct path to the target has not been confirmed.
	relayRoutes atomic.Value // map[[8]byte][8]byte
	relayDirect atomic.Value // map[[8]byte]bool: explicit direct-only targets (all-zero sentinel)
	// autoRelayRoutes holds server-computed mutual-relay routes. Unlike manual
	// relayRoutes these are obeyed even when relay_enabled is false, because the
	// admin explicitly enabled the feature on the server console.
	autoRelayRoutes atomic.Value // map[[8]byte][8]byte
	relayViaMu      sync.Mutex
	relayVia        map[[8]byte]relayRoute
	// relayEpoch is the last relay configuration generation seen from the
	// server. A change invalidates all learned relayVia routes immediately.
	relayEpoch atomic.Int64
	// defaultServerRelay is the server-side toggle; when set, node pairs with
	// no confirmed direct path and no explicit client relay are relayed by the
	// coordination server (pure forward, end-to-end encryption preserved).
	defaultServerRelay atomic.Bool

	// 服务器中继回源拉取：对称 NAT 目标无法被服务器按 observed 地址回连，
	// 因此除了 UDP 直发快路径，还定期用心跳 TCP 连接主动拉取缓存的中继帧。
	// relayPullSeq 是已处理的最大回源帧序号；relayDedup 用帧内容指纹去重，
	// 使同一帧经由 UDP 与回源两条通道到达时只写一次 TUN。
	relayPullSeq  atomic.Uint64
	relayDedupMu  sync.Mutex
	relayDedup    map[uint64]int64 // 帧指纹(FNV-1a) -> 记录时间(UnixNano)
	relayPullFail atomic.Int32     // 连续拉取失败次数，用于降低日志噪音

	// 统计：用于定位丢包/性能瓶颈
	rxPkts atomic.Uint64
	txPkts atomic.Uint64
	// 数据面封包方式计数：full=AES-GCM 全加密，fast=仅头部认证，raw=完全明文。
	// 用于在线核对 fast/raw 模式是否真的协商成功（而不是只停留在配置默认值）。
	txFull      atomic.Uint64
	txFast      atomic.Uint64
	txRaw       atomic.Uint64
	rxFull      atomic.Uint64
	rxFast      atomic.Uint64
	rxRaw       atomic.Uint64
	tunDrop     atomic.Uint64
	sendDrop    atomic.Uint64
	loopDrop    atomic.Uint64 // 被路由回虚拟网卡的隧道自环报文
	virtualDrop atomic.Uint64 // 拦截发往虚拟网段的隧道封包

	// tunnelPrefix 缓存虚拟网段，用于快速识别"隧道内部地址"。
	// 这类地址绝不能作为 UDP 打洞候选或活跃路径，否则会形成自激环路。
	tunnelPrefix atomic.Value // netip.Prefix

	// excludeNets 是不可作为 UDP 打洞候选的网段（overlay/容器网络）。
	// 来自对端 KEEP 或服务端下发的地址若落在这些网段内，一律拒绝，
	// 否则会把 ZeroTier/Docker 地址当成公网对端，形成隧道套隧道的流量环路。
	excludeNets []netip.Prefix
	// tokenMu 保护 token 持久化，避免并发注册时重复写盘。
	tokenMu sync.Mutex

	// 数据面复用缓冲：发送缓冲通过池复用，解密缓冲由各收包协程独立持有
	txPool     sync.Pool
	localNets  atomic.Value // []*net.IPNet
	lanNets    []netip.Prefix
	localAddrs atomic.Value // map[netip.Addr]struct{}
	icmpTx     atomic.Uint64
	bcastTx    atomic.Uint64
	badPkt     atomic.Uint64
	blockedPkt atomic.Uint64

	tcpTx atomic.Uint64
	udpTx atomic.Uint64

	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// nodeReader 持有单个收包协程的独立解密缓冲，避免共享切片的数据竞争。
type nodeReader struct {
	*Node
	decBuf []byte
	// fastPeer 按来源地址缓存"上次通过 AEAD 认证的对端"，仅用于缩小
	// Fast 报文的会话搜索范围。命中后仍做完整认证，猜错立刻清除并回退
	// 全量遍历。它不参与 active/候选/打分，因此不影响打洞与路径选择。
	fastPeer map[netip.AddrPort]*Peer
}

// New 创建节点。
func New(c *cfg.Config, id *cfg.Identity, priv *ecdh.PrivateKey, lg *log.Logger) (*Node, error) {
	n := &Node{
		Cfg:        c,
		Identity:   id,
		priv:       priv,
		pub:        priv.PublicKey().Bytes(),
		peers:      make(map[[8]byte]*Peer),
		ipIndex:    make(map[netip.Addr]*Peer),
		prflxSeen:  make(map[[8]byte]map[netip.AddrPort]int64),
		natPMPResp: make(chan []byte, 8),
		memPaths:   make(map[string][]netip.AddrPort),
		log:        lg,
		stop:       make(chan struct{}),
	}
	n.txPool.New = func() any { return make([]byte, 0, 2048) }
	for _, s := range c.LanNetworks {
		if pfx, err := netip.ParsePrefix(strings.TrimSpace(s)); err == nil {
			n.lanNets = append(n.lanNets, pfx.Masked())
		} else {
			lg.Printf("忽略非法 lan_networks 项 %q: %v", s, err)
		}
	}
	for _, s := range c.ExcludeNetworks {
		if pfx, err := netip.ParsePrefix(strings.TrimSpace(s)); err == nil {
			n.excludeNets = append(n.excludeNets, pfx.Masked())
		} else {
			lg.Printf("忽略非法 exclude_networks 项 %q: %v", s, err)
		}
	}
	raw, err := hex.DecodeString(id.ID)
	if err != nil || len(raw) != 8 {
		return nil, fmt.Errorf("节点 ID 非法: %q", id.ID)
	}
	copy(n.ID[:], raw)
	// 启动时加载上次持久化的 token：服务端对已注册节点强制所有权校验，
	// token 丢失会导致 403 永久无法入网。配置里的 token 由注册成功后写回。
	n.token.Store(c.Token)
	n.lastErr.Store("")
	// 服务端下发网段前先按默认网段建立防护，避免首个打洞窗口期
	// 把虚拟 IP 当成候选（applyNet 收到真实网段后会覆盖）。
	if pfx, err := netip.ParsePrefix("10.88.0.0/16"); err == nil {
		n.tunnelPrefix.Store(pfx.Masked())
	}

	laddr := &net.UDPAddr{IP: net.IPv4zero, Port: c.Listen}
	conn, err := net.ListenUDP("udp4", laddr)
	if err != nil {
		return nil, fmt.Errorf("绑定 UDP 端口失败: %w", err)
	}
	// 大缓冲：单线程转发时突发流量会瞬间打满内核队列，缓冲太小会大量丢包，
	// 丢包会让内核 TCP 反复降窗，表现为「速度只有几十 Mbps、延迟却上百毫秒」。
	// 16 MiB UDP 缓冲：突发流量时不至于瞬间打满内核队列。
	_ = conn.SetReadBuffer(16 << 20)
	_ = conn.SetWriteBuffer(16 << 20)
	n.udp = conn
	n.localPort.Store(int32(conn.LocalAddr().(*net.UDPAddr).Port))
	// 可选 IPv6 辅助通道：绑定同一端口的 IPv6 地址族。Go 在双栈系统上对
	// udp6 socket 默认设置 IPV6_V6ONLY，因此不会与上面的 udp4 抢端口。
	// 没有 IPv6 / 端口冲突时静默跳过，IPv4 主路径完全不受影响。
	if a6, err := net.ResolveUDPAddr("udp6", fmt.Sprintf("[::]:%d", n.localPort.Load())); err == nil {
		if c6, err := net.ListenUDP("udp6", a6); err == nil {
			n.udp6 = c6
			lg.Printf("IPv6 辅助通道已启用（端口 %d）", n.localPort.Load())
		}
	}
	// 随机副 UDP 端口：与主端口一起参与控制面包和打洞，规避同 NAT 多机
	// 使用同一内网端口的坏 NAT。绑定失败（端口耗尽等）静默降级。
	if c.SecondaryPort {
		if aux, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0}); err == nil {
			_ = aux.SetReadBuffer(16 << 20)
			_ = aux.SetWriteBuffer(16 << 20)
			n.udpAux = aux
			n.udpAuxPort.Store(int32(aux.LocalAddr().(*net.UDPAddr).Port))
			lg.Printf("副 UDP 端口已启用（端口 %d）", n.udpAuxPort.Load())
		}
	}
	// 锁定出站接口到主物理网卡，避免源 IP 落到虚拟网卡后引发自激环路。
	if pfx, ok := n.tunnelPrefix.Load().(netip.Prefix); ok {
		bindOutboundInterface(conn, pfx, c.Iface)
		if n.udpAux != nil {
			bindOutboundInterface(n.udpAux, pfx, c.Iface)
		}
	}
	n.loadDirectPaths()

	serverAddr, err := discover.NormalizeServer(c.Server, discover.DefaultPort)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("服务器地址非法: %w", err)
	}
	c.Server = serverAddr
	n.serverAddr.Store(serverAddr)
	sa, err := resolveUDP(serverAddr)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("解析服务器地址失败: %w", err)
	}
	n.serverUDP.Store(sa)
	return n, nil
}

// Start 启动所有后台协程。
func (n *Node) Start() error {
	// 双收包协程配合无锁时间戳，兼顾 112MB/s 吞吐与低 CPU。
	for i := 0; i < 2; i++ {
		n.wg.Add(1)
		go n.readLoop()
	}
	if n.udp6 != nil {
		n.wg.Add(1)
		go n.readLoop6()
	}
	if n.udpAux != nil {
		n.wg.Add(1)
		go n.readLoopAux()
	}
	n.startPortMappingLoop()
	n.directPathsLoop()
	n.wg.Add(1)
	go n.syncLoop()
	n.wg.Add(1)
	go n.udpRegLoop()
	n.wg.Add(1)
	go n.relayPullLoop()
	n.wg.Add(1)
	go n.punchLoop()
	n.wg.Add(1)
	go n.rendezvousLoop()
	n.wg.Add(1)
	go n.statusLoop()
	n.wg.Add(1)
	go n.localNetsLoop()

	if n.Cfg.Mode == "tun" {
		n.wg.Add(1)
		go n.tunLauncher()
	}
	return nil
}

// Stop 停止节点。
func (n *Node) Stop() {
	n.stopOnce.Do(func() {
		close(n.stop)
		if n.tunDev != nil {
			n.tunDev.Close()
			n.tunDev = nil
		}
		n.udp.Close()
		if n.udp6 != nil {
			_ = n.udp6.Close()
		}
		if n.udpAux != nil {
			_ = n.udpAux.Close()
		}
	})
	done := make(chan struct{})
	go func() {
		n.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

// MyIP 返回本节点虚拟 IP。
func (n *Node) MyIP() string {
	if v, ok := n.myIP.Load().(string); ok {
		return v
	}
	return ""
}

// setIP 更新虚拟 IP，必要时在线修改 TUN 网卡地址。
func (n *Node) setIP(ip string) {
	old, _ := n.myIP.Load().(string)
	if ip == "" || ip == old {
		return
	}
	n.myIP.Store(ip)
	if old == "" {
		return
	}
	n.log.Printf("虚拟 IP 已由 %s 变更为 %s", old, ip)
	n.mu.RLock()
	d := n.tunDev
	n.mu.RUnlock()
	if d == nil {
		return
	}
	bits := "16"
	if v, ok := n.cidr.Load().(string); ok && strings.Contains(v, "/") {
		bits = strings.SplitN(v, "/", 2)[1]
	}
	if err := tun.SetAddr(d, ip+"/"+bits); err != nil {
		n.log.Printf("更新虚拟网卡地址失败: %v", err)
		return
	}
	n.log.Printf("虚拟网卡地址已更新为 %s/%s", ip, bits)
}

// applyNet 应用服务端下发的地址与网段：地址变化热更新，网段变化同步刷新网卡掩码。
func (n *Node) applyNet(ip, cidr string) {
	oldCIDR, _ := n.cidr.Load().(string)
	if cidr != "" {
		n.cidr.Store(cidr)
		if pfx, err := netip.ParsePrefix(cidr); err == nil {
			n.tunnelPrefix.Store(pfx.Masked())
		}
	}
	if ip != "" {
		n.setIP(ip)
	}
	if cidr == "" || cidr == oldCIDR {
		return
	}
	n.mu.RLock()
	d := n.tunDev
	n.mu.RUnlock()
	cur := n.MyIP()
	if d == nil || cur == "" || !strings.Contains(cidr, "/") {
		return
	}
	bits := strings.SplitN(cidr, "/", 2)[1]
	if err := tun.SetAddr(d, cur+"/"+bits); err != nil {
		n.log.Printf("网段变更后刷新网卡掩码失败: %v", err)
		return
	}
	n.log.Printf("虚拟网段已变更为 %s，网卡掩码已同步", cidr)
}

// conflictIfaces 返回与虚拟网段地址重叠的其它网卡（例如 ZeroTier 的默认网段 10.147.17.0/24）。
func (n *Node) conflictIfaces(cidr string) []string {
	pfx, err := netip.ParsePrefix(cidr)
	if err != nil {
		return nil
	}
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagLoopback != 0 || ifc.Name == n.Cfg.Iface {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipn.IP.To4())
			if !ok || !pfx.Contains(ip) {
				continue
			}
			out = append(out, fmt.Sprintf("%s(%s)", ifc.Name, ip))
			break
		}
	}
	return out
}

// ServerConnected 返回与服务端的连通状态。
func (n *Node) ServerConnected() bool { return n.serverOK.Load() }

func (n *Node) setErr(s string) { n.lastErr.Store(s) }

func resolveUDP(s string) (netip.AddrPort, error) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap, nil
	}
	ua, err := net.ResolveUDPAddr("udp4", s)
	if err != nil {
		return netip.AddrPort{}, err
	}
	return ua.AddrPort(), nil
}

// ---------------------------------------------------------------- 服务端交互

func (n *Node) httpDo(path string, body any, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	serverAddr, _ := n.serverAddr.Load().(string)
	if serverAddr == "" {
		serverAddr = n.Cfg.Server
	}
	url := "http://" + serverAddr + path
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Lynet-Secret", n.Cfg.Secret)
	// 重新注册已存在 ID 时服务端要求证明节点所有权；token 只在首次注册时
	// 由服务端下发，之后每次请求都带上。
	if tok, _ := n.token.Load().(string); tok != "" {
		req.Header.Set("X-Lynet-Token", tok)
	}
	resp, err := sharedHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("服务端返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("解析服务端应答失败: %w", err)
		}
	}
	return nil
}

// saveToken 把服务端下发的节点令牌持久化到配置文件。
// 只在 token 真正变化时写盘，避免每次心跳/注册都产生磁盘 IO。
func (n *Node) saveToken(tok string) {
	n.tokenMu.Lock()
	defer n.tokenMu.Unlock()
	if n.Cfg.Token == tok {
		return
	}
	n.Cfg.Token = tok
	if err := n.Cfg.Save(); err != nil {
		n.log.Printf("警告：节点令牌持久化失败（重启后可能需要重新入网）: %v", err)
		return
	}
	n.log.Printf("节点令牌已持久化，重启后可自动重新入网")
}

// joinServer performs the same bootstrap a fresh install does: ask the new
// server for the network secret and CIDR via /api/join.
func (n *Node) joinServer(serverAddr string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+serverAddr+"/api/join", nil)
	if err != nil {
		return "", err
	}
	resp, err := sharedHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("新服务器返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var v struct {
		OK        bool   `json:"ok"`
		Secret    string `json:"secret"`
		CIDR      string `json:"cidr"`
		Advertise string `json:"advertise"`
		Error     string `json:"error"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return "", err
	}
	if v.Error != "" {
		return "", fmt.Errorf("%s", v.Error)
	}
	if v.Secret == "" {
		return "", fmt.Errorf("新服务器未开放自动加入，需要人工配置网络密钥")
	}
	return v.Secret, nil
}

// applyMigration moves the node to another heartbeat server and rebuilds its
// registration from scratch, exactly like a first install: new secret, new
// token, new virtual IP and a clean peer table.
func (n *Node) applyMigration(serverAddr string, seq int64) error {
	norm, err := discover.NormalizeServer(serverAddr, discover.DefaultPort)
	if err != nil {
		return err
	}
	current, _ := n.serverAddr.Load().(string)
	if strings.EqualFold(norm, current) {
		return nil
	}
	n.migrationMu.Lock()
	defer n.migrationMu.Unlock()
	current, _ = n.serverAddr.Load().(string)
	if strings.EqualFold(norm, current) {
		return nil
	}
	// A stale push from an old server must not bounce us back.
	if seq > 0 && seq <= n.Cfg.MigrationSeq && strings.EqualFold(norm, n.Cfg.MigrationTarget) {
		return nil
	}
	secret, err := n.joinServer(norm)
	if err != nil {
		return fmt.Errorf("从新服务器领取网络密钥失败: %w", err)
	}
	n.log.Printf("心跳服务器迁移: %s -> %s，正在重新领取密钥与虚拟 IP", current, norm)

	n.Cfg.Server = norm
	n.Cfg.Secret = secret
	n.Cfg.Token = ""
	if seq > n.Cfg.MigrationSeq {
		n.Cfg.MigrationSeq = seq
	}
	n.Cfg.MigrationTarget = norm
	n.token.Store("")
	n.serverAddr.Store(norm)
	if ap, e := resolveUDP(norm); e == nil {
		n.serverUDP.Store(ap)
	}

	// Drop every piece of state bound to the old server: peer endpoints,
	// punch tasks, observed reflexive candidates and relay routes.
	n.mu.Lock()
	n.peers = make(map[[8]byte]*Peer)
	n.mu.Unlock()
	n.prflxMu.Lock()
	n.prflxSeen = make(map[[8]byte]map[netip.AddrPort]int64)
	n.prflxMu.Unlock()
	n.punchHints.Store([]model.PunchHint(nil))
	n.relayRoutes.Store(map[[8]byte][8]byte(nil))
	n.relayViaMu.Lock()
	n.relayVia = make(map[[8]byte]relayRoute)
	n.relayViaMu.Unlock()
	n.serverOK.Store(false)
	n.clockOffset.Store(0)
	n.rendezvousAt.Store(0)
	n.lastDirectedAt.Store(0)

	if err := n.Cfg.Save(); err != nil {
		n.log.Printf("警告：新心跳服务器配置持久化失败: %v", err)
	}
	if err := n.register(); err != nil {
		return err
	}
	n.log.Printf("已迁移到心跳服务器 %s，虚拟 IP %s", norm, n.MyIP())
	return nil
}

// maybeDiscover asks the public fallback page for a heartbeat server when the
// configured one cannot be reached. Retries are rate-limited.
func (n *Node) maybeDiscover() {
	now := time.Now()
	if last := n.lastDiscovery.Load(); last > 0 && now.Sub(time.Unix(0, last)) < 5*time.Minute {
		return
	}
	n.lastDiscovery.Store(now.UnixNano())
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	addr, err := discover.Server(ctx)
	if err != nil {
		n.log.Printf("从发现页获取心跳服务器失败: %v", err)
		return
	}
	current, _ := n.serverAddr.Load().(string)
	if strings.EqualFold(addr, current) {
		return
	}
	n.log.Printf("发现页返回心跳服务器 %s", addr)
	if err := n.applyMigration(addr, 0); err != nil {
		n.log.Printf("切换到发现的心跳服务器失败: %v", err)
		return
	}
	n.syncFails.Store(0)
}

func (n *Node) register() error {
	req := model.RegisterReq{
		ID:       n.Identity.ID,
		Name:     n.Cfg.Name,
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
		PubKey:   base64.StdEncoding.EncodeToString(n.pub),
		UDPPort:  int(n.localPort.Load()),
		Version:  Version,
		// 网段名称只在加入时发送；服务端不会把它下发给任何客户端。
		SegmentName: n.Cfg.SegmentName,
		NeedP2P:     n.Cfg.NeedP2P,
	}
	var resp model.RegisterResp
	if err := n.httpDo("/api/register", &req, &resp); err != nil {
		// 服务端状态被重置后本地 token 会失效；403 时清空 token 重试一次，
		// 让节点按新身份重新入网。若服务端仍拒绝则如实报错。
		if tok, _ := n.token.Load().(string); tok != "" && strings.Contains(err.Error(), "服务端返回 403") {
			n.token.Store("")
			resp = model.RegisterResp{}
			if retryErr := n.httpDo("/api/register", &req, &resp); retryErr != nil {
				return retryErr
			}
		} else {
			return err
		}
	}
	if resp.Error != "" {
		return fmt.Errorf("%s", resp.Error)
	}
	// 服务端在已注册节点带正确 token 重连时也会回传 token（见 handleRegister），
	// 因此这里拿到的 resp.Token 总是权威值。写入内存并持久化到配置文件，
	// 保证进程重启后仍能证明节点所有权，不再需要人工删服务端记录。
	n.token.Store(resp.Token)
	n.saveToken(resp.Token)
	n.defaultServerRelay.Store(resp.DefaultServerRelay)
	n.applyRelayEpoch(resp.RelayEpoch)
	n.applyPurge(resp.Purge)
	n.applyNet(resp.IP, resp.CIDR)
	if resp.ServerUDP != "" {
		if ap, err := resolveUDP(resp.ServerUDP); err == nil {
			n.serverUDP.Store(ap)
		}
	}
	n.log.Printf("已注册到服务器，虚拟 IP %s", resp.IP)
	n.applyUpdate(resp.Update)
	// 注册拿到 token/server_udp 后立刻报到；原来要等 udpRegLoop 的 15 秒，
	// 这期间对端根本不知道我的 UDP endpoint，开局凭空多出十几秒。
	n.sendServerReg()
	return nil
}

func (n *Node) sync() error {
	tok, _ := n.token.Load().(string)
	if tok == "" {
		if err := n.register(); err != nil {
			return err
		}
		tok, _ = n.token.Load().(string)
	}
	req := model.SyncReq{
		ID:             n.Identity.ID,
		Token:          tok,
		Name:           n.Cfg.Name,
		Platform:       runtime.GOOS,
		Version:        Version,
		PubKey:         base64.StdEncoding.EncodeToString(n.pub),
		UDPPort:        int(n.localPort.Load()),
		LocalEndpoints: n.localEndpoints(),
		Unconnected:    n.unconnectedIDs(),
		Prflx:          n.prflxReports(),
		NeedP2P:        n.Cfg.NeedP2P,
		Rtts:           n.rttReports(),
		RttsAt:         time.Now().UnixNano(),
	}
	var resp model.SyncResp
	if err := n.httpDo("/api/sync", &req, &resp); err != nil {
		return err
	}
	if resp.Error != "" {
		// token 失效则重新注册
		n.token.Store("")
		return fmt.Errorf("%s", resp.Error)
	}
	// 管理员在 Web 管理端下发的迁移指令：立刻换服务器并重新初始化。
	// 不再应用旧服务器发来的节点/IP 列表，下一轮心跳在新服务器上重新拉取。
	if m := resp.Migration; m != nil && m.Server != "" {
		current, _ := n.serverAddr.Load().(string)
		if !strings.EqualFold(m.Server, current) {
			if err := n.applyMigration(m.Server, m.Seq); err != nil {
				n.log.Printf("应用心跳服务器迁移失败: %v", err)
			} else {
				n.setErr("")
				return nil
			}
		}
	}
	n.applyNet(resp.IP, resp.CIDR)
	if resp.ServerUDP != "" {
		if ap, err := resolveUDP(resp.ServerUDP); err == nil {
			n.serverUDP.Store(ap)
		}
	}
	n.applyUpdate(resp.Update)
	// 用服务端时钟校准本机：会合时隙 at 是服务端 Unix 秒，本机时钟若偏差
	// 几秒，就会永远错过打洞窗口。偏移随每次心跳更新，容忍时钟缓慢漂移。
	if resp.Now > 0 {
		off := resp.Now - time.Now().Unix()
		n.clockOffset.Store(off)
		if off > 2 || off < -2 {
			n.log.Printf("本机时钟与服务端相差 %d 秒，会合打洞已按时服务端时钟校准", off)
		}
	}
	if resp.RendezvousAt > 0 {
		n.rendezvousAt.Store(resp.RendezvousAt)
	}
	// 服务端为未直连节点对计算的定向打洞任务：存下来交给 rendezvousLoop
	// 在对齐时刻执行（比 applySync 的普通候选突发更精准）。
	if resp.PunchHints != nil {
		n.punchHints.Store(resp.PunchHints)
		// 立即打一轮，不干等下一个会合时隙：对端若也在靠近的时隙发包，
		// 这一轮能抢先撞开 NAT，双保险。
		go n.punchDirected(resp.RendezvousAt)
	}
	n.defaultServerRelay.Store(resp.DefaultServerRelay)
	n.applyRelayEpoch(resp.RelayEpoch)
	n.applyPurge(resp.Purge)
	n.applyRelayRoutes(resp.Relays)
	n.applyAutoRelayRoutes(resp.AutoRelays)
	n.applySync(resp.Peers)
	return nil
}

// serverNow 返回按服务端时钟校准后的当前 Unix 秒。
func (n *Node) serverNow() int64 {
	return time.Now().Unix() + n.clockOffset.Load()
}

// unconnectedIDs 返回当前在线但尚未确认双向直连的对端 ID（hex）。
// 一端收到探测包就停止上报会让另一端永远等不到继续撮合，因此这里以
// PONG/真实数据确认作为双向可达条件。
func (n *Node) unconnectedIDs() []string {
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make([]string, 0, len(n.peers))
	now := time.Now()
	for id, p := range n.peers {
		if !p.online {
			continue
		}
		confirmed := p.confirmedRx.Load()
		if p.hasActive && confirmed != 0 && now.Sub(time.Unix(0, confirmed)) < confirmedRxTTL {
			continue
		}
		out = append(out, hex.EncodeToString(id[:]))
	}
	return out
}

// rttReports returns this node's measured RTT to each confirmed-direct peer,
// keyed by the peer's hex ID and valued in milliseconds. The server uses these
// reports to pick the lowest-latency relay for "mutual relay" mode. Only peers
// whose direct path was proven recently are reported, so stale measurements
// from a dead path never influence relay selection.
func (n *Node) rttReports() map[string]int64 {
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make(map[string]int64, len(n.peers))
	now := time.Now()
	for id, p := range n.peers {
		if !p.online || p.rtt <= 0 || p.rtt > 10*time.Second {
			continue
		}
		c := p.confirmedRx.Load()
		if c == 0 || now.Sub(time.Unix(0, c)) > confirmedRxTTL {
			continue
		}
		out[hex.EncodeToString(id[:])] = p.rtt.Milliseconds()
	}
	return out
}

// notePrflx records the source endpoint of a successfully authenticated peer
// packet. The server returns it to us as a fresh punch candidate.
func (n *Node) notePrflx(id [8]byte, ap netip.AddrPort) {
	if !ap.IsValid() || ap.Port() == 0 || ap.Addr().IsUnspecified() || ap.Addr().IsLoopback() {
		return
	}
	if n.isVirtualIP(ap.Addr()) || n.isExcludedIP(ap.Addr()) {
		return
	}
	now := time.Now().UnixNano()
	n.prflxMu.Lock()
	defer n.prflxMu.Unlock()
	if n.prflxSeen == nil {
		n.prflxSeen = make(map[[8]byte]map[netip.AddrPort]int64)
	}
	eps := n.prflxSeen[id]
	if eps == nil {
		eps = make(map[netip.AddrPort]int64)
		n.prflxSeen[id] = eps
	}
	for endpoint, at := range eps {
		if time.Duration(now-at) > prflxTTL {
			delete(eps, endpoint)
		}
	}
	eps[ap] = now
	for len(eps) > maxPrflxEndpointsPerPeer {
		var oldestEP netip.AddrPort
		var oldestAt int64
		for endpoint, at := range eps {
			if !oldestEP.IsValid() || at < oldestAt {
				oldestEP, oldestAt = endpoint, at
			}
		}
		delete(eps, oldestEP)
	}
}

// prflxReports encodes observed endpoints as "<peer-id>=<ip:port>" strings.
func (n *Node) prflxReports() []string {
	now := time.Now().UnixNano()
	n.prflxMu.Lock()
	defer n.prflxMu.Unlock()
	out := make([]string, 0, len(n.prflxSeen))
	for id, eps := range n.prflxSeen {
		for endpoint, at := range eps {
			if time.Duration(now-at) > prflxTTL {
				continue
			}
			out = append(out, hex.EncodeToString(id[:])+"="+endpoint.String())
		}
	}
	return out
}

// applyRelayRoutes stores the relay map delivered by the server. The reserved
// all-zero relay ID is an explicit "direct only" instruction: it is kept in a
// dedicated set so it can override both learned routes and the global default
// relay fallback.
func (n *Node) applyRelayRoutes(routes map[string]string) {
	out := make(map[[8]byte][8]byte, len(routes))
	direct := make(map[[8]byte]bool, len(routes))
	var zero [8]byte
	for targetHex, relayHex := range routes {
		tb, err1 := hex.DecodeString(targetHex)
		rb, err2 := hex.DecodeString(relayHex)
		if err1 != nil || err2 != nil || len(tb) != 8 || len(rb) != 8 {
			continue
		}
		var target, relay [8]byte
		copy(target[:], tb)
		copy(relay[:], rb)
		if target == n.ID {
			continue
		}
		if relay == zero {
			// Explicit direct: never relay traffic to this target.
			direct[target] = true
			delete(out, target)
			continue
		}
		if relay == n.ID || target == relay {
			continue
		}
		out[target] = relay
	}
	n.relayRoutes.Store(out)
	n.relayDirect.Store(direct)
}

// applyAutoRelayRoutes stores the server-computed mutual-relay routes. These
// carry no "explicit direct" sentinel; an empty map simply clears them.
func (n *Node) applyAutoRelayRoutes(routes map[string]string) {
	out := make(map[[8]byte][8]byte, len(routes))
	var zero [8]byte
	for targetHex, relayHex := range routes {
		tb, err1 := hex.DecodeString(targetHex)
		rb, err2 := hex.DecodeString(relayHex)
		if err1 != nil || err2 != nil || len(tb) != 8 || len(rb) != 8 {
			continue
		}
		var target, relay [8]byte
		copy(target[:], tb)
		copy(relay[:], rb)
		if target == n.ID || relay == n.ID || target == relay || relay == zero {
			continue
		}
		out[target] = relay
	}
	n.autoRelayRoutes.Store(out)
}

// relayPolicyFor reports the effective relay policy for id. It mirrors the
// decision order in relayFor so the displayed policy always matches the route
// actually used for this peer.
func (n *Node) relayPolicyFor(id [8]byte) string {
	var zero [8]byte
	// Explicit direct-only is an instruction, not a transient state: it wins
	// even while a direct path is alive and even if that path later breaks.
	if direct, _ := n.relayDirect.Load().(map[[8]byte]bool); direct != nil && direct[id] {
		return "直连（拒绝中继）"
	}
	// 手动/服务器中继是管理员在服务端明确下发的指令，优先级最高，且不受
	// 本地 relay_enabled 开关限制（与相互中继同级）。必须与 relayFor 的
	// 决策顺序保持一致，否则 lynet peers 会显示成"相互中继/跟随默认"。
	if routes, _ := n.relayRoutes.Load().(map[[8]byte][8]byte); routes != nil {
		if via, ok := routes[id]; ok && via != zero && via != id && via != n.ID {
			if via == serverRelayID {
				return "服务器中继"
			}
			return "指定的中继设备"
		}
	}
	// Server-computed mutual relays are delivered independently of the local
	// relay_enabled switch.
	if auto, _ := n.autoRelayRoutes.Load().(map[[8]byte][8]byte); auto != nil {
		if via, ok := auto[id]; ok && via != id && via != n.ID {
			return "相互中继"
		}
	}
	// 本地 relay_enabled 总开关只约束"自动学习"与"默认服务器中继兜底"，
	// 不再拦截服务端明确下发的手动/服务器/相互中继。
	if n.Cfg != nil && !n.Cfg.RelayEnabled {
		return "跟随默认"
	}
	n.relayViaMu.Lock()
	route, ok := n.relayVia[id]
	n.relayViaMu.Unlock()
	if ok && time.Since(route.at) < relayRouteTTL && route.via != id && route.via != n.ID {
		return "自动学习中继"
	}
	if n.defaultServerRelay.Load() {
		return "服务器中继"
	}
	return "跟随默认"
}

// applyRelayEpoch clears learned relay routes when the server reports a newer
// relay configuration generation. This makes an admin edit take effect on the
// next heartbeat instead of waiting out the 5-minute relayRouteTTL.
func (n *Node) applyRelayEpoch(epoch int64) {
	if epoch <= 0 || n.relayEpoch.Load() == epoch {
		return
	}
	n.relayEpoch.Store(epoch)
	n.clearLearnedRelays()
}

// clearLearnedRelays drops all locally learned reverse relay routes.
func (n *Node) clearLearnedRelays() {
	n.relayViaMu.Lock()
	n.relayVia = make(map[[8]byte]relayRoute)
	n.relayViaMu.Unlock()
}

// noteRelayVia records a reverse route learned from a forwarded packet.
func (n *Node) noteRelayVia(origin, via [8]byte) {
	if origin == n.ID || via == n.ID || origin == via {
		return
	}
	n.relayViaMu.Lock()
	if n.relayVia == nil {
		n.relayVia = map[[8]byte]relayRoute{}
	}
	n.relayVia[origin] = relayRoute{via: via, at: time.Now()}
	n.relayViaMu.Unlock()
}

// markRelayFrameSeen 用帧内容指纹判断是否为新帧。返回 true 表示首次见到、
// 应继续处理；false 表示窗口内已处理过，直接丢弃。UDP 快路径与回源拉取
// 两条通道都经过这里，因此同一帧只会写一次 TUN。
func (n *Node) markRelayFrameSeen(pkt []byte) bool {
	var h uint64 = 14695981039346656037 // FNV-1a 64
	for _, b := range pkt {
		h ^= uint64(b)
		h *= 1099511628211
	}
	now := time.Now().UnixNano()
	n.relayDedupMu.Lock()
	defer n.relayDedupMu.Unlock()
	if n.relayDedup == nil {
		n.relayDedup = make(map[uint64]int64, 128)
	}
	// 滑动窗口清理：超过 3 秒的指纹删掉，控制内存并允许同一序号空间复用。
	for k, at := range n.relayDedup {
		if now-at > int64(3*time.Second) {
			delete(n.relayDedup, k)
		}
	}
	if _, ok := n.relayDedup[h]; ok {
		return false
	}
	n.relayDedup[h] = now
	return true
}

// relayPullLoop 通过心跳 TCP 连接定期向服务器拉取缓存的中继帧。
// 这是对称 NAT 节点服务器中继失效的根治通道：服务器按 observed 盲发的 UDP
// 帧到不了端口持续漂移的目标，但节点主动发起的 HTTP 请求回包必定可达。
func (n *Node) relayPullLoop() {
	// 400ms：服务器中继本来就是低带宽控制/ICMP 场景，复用心跳 TCP 连接的
	// 一次拉取开销极小，但能把对称 NAT 场景的往返延迟从秒级压到亚秒级。
	t := time.NewTicker(400 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-t.C:
			n.pullRelayFrames()
		}
	}
}

// pullRelayFrames 执行一次回源拉取，把新帧交给标准的 LYF 处理路径。
func (n *Node) pullRelayFrames() {
	tok, _ := n.token.Load().(string)
	if tok == "" {
		return
	}
	req := model.RelayPullReq{ID: hex.EncodeToString(n.ID[:]), Seq: n.relayPullSeq.Load(), Token: tok}
	var resp model.RelayPullResp
	if err := n.httpDo("/api/relay/pull", &req, &resp); err != nil {
		return // 老服务端没有此端点时静默降级，仅依赖 UDP 快路径。
	}
	if resp.Error != "" {
		return
	}
	// 服务端重启后 seq 会从 0 重新计数。若服务器当前 seq 落后于本地已处理值，
	// 说明换了实例，重置本地基准，否则新帧会被永久当作"旧帧"忽略。
	if resp.Seq > 0 && resp.Seq < n.relayPullSeq.Load() {
		n.relayPullSeq.Store(0)
	}
	r := &nodeReader{Node: n, decBuf: make([]byte, 0, 2048)}
	for _, fr := range resp.Frames {
		if fr.Seq > n.relayPullSeq.Load() {
			n.relayPullSeq.Store(fr.Seq)
		}
		// 回源帧是完整的 LYF 下行帧：'L''Y''F' 1 | origin(8) | 加密载荷。
		if len(fr.Data) <= proto.RelayDownHeadLen {
			continue
		}
		if fr.Data[0] != proto.RelayDown0 || fr.Data[1] != proto.RelayDown1 ||
			fr.Data[2] != proto.RelayDown2 || fr.Data[3] != proto.RelayEnvVer {
			continue
		}
		var origin [8]byte
		copy(origin[:], fr.Data[4:12])
		r.handleServerRelayFrame(origin, fr.Data[12:])
	}
}

// relayFor returns the relay to use for id, or false when direct should win.
func (n *Node) relayFor(id [8]byte) ([8]byte, bool) {
	var zero [8]byte
	if id == n.ID {
		return zero, false
	}
	// 直连永远优先：只要到目标仍确认可直连，就不走任何中继。
	// 关键：必须校验 active 地址真实有效。对称 NAT 打洞偶尔会把一个零值
	// AddrPort 误记为 active（日志里表现为 "建立 UDP 直连: invalid AddrPort"），
	// 此时 hasActive=true 且 PONG 刷新了 confirmed，导致这里误判为可直连、
	// 跳过服务器中继，包全发进黑洞。无效地址一律不算直连，让中继接手。
	if p := n.peerByID(id); p != nil {
		n.mu.RLock()
		direct := p.hasActive
		active := p.active
		n.mu.RUnlock()
		confirmed := p.confirmedRx.Load()
		activeOK := active.IsValid() && active.Port() > 0 && !active.Addr().IsUnspecified()
		if direct && activeOK && confirmed != 0 && time.Since(time.Unix(0, confirmed)) < confirmedRxTTL {
			return zero, false
		}
	}
	// Explicit direct wins over every other relay decision, including the
	// global default switch and any learned reverse route.
	if direct, _ := n.relayDirect.Load().(map[[8]byte]bool); direct != nil && direct[id] {
		return zero, false
	}
	// 手动/服务器中继是管理员在服务端明确下发的指令，优先级最高，且不受
	// 客户端本地 relay_enabled 总开关限制（与相互中继同级）。这样服务端
	// 管理页显示"服务器中继"时，客户端一定按服务器中继转发，peers 也一致。
	if routes, _ := n.relayRoutes.Load().(map[[8]byte][8]byte); routes != nil {
		if via, ok := routes[id]; ok && via != id && via != n.ID {
			return via, true
		}
	}
	// 服务端明确下发的相互中继路由：管理员在 Web 端勾选即生效，不受客户端
	// 本地 relay_enabled 总开关限制（总开关只约束兜底/学习类中继）。
	if auto, _ := n.autoRelayRoutes.Load().(map[[8]byte][8]byte); auto != nil {
		if via, ok := auto[id]; ok && via != id && via != n.ID {
			return via, true
		}
	}
	// v2.0.0：中继总开关默认关闭（纯 P2P）。它只约束"自动学习"与"默认
	// 服务器中继兜底"；服务端明确下发的手动/服务器/相互中继均不受此限。
	if n.Cfg != nil && !n.Cfg.RelayEnabled {
		return zero, false
	}
	n.relayViaMu.Lock()
	route, ok := n.relayVia[id]
	n.relayViaMu.Unlock()
	if ok && time.Since(route.at) < relayRouteTTL && route.via != id && route.via != n.ID {
		return route.via, true
	}
	// Default server relay is the lowest-priority fallback: only for node pairs
	// that are not confirmed-direct (checked above) and have no explicit or
	// learned client relay. A previously learned server route is handled by the
	// relayVia branch above.
	if n.defaultServerRelay.Load() {
		return serverRelayID, true
	}
	return zero, false
}

// peerByID looks up a peer by its 8-byte node ID.
func (n *Node) peerByID(id [8]byte) *Peer {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.peers[id]
}

func (n *Node) applySync(list []model.PeerInfo) {
	seen := make(map[[8]byte]bool, len(list))
	n.mu.Lock()
	// 测试/嵌入场景可能直接构造 Node 而未走 New，这里惰性兜底。
	if n.ipIndex == nil {
		n.ipIndex = make(map[netip.Addr]*Peer)
	}
	var burst []*Peer
	for _, pi := range list {
		raw, err := hex.DecodeString(pi.ID)
		if err != nil || len(raw) != 8 {
			continue
		}
		var id [8]byte
		copy(id[:], raw)
		if id == n.ID {
			continue
		}
		seen[id] = true
		pub, err := base64.StdEncoding.DecodeString(pi.PubKey)
		if err != nil || len(pub) == 0 {
			continue
		}
		ip, _ := netip.ParseAddr(pi.IP)

		p := n.peers[id]
		if p == nil {
			p = &Peer{ID: id}
			p.firstSeenNano.Store(time.Now().UnixNano())
			n.peers[id] = p
			n.log.Printf("发现节点 %s (%s) 虚拟 IP %s", pi.Name, pi.ID, pi.IP)
		}
		if !bytes.Equal(p.Pub, pub) {
			p.sess = nil
			p.fastOK = false
			p.rawOK = false
			p.mpMu.Lock()
			p.mpInit = false
			p.mpBuf = nil
			p.mpMu.Unlock()
		}
		p.Name = pi.Name
		p.Platform = pi.Platform
		if p.IP != ip {
			if p.IP.IsValid() && n.ipIndex[p.IP] == p {
				delete(n.ipIndex, p.IP)
			}
			p.IP = ip
			if ip.IsValid() {
				n.ipIndex[ip] = p
			}
		}
		p.Pub = pub
		p.online = pi.Online
		// 公网直连端点：服务端确认该节点的观测端口等于其监听端口（未被 NAT
		// 改写），任何节点都能直接发包过去。记下来用于打分时最高优先，
		// 避免私网黑洞候选抢占 active 导致"有公网 IP 却显示非直连"。
		if pi.PublicEP != "" {
			if ap, err := netip.ParseAddrPort(pi.PublicEP); err == nil && ap.IsValid() && ap.Port() != 0 && !n.isExcludedIP(ap.Addr()) {
				p.publicEP = ap
				// 服务端通常也把它放进 Endpoints，这里兜底保证一定在候选里。
				if n.addCandidateLocked(p, ap) {
					burst = append(burst, p)
				}
			}
		} else {
			p.publicEP = netip.AddrPort{}
		}
		// 只采纳在线节点下发的地址。服务端会为已离线但仍保留的节点返回历史
		// local_endpoints，这些地址往往是黑洞；它们的私网分数又高于公网观测
		// 地址，一旦成为 active 就会导致"有虚拟 IP 但谁也 ping 不通"。
		if !pi.Online {
			continue
		}
		for _, e := range pi.Endpoints {
			if ap, err := netip.ParseAddrPort(e); err == nil {
				if n.addCandidateLocked(p, ap) {
					burst = append(burst, p)
				}
			}
		}
	}
	for id := range n.peers {
		if !seen[id] {
			p := n.peers[id]
			if p.IP.IsValid() && n.ipIndex[p.IP] == p {
				delete(n.ipIndex, p.IP)
			}
			delete(n.peers, id)
		}
	}
	n.mu.Unlock()
	// 新候选（尤其是服务端刚下发的会合地址）立刻触发一次双向突发打洞。
	for _, p := range burst {
		go n.punchBurst(p)
	}
}

func (n *Node) addCandidateLocked(p *Peer, ap netip.AddrPort) bool {
	if !ap.IsValid() || ap.Port() == 0 {
		return false
	}
	if ap.Addr().IsUnspecified() || ap.Addr().IsLoopback() {
		return false
	}
	// 关键防护：虚拟网段地址是隧道内部地址，不是可达的 UDP 对端。
	// 若把它加入候选，punch/保活/数据封包都会发往虚拟 IP，而这些包
	// 又被本机 Wintun 网卡当成待发包读出并二次封装，形成流量环路。
	if n.isVirtualIP(ap.Addr()) {
		return false
	}
	// 拒绝第三方 overlay/容器网段（ZeroTier/Docker/WSL 等）。
	// 对端旧版本发来的 KEEP 会把这些地址当"本机地址"广播，若收下会被
	// 当成高优先级私网候选，包被系统路由进对端隧道，形成隧道套隧道：
	// 表面"直连成功"，实际双重封装、延迟暴涨、"私网降级"永不触发。
	if n.isExcludedIP(ap.Addr()) {
		return false
	}
	// 已有候选地址必须在热路径直接返回，不能做网卡枚举等系统调用。
	for _, c := range p.candidates {
		if c == ap {
			return false
		}
	}
	if n.isLocalIP(ap.Addr()) &&
		(ap.Port() == uint16(n.localPort.Load()) || ap.Port() == uint16(n.udpAuxPort.Load())) {
		return false
	}
	if len(p.candidates) > 16 {
		// 丢弃最旧的候选时同步清掉它的探测状态，避免 map 无限增长。
		if len(p.candStat) > 0 {
			delete(p.candStat, p.candidates[0])
		}
		p.candidates = p.candidates[1:]
	}
	p.candidates = append(p.candidates, ap)
	return true
}

// localEndpoints 返回本机各网卡地址:UDP 端口。
func (n *Node) localEndpoints() []string {
	port := int(n.localPort.Load())
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		// 跳过 lynet 自己的虚拟网卡，避免把虚拟 IP 当成打洞候选地址（否则会在隧道里自己绕圈）
		if n.Cfg.Iface != "" && ifc.Name == n.Cfg.Iface {
			continue
		}
		// 跳过虚拟网卡：ZeroTier / Docker / VMware VMnet / Hyper-V / WSL 上
		// 的地址只在其虚拟网络内部有效。上报后对端会持续朝黑洞打洞，
		// 表现为"有出包、零回包、直连长期为否"。
		if isVirtualIface(ifc.Name) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			// IPv4 地址：保持原有逻辑。
			if ip4 := ipn.IP.To4(); ip4 != nil {
				ip, ok := netip.AddrFromSlice(ip4)
				if !ok || !ip.Is4() {
					continue
				}
				if v, ok := n.cidr.Load().(string); ok && v != "" {
					if _, pnet, err := net.ParseCIDR(v); err == nil && pnet.Contains(ip.AsSlice()) {
						continue
					}
				}
				out = append(out, netip.AddrPortFrom(ip, uint16(port)).String())
				// 副 UDP 端口同样加入候选：对端朝它发包才能打开我侧 NAT 的第二条映射。
				if aux := n.udpAuxPort.Load(); aux > 0 {
					out = append(out, netip.AddrPortFrom(ip, uint16(aux)).String())
				}
				continue
			}
			// IPv6：只上报全局单播地址。link-local/ULA 在节点之间不可路由，
			// 上报只会制造黑洞候选。没有启用 IPv6 辅助通道时也不上报。
			if n.udp6 == nil {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipn.IP)
			if !ok || !ip.Is6() || ip.Is4In6() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
				continue
			}
			out = append(out, netip.AddrPortFrom(ip, uint16(port)).String())
		}
	}
	// NAT-PMP/UPnP 映射出的公网端点：对端可直接回连，无需等待打洞。
	if mapped, ok := n.natMappings.Load().([]netip.AddrPort); ok {
		for _, ap := range mapped {
			if ap.IsValid() && !n.isExcludedIP(ap.Addr()) {
				out = append(out, ap.String())
			}
		}
	}
	return out
}

// endpointScore 给对端地址打优先级：同一局域网 > 其它私网 > 公网。
// 同一台机器可能同时从局域网地址和 NAT 回环的公网地址收到同一个对端的包。
// 若按「最后收到的地址」发送，数据就会在快路径和慢路径之间来回切换，
// 表现为时延抖动、乱序重传、吞吐掉到百兆的一小部分。
func (n *Node) endpointScore(ap netip.AddrPort) int {
	ip := ap.Addr()
	if ip.IsValid() {
		// 配置里显式声明的内网优先级最高：网卡自动发现会把 ZeroTier 的
		// 172.16.x 也算成"同网段"，导致真正走网关的 192.168.1.x 被冷落。
		for _, pfx := range n.lanNets {
			if pfx.Contains(ip) {
				return 4
			}
		}
	}
	if n.sameLAN(ip) {
		return 3
	}
	if ip.IsPrivate() {
		return 2
	}
	return 1
}

// 私网候选的"无回包降级"参数。
//
// 多个站点经常都在用 192.168.1.0/24：对端上报的 192.168.1.x 在本机看来
// 恰好"同网段"，静态分数 3/4，于是它长期霸占最高优先级；但该地址事实上
// 只在对端本地可达，我们发的每个包都进黑洞。表现为"有出包、零回包、
// 直连永远为否"。这里用 PONG / 真实数据作为双向可达证据：连续
// privProbeTimeout 秒只有出包没有回包，就把该私网候选降到 0 分，
// 让真正可达的公网地址（1 分）接管；冷却 privProbeCooldown 后重新给机会。
const (
	privProbeTimeout  = 6 * time.Second
	privProbeCooldown = 30 * time.Second
)

// candProbe 是单个候选地址的探测状态。
type candProbe struct {
	first  time.Time // 本轮观察窗口起点
	alive  time.Time // 最近一次收到该地址的 PONG / 真实数据
	down   time.Time // 降级截止时间，零值表示未降级
	logged bool      // 本轮降级是否已打过日志
}

// noteProbeLocked 记录"刚朝 ap 发过一次探测包"，并在连续无回包时降级。
// 调用方必须持有 n.mu 写锁。
func (n *Node) noteProbeLocked(p *Peer, ap netip.AddrPort, now time.Time) {
	// 公网候选本来就是最低分，降级没有意义（也不能降，否则无路可走）。
	if n.endpointScore(ap) < 2 {
		return
	}
	if p.candStat == nil {
		p.candStat = make(map[netip.AddrPort]*candProbe, 8)
	}
	c := p.candStat[ap]
	if c == nil {
		c = &candProbe{first: now}
		p.candStat[ap] = c
	}
	if !c.down.IsZero() {
		if now.Before(c.down) {
			return // 冷却中，等冷却结束再重新评估
		}
		// 冷却结束：开启新一轮观察窗口。
		c.down = time.Time{}
		c.first = now
	}
	if c.alive.After(c.first) {
		c.first = now // 窗口内有过回包，重新计时
	}
	if now.Sub(c.first) < privProbeTimeout {
		return
	}
	c.down = now.Add(privProbeCooldown)
	if !c.logged {
		c.logged = true
		n.log.Printf("与 %s 的私网候选 %s 连续 %s 无回包，临时降级 %s（优先走公网）",
			p.Name, ap, privProbeTimeout, privProbeCooldown)
	}
}

// noteAliveLocked 记录该地址确实回过包（PONG 或真实数据），清除降级标记。
// 调用方必须持有 n.mu 写锁。
func (n *Node) noteAliveLocked(p *Peer, ap netip.AddrPort, now time.Time) {
	c := p.candStat[ap]
	if c == nil {
		return
	}
	c.alive = now
	c.down = time.Time{}
	c.first = now
	c.logged = false
	// 只有被 PONG / 真实数据证明双向可达的地址才值得记忆。
	n.rememberDirect(p.ID, ap)
}

// scoreForLocked 是带降级的候选打分：已被判定为黑洞的私网候选返回 0，
// 低于任何公网地址（1 分），从而让位给公网路径。调用方必须持有 n.mu。
func (n *Node) scoreForLocked(p *Peer, ap netip.AddrPort, now time.Time) int {
	// 服务端确认的公网直连端点（端口未被 NAT 改写）优先级最高：
	// 它能被任意节点直接回连，无需打洞。给它 5 分（高于 lanNets 的 4），
	// 保证 PONG 一到就接管 active，而不是被同样高分但单向可达的私网地址
	// 长期霸占，造成"对方有公网 IP 却一直显示非直连"。
	if p.publicEP.IsValid() && ap == p.publicEP {
		return 5
	}
	s := n.endpointScore(ap)
	if s < 2 {
		return s
	}
	if c := p.candStat[ap]; c != nil && !c.down.IsZero() && now.Before(c.down) {
		return 0
	}
	return s
}

// sameLAN 判断地址是否属于本机某个网卡的网段。
// 注意：必须用缓存的网段列表，绝不能每包调用 net.Interfaces()——那是一次 netlink 全量枚举，
// 每包几十微秒，会把单线程转发路径直接打满。
func (n *Node) sameLAN(ip netip.Addr) bool {
	if ip.IsValid() {
		for _, pfx := range n.lanNets {
			if pfx.Contains(ip) {
				return true
			}
		}
	}
	v, _ := n.localNets.Load().([]*net.IPNet)
	for _, ipn := range v {
		if ipn.Contains(ip.AsSlice()) {
			return true
		}
	}
	return false
}

// refreshLocalNets 重新枚举本机网段（每 30 秒一次）。
func (n *Node) refreshLocalNets() {
	var out []*net.IPNet
	locals := make(map[netip.Addr]struct{})
	ifaces, err := net.Interfaces()
	if err != nil {
		return
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		if n.Cfg.Iface != "" && ifc.Name == n.Cfg.Iface {
			continue
		}
		// 虚拟网卡的网段绝不能进入 localNets：否则 sameLAN() 会把对端同网段
		// 的虚拟地址误判成"同一局域网"（优先级 3），压过真正可达的公网地址（1）。
		// 例如多台机器都装了 VMware，各自的 192.168.200.0/24 互相"认亲"，
		// 结果全部朝对方的 VMnet 地址发包，永远建不起直连。
		if isVirtualIface(ifc.Name) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				out = append(out, ipn)
				if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
					locals[ip.Unmap()] = struct{}{}
				}
			}
		}
	}
	n.localNets.Store(out)
	n.localAddrs.Store(locals)
}

// localNetsLoop 周期性刷新本机网段缓存。
func (n *Node) localNetsLoop() {
	n.refreshLocalNets()
	t := time.NewTicker(60 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-t.C:
			n.refreshLocalNets()
		}
	}
}

func (n *Node) isLocalIP(ip netip.Addr) bool {
	if ip.IsLoopback() {
		return true
	}
	m, _ := n.localAddrs.Load().(map[netip.Addr]struct{})
	_, ok := m[ip.Unmap()]
	return ok
}

// isVirtualIP 判断地址是否落在 lynet 虚拟网段内。
// 虚拟网段地址是隧道内部地址，绝不能作为 UDP 打洞候选：
// 发往它的 UDP 包会被系统路由回本机 Wintun 网卡，又被 TUN 读循环
// 重新封装发出，形成自激环路（表现为刚启动就持续数百 Mbps 上传，
// 而用户并没有任何实际流量）。
func (n *Node) isVirtualIP(ip netip.Addr) bool {
	if !ip.IsValid() || !ip.Is4() {
		return false
	}
	pfx, ok := n.tunnelPrefix.Load().(netip.Prefix)
	return ok && pfx.Contains(ip)
}

// isExcludedIP 判断地址是否落在用户配置的排除网段（第三方 overlay/容器网络）。
// 与 isVirtualIP 的区别：后者只管 lynet 自己的虚拟网段，前者管 ZeroTier、
// Docker、WSL 等"借道"的网络——它们的地址在对方隧道内可达，但从公网不可达，
// 一旦作为打洞候选就会形成隧道套隧道的流量环路。
func (n *Node) isExcludedIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	for _, pfx := range n.excludeNets {
		if pfx.Contains(ip) {
			return true
		}
	}
	return false
}

// udpWrite 是所有节点间 UDP 发包的唯一出口。
// 硬性禁止把任何节点间封包发往虚拟网段地址：这类包会被系统路由回
// 本机 Wintun 网卡，被 TUN 读循环再次封装发送，形成自激环路，
// 在极短时间内把上行带宽打满（实测 600~700Mbps，且无任何业务流量）。
// 通信对端永远在物理网络上，虚拟 IP 只能出现在被封装的 IP 载荷里。
func (n *Node) udpWrite(pkt []byte, dst netip.AddrPort) error {
	if n.isVirtualIP(dst.Addr()) || n.isExcludedIP(dst.Addr()) {
		n.virtualDrop.Add(1)
		if n.virtualDrop.Load() <= 3 {
			n.log.Printf("已拦截发往虚拟/overlay 网段的隧道封包（%s），避免自激环路；若持续出现说明本机或对端装了 ZeroTier/Docker 等 overlay 网络", dst)
		}
		return nil
	}
	// IPv6 目标走辅助 socket；IPv4 目标（含 v4-mapped）走主 socket。
	conn := n.udp
	if dst.Addr().Is6() && !dst.Addr().Is4In6() && n.udp6 != nil {
		conn = n.udp6
	} else if dst.Addr().Is4In6() {
		dst = netip.AddrPortFrom(dst.Addr().Unmap(), dst.Port())
	}
	_, err := conn.WriteToUDPAddrPort(pkt, dst)
	if err != nil {
		n.sendDrop.Add(1)
	} else {
		n.txPkts.Add(1)
	}
	return err
}

// udpWriteMulti 把同一个 pkt 发给多个候选地址，是"一包多目标"发散场景的
// 批量出口。它完整复用 udpWrite 的虚拟/overlay 网段过滤与 IPv6 socket 选择
// 逻辑：IPv4 目标用一次 sendmmsg 批量发出，IPv6 目标逐个走原路径
// （IPv6 候选通常只有一两个，逐包开销可忽略）。
// 不改变包内容与发送顺序，仅合并系统调用；非 linux/amd64 平台自动退化为
// 逐包发送。注意：打洞循环（punchLoop 等）不经过这里，时序完全不受影响。
func (n *Node) udpWriteMulti(pkt []byte, dsts []netip.AddrPort) error {
	if len(dsts) == 0 {
		return nil
	}
	v4 := make([]netip.AddrPort, 0, len(dsts))
	var lastErr error
	for _, d := range dsts {
		if n.isVirtualIP(d.Addr()) || n.isExcludedIP(d.Addr()) {
			n.virtualDrop.Add(1)
			if n.virtualDrop.Load() <= 3 {
				n.log.Printf("已拦截发往虚拟/overlay 网段的隧道封包（%s），避免自激环路；若持续出现说明本机或对端装了 ZeroTier/Docker 等 overlay 网络", d)
			}
			continue
		}
		if d.Addr().Is6() && !d.Addr().Is4In6() && n.udp6 != nil {
			// IPv6 走辅助 socket，逐个发送（候选数量极少）。
			if _, err := n.udp6.WriteToUDPAddrPort(pkt, d); err != nil {
				n.sendDrop.Add(1)
				lastErr = err
			} else {
				n.txPkts.Add(1)
			}
			continue
		}
		if d.Addr().Is4In6() {
			d = netip.AddrPortFrom(d.Addr().Unmap(), d.Port())
		}
		v4 = append(v4, d)
	}
	if len(v4) > 0 {
		sent, err := writeUDPBatch(n.udp, pkt, v4)
		n.txPkts.Add(uint64(sent))
		if err != nil {
			n.sendDrop.Add(1)
			lastErr = err
		}
	}
	return lastErr
}

// ---------------------------------------------------------------- 后台循环

func (n *Node) syncLoop() {
	interval := 10 * time.Second
	first := true
	if err := n.sync(); err != nil {
		n.log.Printf("同步服务器失败: %v", err)
		n.setErr(err.Error())
		n.syncFails.Add(1)
		n.maybeDiscover()
	} else {
		n.serverOK.Store(true)
		n.syncFails.Store(0)
		n.lastSync.Store(time.Now().Unix())
		n.setErr("")
		// 首次同步刚拿到 peers，立刻报到并打一轮洞，不等各自 ticker。
		if first {
			first = false
			n.sendServerReg()
			n.punchAll()
		}
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-t.C:
			if err := n.sync(); err != nil {
				if n.serverOK.Swap(false) {
					n.log.Printf("与服务器连接中断: %v", err)
				}
				n.setErr(err.Error())
				n.syncFails.Add(1)
				if n.syncFails.Load() >= 3 {
					n.maybeDiscover()
				}
			} else {
				if !n.serverOK.Swap(true) {
					n.log.Printf("与服务器连接恢复")
				}
				n.syncFails.Store(0)
				n.lastSync.Store(time.Now().Unix())
				n.setErr("")
			}
		}
	}
}

func (n *Node) udpRegLoop() {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-t.C:
			n.sendServerReg()
		}
	}
}

// rendezvousLoop 在服务端下发的全局会合时隙对所有节点做一次强突发打洞。
// 所有在线节点对齐到同一批时刻同时发包，相当于 ZeroTier 的 rendezvous：
// 对称 NAT / CGNAT 下双方几乎同时打开出站映射，命中窗口大幅提高。
// 服务端时钟作为共同基准（resp.Now/RendezvousAt 均为 Unix 秒），客户端
// 本地时钟只需秒级精度即可对齐。
func (n *Node) rendezvousLoop() {
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-t.C:
			at := n.rendezvousAt.Load()
			if at <= 0 {
				continue
			}
			now := n.serverNow() // 用服务端时钟比对，避免本机时钟偏差导致会合错位
			// 到达（或刚刚错过）会合时隙，且这个时隙还没执行过。
			if now < at || n.lastRendez.Load() == at {
				continue
			}
			n.lastRendez.Store(at)
			n.punchRendezvous()
			n.punchDirected(at)
		}
	}
}

// punchRendezvous 对所有尚未直连的节点做一次定向突发：连续多轮向全部候选
// 发包，与对端在同一时隙的动作叠加，撞开 NAT 过滤规则。
func (n *Node) punchRendezvous() {
	n.mu.RLock()
	peers := make([]*Peer, 0, len(n.peers))
	for _, p := range n.peers {
		if !p.hasActive {
			peers = append(peers, p)
		}
	}
	n.mu.RUnlock()
	if len(peers) == 0 {
		return
	}
	caps := []string{proto.KeepFastToken}
	if n.Cfg.RawMode {
		caps = append(caps, proto.KeepRawToken)
	}
	keep := proto.EncodeKeep(append(n.localEndpoints(), caps...))
	for _, p := range peers {
		sess, err := n.session(p)
		if err != nil {
			continue
		}
		pkt, err := n.sealFor(p, sess, proto.TypePunch, append([]byte{proto.InnerKeep}, keep...), nil)
		if err != nil {
			continue
		}
		ping := make([]byte, 9)
		ping[0] = proto.InnerPing
		binaryPutU64(ping[1:], uint64(time.Now().UnixNano()))
		px, err := n.sealFor(p, sess, proto.TypeData, ping, nil)
		if err != nil {
			continue
		}
		n.mu.RLock()
		cands := append([]netip.AddrPort(nil), p.candidates...)
		n.mu.RUnlock()
		// 先用 4 字节小包打开 NAT/状态防火墙，再发真正的加密探测包。
		for _, c := range cands {
			n.wakeNAT(c)
		}
		for i := 0; i < 4; i++ {
			for _, c := range cands {
				_ = n.udpWriteHole(pkt, c)
				_ = n.udpWriteHole(px, c)
			}
			select {
			case <-n.stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
}

// punchDirected 在会合时隙对服务端指定的"互相想连"节点做定向突发打洞。
// 与 punchRendezvous 的区别：这里用服务端刚观测到的实时公网地址（hint.Endpoints），
// 而不是本地可能过时/被 overlay 过滤掉的候选，且只针对确实连不上的对端。
// 双方在同一 at 时刻收到指向彼此的 hint，同时发包即可撞开对称 NAT 的过滤规则。
func (n *Node) punchDirected(at int64) {
	raw := n.punchHints.Load()
	if raw == nil {
		return
	}
	hints, _ := raw.([]model.PunchHint)
	if len(hints) == 0 {
		return
	}
	// 同一 at 只打一次：sync 立即调用与会合循环调用会传入相同的 at。
	if at > 0 && n.lastDirectedAt.Swap(at) == at {
		return
	}
	caps := []string{proto.KeepFastToken}
	if n.Cfg.RawMode {
		caps = append(caps, proto.KeepRawToken)
	}
	keep := proto.EncodeKeep(append(n.localEndpoints(), caps...))
	for _, h := range hints {
		if h.At != at || len(h.Endpoints) == 0 {
			continue
		}
		idBytes, err := hex.DecodeString(h.TargetID)
		if err != nil || len(idBytes) != 8 {
			continue
		}
		var id [8]byte
		copy(id[:], idBytes)
		n.mu.RLock()
		p := n.peers[id]
		n.mu.RUnlock()
		if p == nil || p.hasActive {
			continue // 已直连则无需定向打洞
		}
		sess, err := n.session(p)
		if err != nil {
			continue
		}
		pkt, err := n.sealFor(p, sess, proto.TypePunch, append([]byte{proto.InnerKeep}, keep...), nil)
		if err != nil {
			continue
		}
		ping := make([]byte, 9)
		ping[0] = proto.InnerPing
		binaryPutU64(ping[1:], uint64(time.Now().UnixNano()))
		px, err := n.sealFor(p, sess, proto.TypeData, ping, nil)
		if err != nil {
			continue
		}
		// 服务端下发的地址也要过一遍 exclusion，防止把 overlay 地址当公网端点。
		// 同时限制数量：服务端每个观测地址展开 ±8 共 17 个候选，再叠加 prflx
		// 与 v4/v6 多个来源可能达到数十个。地址数 × 轮次 × 每轮包数是发包量的
		// 乘积，必须两头都卡。h.Endpoints 顺序为 exact,+1,-1,...，取前 N 个
		// 即保留最可能的端口。
		const maxDirectedEPS = 24
		var eps []netip.AddrPort
		for _, e := range h.Endpoints {
			if len(eps) >= maxDirectedEPS {
				break
			}
			ap, err := netip.ParseAddrPort(e)
			if err != nil || !ap.IsValid() || ap.Port() == 0 {
				continue
			}
			if n.isExcludedIP(ap.Addr()) || n.isVirtualIP(ap.Addr()) {
				continue
			}
			eps = append(eps, ap)
		}
		if len(eps) == 0 {
			continue
		}
		// 分散的短窗口而非长轰击：双方 sync 相位、会合 ticker 相位都不同，
		// 需要几轮覆盖相位差。但轮次过多会把收发比推到 15:1，海量无效包反而
		// 冲垮 NAT 映射窗口，让固定公网 IP 的对端回包进不来（表现为有公网 IP
		// 却长期显示非直连）。4 轮 × 200ms = 800ms 覆盖相位差，配合收敛后的
		// 候选数，发包量较原先（129 地址 × 15 轮）下降约 95%。
		const rounds = 4
		// 会合时隙先用垃圾包同时打开主/副端口的 NAT 映射。
		for _, ep := range eps {
			n.wakeNAT(ep)
		}
		for i := 0; i < rounds; i++ {
			for _, ep := range eps {
				_ = n.udpWriteHole(pkt, ep)
				_ = n.udpWriteHole(px, ep)
			}
			select {
			case <-n.stop:
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
		n.log.Printf("定向打洞 %s：向服务端下发地址 %v 持续 %d 轮", p.Name, eps, rounds)
	}
}

func (n *Node) sendServerReg() {
	tok, _ := n.token.Load().(string)
	if tok == "" {
		return
	}
	buf := make([]byte, 0, 32)
	buf = append(buf, 'L', 'Y', 'S', 1)
	buf = append(buf, n.ID[:]...)
	buf = append(buf, tok...)
	sa, _ := n.serverUDP.Load().(netip.AddrPort)
	if !sa.IsValid() {
		return
	}
	_, _ = n.udp.WriteToUDPAddrPort(buf, sa)
	// 副端口也向服务器报到：服务端观测到的第二个映射会随 PeerInfo.Endpoints
	// 下发给所有对端，让它们同时掌握两条可撞的入口。
	if n.udpAux != nil {
		_, _ = n.udpAux.WriteToUDPAddrPort(buf, sa)
	}
	// IPv6 地址通过 SyncReq.LocalEndpoints 上报（见 localEndpoints），
	// 由服务端下发给对端作为直连候选；服务端报到仍走 IPv4，避免地址族错配。
}

func (n *Node) readLoop() {
	n.readLoopOn(n.udp)
}

// readLoop6 处理 IPv6 辅助通道收包。与 IPv4 主路径相互独立。
func (n *Node) readLoop6() {
	if n.udp6 != nil {
		n.readLoopOn(n.udp6)
	}
}

// readLoopAux 处理随机副 UDP 端口的收包。与主端口共用完全相同的包处理逻辑。
func (n *Node) readLoopAux() {
	if n.udpAux != nil {
		n.readLoopOn(n.udpAux)
	}
}

// readLoopOn 从给定 UDP socket 读包并处理，v4/v6 两个通道共用。
// 在 linux/amd64 上由 readUDPLoop 用 recvmmsg 批量读取，其它平台逐包读取；
// 包分类、统计、加解密逻辑对两者完全一致（见 handleUDPPacket）。
func (n *Node) readLoopOn(conn *net.UDPConn) {
	// Use the default scheduler; thread pinning/priority tuning is disabled.
	r := &nodeReader{Node: n, decBuf: make([]byte, 0, 2048), fastPeer: make(map[netip.AddrPort]*Peer, 16)}
	readUDPLoop(conn, n.stop,
		func(err error) {
			n.log.Printf("UDP 读取错误: %v", err)
			time.Sleep(200 * time.Millisecond)
		},
		func(pkt []byte, addr netip.AddrPort) {
			r.handleUDPPacket(pkt, addr)
		},
	)
}

// handleUDPPacket 处理单个 UDP 报文，是 v4/v6、批量/逐包路径唯一的分派入口。
// pkt 仅在本次回调期间有效：所有处理（含写 TUN）都在返回前同步完成，
// 因此批量读取的缓冲可以在下一批安全复用，无需逐包复制。
func (r *nodeReader) handleUDPPacket(pkt []byte, addr netip.AddrPort) {
	// NAT-PMP 应答由网关回到主 UDP 端口，先交给端口映射协程，不能当隧道包。
	if r.consumeNATResponse(pkt, addr) {
		return
	}
	rn := len(pkt)
	if rn < 4 {
		return
	}
	if pkt[0] == 'L' && pkt[1] == 'Y' && pkt[2] == 'S' {
		r.handleServerPacket(pkt, addr)
		return
	}
	if pkt[0] == proto.RelayDown0 && pkt[1] == proto.RelayDown1 && pkt[2] == proto.RelayDown2 && pkt[3] == proto.RelayEnvVer && rn > proto.RelayDownHeadLen {
		// Downstream server-relay frame: 'L' 'Y' 'F' 1 | origin(8) | LY frame.
		// It is delivered by the server, not by the origin directly, so it
		// must not update the origin's direct-path candidates or active route.
		var origin [8]byte
		copy(origin[:], pkt[4:12])
		r.handleServerRelayFrame(origin, pkt[12:rn])
		return
	}
	if pkt[0] == proto.Magic0 && pkt[1] == proto.Magic1 && pkt[2] == proto.Version {
		r.rxPkts.Add(1)
		// 同步处理完成后才复用缓冲，不必再为每个报文复制一份。
		r.handlePeerPacket(pkt, addr)
	} else if rn >= proto.FastHeaderLen+1 {
		// 高速/明文报文头部特征不同，交给会话认证判定。
		r.rxPkts.Add(1)
		r.handlePeerPacket(pkt, addr)
	}
}

func (n *Node) handleServerPacket(pkt []byte, addr netip.AddrPort) {
	if len(pkt) < 4 {
		return
	}
	switch pkt[3] {
	case 2: // 服务端确认，回带观测到的公网地址
		if len(pkt) > 4 {
			n.log.Printf("UDP 通路正常，服务器观测到本端地址 %s", string(pkt[4:]))
		}
	}
}

func (n *Node) session(p *Peer) (*proto.Session, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if p.sess != nil {
		return p.sess, nil
	}
	s, err := proto.NewSession(n.priv, p.Pub, n.ID, p.ID)
	if err != nil {
		return nil, err
	}
	p.sess = s
	return s, nil
}

// sealFor 按协商结果选择封包方式：明文 > 头部认证 > 全加密。
// 明文只在双方都声明 raw=1 时启用，老节点会继续走原来的加密路径。
func (n *Node) sealFor(p *Peer, sess *proto.Session, typ byte, inner []byte, buf []byte) ([]byte, error) {
	n.mu.RLock()
	rawOK, fastOK := p.rawOK, p.fastOK
	n.mu.RUnlock()
	if n.Cfg.RawMode && rawOK {
		n.txRaw.Add(1)
		return sess.SealRawInto(buf[:0], n.ID, p.ID, inner), nil
	}
	if n.Cfg.FastMode && fastOK && typ == proto.TypeData && len(inner) > 20 && inner[0] == proto.InnerIP {
		n.txFast.Add(1)
		return sess.SealFastInto(buf[:0], n.ID, p.ID, inner)
	}
	n.txFull.Add(1)
	return sess.SealInto(buf[:0], typ, n.ID, p.ID, inner)
}

// sendInner applies administrator-configured relays to real data frames.
// Punch/keep/ping probes always stay direct so hole punching is never masked.
func (n *Node) sendInner(p *Peer, typ byte, inner []byte) error {
	if typ == proto.TypeData && len(inner) > 0 && inner[0] == proto.InnerIP {
		if via, ok := n.relayFor(p.ID); ok {
			if via == serverRelayID {
				return n.sendViaServer(p, inner)
			}
			if rp := n.peerByID(via); rp != nil && rp != p {
				return n.sendInnerDirect(rp, proto.TypeData, proto.EncodeRelayRequest(p.ID, n.ID, inner))
			}
		}
	}
	return n.sendInnerDirect(p, typ, inner)
}

// sendViaServer encapsulates a real data frame for server relaying. The frame
// is sealed with the normal end-to-end session to the target (so neither the
// server nor any observer can read it), then wrapped in a cleartext 'L' 'Y' 'R'
// envelope carrying the target, origin and auth token, and sent to the server
// UDP port. The server forwards it unchanged to the target's observed address.
func (n *Node) sendViaServer(p *Peer, inner []byte) error {
	saddr, ok := n.serverUDP.Load().(netip.AddrPort)
	if !ok || !saddr.IsValid() {
		return fmt.Errorf("lynet: 服务器中继地址不可用")
	}
	token, _ := n.token.Load().(string)
	if token == "" {
		return fmt.Errorf("lynet: 服务器中继缺少令牌")
	}
	n.mu.RLock()
	sess := p.sess
	n.mu.RUnlock()
	if sess == nil {
		var err error
		if sess, err = n.session(p); err != nil {
			return err
		}
	}
	// Always use the standard full-encryption frame for relaying, even if the
	// peers once negotiated fast/raw mode on a now-broken direct path. This keeps
	// all three clients interoperable and avoids sending plaintext via raw mode.
	// The target opens it with the same session via proto.OpenInto.
	frame, err := sess.SealInto(nil, proto.TypeData, n.ID, p.ID, inner)
	if err != nil {
		return err
	}
	tok := []byte(token)
	if len(tok) > 255 {
		tok = tok[:255]
	}
	env := make([]byte, 0, proto.RelayUpHeadLen+len(tok)+len(frame))
	env = append(env, proto.RelayUp0, proto.RelayUp1, proto.RelayUp2, proto.RelayEnvVer)
	env = append(env, p.ID[:]...)
	env = append(env, n.ID[:]...)
	env = append(env, byte(len(tok)))
	env = append(env, tok...)
	env = append(env, frame...)
	return n.udpWrite(env, saddr)
}

// sendInnerDirect is the raw send path without relay routing.
func (n *Node) sendInnerDirect(p *Peer, typ byte, inner []byte) error {
	n.mu.RLock()
	sess := p.sess
	active := p.active
	has := p.hasActive
	// active 长时间没有回包说明这条路径是黑洞（同 NAT 下服务端下发的私网
	// local 地址可能跨网段不可达）。此时必须向所有候选发散，否则数据全发进
	// 黑洞，对端收不到、也就永远没有回包来纠正。
	stale := has && time.Since(time.Unix(0, p.activeSeen.Load())) > 3*time.Second
	n.mu.RUnlock()
	if sess == nil {
		var err error
		if sess, err = n.session(p); err != nil {
			return err
		}
	}
	if has && !stale {
		buf := n.txPool.Get().([]byte)
		pkt, err := n.sealFor(p, sess, typ, inner, buf)
		if err != nil {
			n.txPool.Put(buf[:0])
			return err
		}
		err = n.udpWrite(pkt, active)
		// 报文已在 WriteToUDPAddrPort 中复制进内核，可以立刻回收缓冲
		if cap(pkt) <= 64<<10 {
			n.txPool.Put(pkt[:0])
		} else {
			n.txPool.Put(buf[:0])
		}
		if err == nil && !n.isVirtualIP(active.Addr()) {
			// 单向上传时本端几乎收不到对端数据，只有发出去的包能证明链路还活着。
			// 用原子时间戳，避免每包抢全局锁。
			p.lastSend.Store(time.Now().UnixNano())
		}
		return err
	}
	// 未直连或活跃地址失效：向所有候选地址发，用于 NAT 同时打洞 / 绕开黑洞路径。
	// 只有这条慢路径才需要候选快照；快路径不再为每个数据包复制切片。
	n.mu.RLock()
	cands := append([]netip.AddrPort(nil), p.candidates...)
	n.mu.RUnlock()
	pkt, err := n.sealFor(p, sess, typ, inner, nil)
	if err != nil {
		return err
	}
	_ = n.udpWriteMulti(pkt, cands)
	if len(inner) <= 512 {
		return nil
	}
	return fmt.Errorf("lynet: 与 %s 尚未建立直连", p.Name)
}

// punchBurst 在学到新的会合地址后立刻做一次短突发打洞。
// 对端也在同一时刻被服务端提示，双向同时发包才能撞开 NAT 的过滤规则。
func (n *Node) punchBurst(p *Peer) {
	n.mu.RLock()
	sess := p.sess
	cands := append([]netip.AddrPort(nil), p.candidates...)
	active, has := p.active, p.hasActive
	n.mu.RUnlock()
	if sess == nil {
		var err error
		if sess, err = n.session(p); err != nil {
			return
		}
	}
	keep := proto.EncodeKeep(n.localEndpoints())
	pkt, err := n.sealFor(p, sess, proto.TypePunch, append([]byte{proto.InnerKeep}, keep...), nil)
	if err != nil {
		return
	}
	ping := make([]byte, 9)
	ping[0] = proto.InnerPing
	binaryPutU64(ping[1:], uint64(time.Now().UnixNano()))
	px, err := n.sealFor(p, sess, proto.TypeData, ping, nil)
	if err != nil {
		return
	}
	for _, c := range cands {
		n.wakeNAT(c)
	}
	for i := 0; i < 3; i++ {
		for _, c := range cands {
			_ = n.udpWriteHole(pkt, c)
			_ = n.udpWriteHole(px, c)
		}
		if has && active.IsValid() {
			_ = n.udpWriteHole(pkt, active)
		}
		select {
		case <-n.stop:
			return
		case <-time.After(120 * time.Millisecond):
		}
	}
}

// handleServerRelayFrame processes a downstream frame delivered by the server.
// The payload is a normal end-to-end encrypted LY frame from origin. We open it
// with origin's session, learn a reverse relay route, and dispatch the inner
// payload — but we deliberately skip all direct-path bookkeeping (candidates,
// active address, confirmedRx), because the source of truth here is the server,
// not a direct connection to origin.
func (n *nodeReader) handleServerRelayFrame(origin [8]byte, pkt []byte) {
	if origin == n.ID || len(pkt) < proto.RawHeaderLen+1 {
		return
	}
	// 去重：同一帧可能同时经 UDP 直发快路径和回源拉取通道到达。用帧内容
	// 指纹在短时间窗口内去重，避免重复写入 TUN（重复 ICMP/TCP 包有害）。
	if !n.markRelayFrameSeen(pkt) {
		return
	}
	p := n.peerByID(origin)
	if p == nil {
		return
	}
	sess, err := n.session(p)
	if err != nil {
		return
	}
	_, inner, err := proto.OpenInto(n.decBuf[:0], pkt, sess)
	if err != nil {
		return
	}
	// Remember that origin is reachable via the server so our replies go through
	// it too. This route applies only until a confirmed direct path takes over.
	n.noteRelayVia(origin, serverRelayID)
	n.handleInnerPayload(p, inner, netip.AddrPort{})
}

func (n *nodeReader) handlePeerPacket(pkt []byte, addr netip.AddrPort) {
	// 无效/未指定的源地址绝不能成为 active 路径。回源中继帧解封后若被误送到
	// 这里（addr 为空），曾导致 "建立 UDP 直连: invalid AddrPort"：hasActive
	// 被置位但地址不可用，relayFor 误判为直连、跳过服务器中继，包全进黑洞。
	if !addr.IsValid() || !addr.Addr().IsValid() || addr.Port() == 0 || addr.Addr().IsUnspecified() {
		return
	}
	// 源地址落在虚拟网段内，说明这是隧道自身报文被路由回来的产物，
	// 不可能是真实对端的物理地址。丢弃可防止它污染活跃路径与候选列表。
	if n.isVirtualIP(addr.Addr()) || n.isExcludedIP(addr.Addr()) {
		return
	}
	// 报文长度守卫必须早于任何头部读取：4 字节的 LY 01 包曾让掩码头循环
	// 越界 panic，任何能到达 UDP 端口的人都能远程打死进程。
	if len(pkt) < proto.RawHeaderLen+1 {
		return
	}
	if pkt[0] != proto.Magic0 || pkt[1] != proto.Magic1 || pkt[2] != proto.Version {
		// 高速报文的头部被会话掩码隐藏，至少要容纳完整认证头。
		if len(pkt) < proto.FastHeaderLen+1 {
			return
		}
	} else if pkt[3] != proto.TypeRaw && len(pkt) < proto.HeaderLen+16 {
		return
	}
	sid, ok := proto.SenderID(pkt)
	var p *Peer
	var sess *proto.Session
	if ok {
		n.mu.RLock()
		p = n.peers[sid]
		if p != nil {
			sess = p.sess
		}
		n.mu.RUnlock()
	}
	if sess == nil {
		// 高速报文没有明文节点 ID：先按来源地址猜上次认证成功的对端。
		// 这里只减少无效的 AEAD 次数，认证本身一次都不省；猜错立刻清缓存
		// 并回退下面的全量遍历，行为与优化前完全一致。
		if addr.IsValid() {
			if cp := n.fastPeer[addr]; cp != nil && cp.sess != nil {
				mask := cp.sess.HeaderMask()
				var header [20]byte
				for i := range header {
					header[i] = pkt[i] ^ mask[i]
				}
				if cp.sess.AuthFast(pkt, header[:]) == nil {
					p, sess = cp, cp.sess
				} else {
					delete(n.fastPeer, addr)
				}
			}
		}
		if p == nil {
			// 回退：遍历候选会话，通过 16 字节认证标签识别。
			n.mu.RLock()
			for _, cand := range n.peers {
				if cand.sess == nil {
					continue
				}
				mask := cand.sess.HeaderMask()
				var header [20]byte
				for i := range header {
					header[i] = pkt[i] ^ mask[i]
				}
				if cand.sess.AuthFast(pkt, header[:]) == nil {
					p, sess = cand, cand.sess
					break
				}
			}
			n.mu.RUnlock()
			if p != nil && addr.IsValid() && len(n.fastPeer) < 1024 {
				n.fastPeer[addr] = p
			}
		}
	}
	if p == nil {
		return
	}
	if sess == nil {
		var err error
		sess, err = n.session(p)
		if err != nil {
			return
		}
	}
	typ, inner, err := proto.OpenInto(n.decBuf[:0], pkt, sess)
	if err != nil {
		return
	}
	switch typ {
	case proto.TypeRaw:
		n.rxRaw.Add(1)
	case proto.TypeFast:
		n.rxFast.Add(1)
	default:
		n.rxFull.Add(1)
	}
	n.notePrflx(p.ID, addr)
	if typ != proto.TypeFast && typ != proto.TypeRaw {
		// 高速/明文分支返回的 inner 直接指向读缓冲，不能让它变成 decBuf，
		// 否则下一次全加密解包的 dst 会与密文重叠导致数据损坏。
		n.decBuf = inner[:0]
	}
	now := time.Now()
	nowNano := now.UnixNano()
	// 只记录公网来源端口：私网来源端口是对端本地监听端口，用它当对称
	// NAT 的预测基线会指向错误区间（7773~7805 而不是 NAT 映射端口）。
	if port := addr.Port(); port != 0 && !addr.Addr().IsPrivate() {
		p.lastPort.Store(uint32(port))
	}
	{
		isKeep := len(inner) > 0 && inner[0] == proto.InnerKeep
		isPong := len(inner) > 0 && inner[0] == proto.InnerPong
		isPing := len(inner) > 0 && inner[0] == proto.InnerPing
		// PUNCH/KEEP/PING 都是对端单方面发出的探测包，只证明"它→我"单向可达，
		// 不能证明"我→它"通。旧逻辑把 PING 当普通数据包：对端每 2 秒向全部候选
		// 发 PING，收到后按静态分数把 active 切到私网/历史地址；该地址单向可达时
		// ACK 全发进黑洞、TCP 掉到几十 KB/s，几秒后才切回，形成"降速→慢慢恢复"
		// 循环。现在只有 PONG（我主动探测的回包，双向铁证）和真实数据包能接管
		// active，探测包只加入候选列表。
		isCtl := typ == proto.TypePunch || isKeep || isPing
		if !isCtl || isPong {
			p.confirmedRx.Store(nowNano)
		}
		// 快路径：绝大多数数据来自当前活跃地址，不需要拿 n.mu，也不打分。
		act, _ := p.activeFast.Load().(netip.AddrPort)
		if !isCtl && act.IsValid() && act == addr {
			p.activeSeen.Store(nowNano)
			p.lastRecv.Store(nowNano)
		} else {
			n.mu.Lock()
			// 对方从新的源端口回连（打洞 / peer-reflexive 地址），把它加入候选。
			if isCtl {
				n.addCandidateLocked(p, addr)
			}
			// PONG 与真实数据都能证明"我发出去、它回了"，用于清除无回包降级。
			// 必须放在打分之前：刚恢复的地址要立刻拿回原本的优先级。
			if !isCtl || isPong {
				n.noteAliveLocked(p, addr, now)
			}
			prev := p.active
			prevHad := p.hasActive
			switchTo := false
			switch {
			case !p.hasActive:
				// 只有真实数据或 PONG 才建立 active，避免单向探测包锁定路径。
				switchTo = !isCtl || isPong
			case addr == p.active:
				// PONG / Keep 也必须刷新活跃计时：否则空闲 3 秒后 sendInner
				// 会把健康路径当黑洞，持续向全部候选发散。
				if !isCtl || isPong || isKeep {
					p.activeSeen.Store(nowNano)
				}
				// 只有证明双向可达的 PONG / 真实数据才清除降级标记。
				if !isCtl || isPong {
					n.noteAliveLocked(p, addr, now)
				}
			case isPong:
				// PONG 证明双向可达，但不能让随机扫描命中的一次性映射
				// 无条件顶替健康且分数更高的路径。
				stale := now.Sub(time.Unix(0, p.activeSeen.Load())) > 3*time.Second
				switchTo = stale || n.scoreForLocked(p, addr, now) > p.activeScore
			case isCtl:
				// 探测包不接管 active，只入候选表
			case now.Sub(time.Unix(0, p.activeSeen.Load())) > 3*time.Second:
				// 当前 active 超过 3 秒没有真正回包说明是黑洞，无条件切到
				// 实际回包的地址，哪怕它分数更低。
				switchTo = true
			default:
				// 当前路径健康时，更优地址才允许接管，避免来回抖动。
				// 打分只在冷路径且确实需要比较时做，不再每包遍历网段缓存。
				switchTo = n.scoreForLocked(p, addr, now) > p.activeScore
			}
			if switchTo {
				p.active = addr
				p.activeScore = n.scoreForLocked(p, addr, now)
				p.hasActive = true
				p.activeSeen.Store(nowNano)
				p.activeFast.Store(addr)
			}
			if (!prevHad || prev != p.active) && now.Sub(time.Unix(0, p.lastSwLog.Load())) > 30*time.Second {
				p.lastSwLog.Store(nowNano)
				n.log.Printf("与 %s (%s) 建立 UDP 直连: %s", p.Name, p.IDString(), p.active)
			}
			p.lastRecv.Store(nowNano)
			n.mu.Unlock()
		}
	}
	if len(inner) == 0 {
		return
	}
	if inner[0] == proto.InnerRelay {
		n.handleRelayInner(p, inner, addr)
		return
	}
	n.handleInnerPayload(p, inner, addr)
}

// handleRelayInner processes a relay envelope. Request packets are forwarded
// to the final target; forward packets teach the receiver a reverse route.
func (n *Node) handleRelayInner(from *Peer, inner []byte, addr netip.AddrPort) {
	mode, target, origin, payload, ok := proto.DecodeRelay(inner)
	if !ok || len(payload) == 0 {
		return
	}
	switch mode {
	case proto.RelayRequest:
		// The outer header is authenticated by the session with 'from', so the
		// claimed origin must match it. This blocks spoofed relay envelopes.
		if origin != from.ID {
			return
		}
		if target == n.ID {
			n.noteRelayVia(origin, from.ID)
			n.handleInnerPayload(from, payload, addr)
			return
		}
		tp := n.peerByID(target)
		if tp == nil || tp.ID == from.ID {
			return
		}
		n.mu.RLock()
		online := tp.online
		n.mu.RUnlock()
		if !online {
			return
		}
		// Send directly to the target: applying relay routing here would create
		// a forwarding loop when the target also has a configured relay.
		_ = n.sendInnerDirect(tp, proto.TypeData, proto.EncodeRelayForward(origin, payload))
	case proto.RelayForward:
		if origin == n.ID || origin == from.ID {
			return
		}
		n.noteRelayVia(origin, from.ID)
		n.handleInnerPayload(from, payload, addr)
	}
}

// handleInnerPayload dispatches the original inner frame.
func (n *Node) handleInnerPayload(p *Peer, inner []byte, addr netip.AddrPort) {
	switch inner[0] {
	case proto.InnerIP:
		// 入口也要过滤：其它节点若未升级，仍可能把底层 VPN 的控制包发进来。
		if !n.blockedIPv4(inner[1:]) {
			n.writeTUN(inner[1:])
		}
	case proto.InnerPing:
		if len(inner) >= 9 {
			reply := make([]byte, 9)
			reply[0] = proto.InnerPong
			copy(reply[1:], inner[1:9])
			// 回到**来源地址**：端口扫描/对称 NAT 打洞只有这样才能收到确认。
			_ = n.replyTo(p, addr, reply)
		}
	case proto.InnerPong:
		if len(inner) >= 9 {
			ts := int64(binaryU64(inner[1:9]))
			if ts > 0 {
				rtt := time.Since(time.Unix(0, ts))
				n.mu.Lock()
				p.rtt = rtt
				n.mu.Unlock()
			}
		}
	case proto.InnerKeep:
		fast, raw := false, false
		for _, s := range proto.DecodeKeep(inner[1:]) {
			if s == proto.KeepFastToken {
				fast = true
				continue
			}
			if s == proto.KeepRawToken {
				raw = true
				continue
			}
			if ap, err := netip.ParseAddrPort(s); err == nil {
				n.mu.Lock()
				n.addCandidateLocked(p, ap)
				n.mu.Unlock()
			}
		}
		if fast || raw {
			n.mu.Lock()
			if fast && !p.fastOK {
				p.fastOK = true
			}
			if raw && !p.rawOK && n.Cfg.RawMode {
				p.rawOK = true
				n.log.Printf("与 %s 协商启用明文传输（完全放弃加密与认证）", p.Name)
			}
			n.mu.Unlock()
		}
	}
}

func (n *Node) writeTUN(pkt []byte) {
	n.mu.RLock()
	d := n.tunDev
	n.mu.RUnlock()
	if d == nil || len(pkt) < 20 {
		return
	}

	if err := d.Write(pkt); err != nil {
		n.tunDrop.Add(1)
	}
}

func (n *Node) tunLauncher() {
	cidr := ""
	for {
		select {
		case <-n.stop:
			return
		default:
		}
		if v, ok := n.cidr.Load().(string); ok && v != "" {
			cidr = v
		}
		if n.MyIP() != "" && cidr != "" {
			break
		}
		time.Sleep(time.Second)
	}
	myIP := n.MyIP()
	addr := myIP
	if strings.Contains(cidr, "/") {
		addr = myIP + "/" + strings.SplitN(cidr, "/", 2)[1]
	}
	for _, c := range n.conflictIfaces(cidr) {
		n.log.Printf("警告: 虚拟网段 %s 与网卡 %s 地址重叠，可能造成路由冲突（ZeroTier 默认网段即 10.147.17.0/24，建议在服务端换网段）", cidr, c)
	}
	var prefix netip.Prefix
	if v, ok := n.tunnelPrefix.Load().(netip.Prefix); ok {
		prefix = v
	}
	mtu := effectiveMTU(n.Cfg.MTU, n.Cfg.Iface, prefix, n.Cfg.MTUProbe)
	dev, err := tun.Open(n.Cfg.Iface, addr, mtu)
	if err != nil {
		n.log.Printf("打开 TUN 失败: %v（将以代理模式继续运行）", err)
		n.setErr("tun: " + err.Error())
		return
	}
	// tun.Open 内部有重试和系统命令调用，关停可能落在这一窗口。
	// 此时必须立刻关闭刚打开的设备，否则 dev.Read 会成为永不退出的 goroutine。
	select {
	case <-n.stop:
		dev.Close()
		return
	default:
	}
	n.mu.Lock()
	n.tunDev = dev
	n.mu.Unlock()
	n.log.Printf("虚拟网卡 %s 已就绪: %s (MTU %d, 配置 %d)", dev.Name(), addr, mtu, n.Cfg.MTU)

	n.wg.Add(1)
	defer n.wg.Done()
	buf := make([]byte, 262144)
	for {
		rn, err := dev.Read(buf[1:])
		if err != nil {
			select {
			case <-n.stop:
				return
			default:
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		// 只处理 IPv4：wintun/tun 上还会有 IPv6（mDNS/SSDP/RS 等）与畸形帧，
		// 之前会把它们当成 IPv4 转发出去，造成大量无用小包（实测上万个/秒）。
		if rn < 20 || buf[1]>>4 != 4 {
			n.badPkt.Add(1)
			continue
		}
		ihl := int(buf[1]&0x0f) * 4
		if ihl < 20 || rn < ihl {
			n.badPkt.Add(1)
			continue
		}
		// 兜底防护：丢弃被系统路由回虚拟网卡的隧道自身报文。
		// 一旦某条路径误指向虚拟 IP，发给它的 UDP 包会从 Wintun 读出来，
		// 再次封装发送就会自激环路；这里直接掐断最后一环。
		if n.isLoopedTunnelPacket(buf[1 : 1+rn]) {
			n.loopDrop.Add(1)
			continue
		}
		if n.blockedIPv4(buf[1 : 1+rn]) {
			if n.blockedPkt.Add(1) == 1 {
				n.log.Printf("已按 blocked_ports=%v 过滤 TUN 流量，避免与底层 VPN 互相嵌套形成环路", n.Cfg.BlockedPorts)
			}
			continue
		}
		dst := netip.AddrFrom4([4]byte{buf[17], buf[18], buf[19], buf[20]})
		p := n.peerByIP(dst)
		if p == nil {
			n.badPkt.Add(1)
			continue
		}

		switch buf[10] {
		case 1:
			n.icmpTx.Add(1)
		case 6:
			n.tcpTx.Add(1)
		case 17:
			n.udpTx.Add(1)
		}

		if buf[10] == 17 && (dst.IsMulticast() || dst == netip.MustParseAddr("10.88.255.255")) {
			n.bcastTx.Add(1)
		}

		buf[0] = proto.InnerIP
		_ = n.sendInner(p, proto.TypeData, buf[:rn+1])
	}
}

func (n *Node) peerByIP(ip netip.Addr) *Peer {
	if !ip.IsValid() {
		return nil
	}
	n.mu.RLock()
	// 快路径：索引由 applySync 单独维护，命中即可返回。
	if p := n.ipIndex[ip]; p != nil && p.IP == ip {
		n.mu.RUnlock()
		return p
	}
	// 索引可能滞后于服务端重新分配 IP：回退线性扫描保证不丢包，
	// 与优化前的行为完全一致，索引会在下一次 applySync 得到修正。
	for _, p := range n.peers {
		if p.IP == ip {
			n.mu.RUnlock()
			return p
		}
	}
	n.mu.RUnlock()
	return nil
}

// PeerByIP 供代理层使用。
func (n *Node) PeerByIP(ip netip.Addr) *Peer {
	return n.peerByIP(ip)
}

// IsSelfIP 判断 IP 是否为本节点虚拟 IP。
func (n *Node) IsSelfIP(ip netip.Addr) bool {
	my := n.MyIP()
	return my != "" && my == ip.String()
}

func (n *Node) punchLoop() {
	// 有节点未直连时 2 秒一次积极打洞；全部直连后降到 6 秒，显著降低 CPU。
	t := time.NewTicker(2 * time.Second)
	fast := 0
	defer t.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-t.C:
			n.punchAll()
			// 开局约 4 秒高频探测，尽快收到 PONG 锁定可用 active 路径。
			if fast < 8 {
				fast++
				t.Reset(500 * time.Millisecond)
				continue
			}
			interval := 6 * time.Second
			n.mu.RLock()
			for _, p := range n.peers {
				if !p.hasActive {
					interval = 1 * time.Second
					break
				}
			}
			n.mu.RUnlock()
			t.Reset(interval)
		}
	}
}

func (n *Node) punchAll() {
	caps := []string{proto.KeepFastToken}
	if n.Cfg.RawMode {
		caps = append(caps, proto.KeepRawToken)
	}
	keep := proto.EncodeKeep(append(n.localEndpoints(), caps...))
	now := time.Now()
	n.mu.RLock()
	peers := make([]*Peer, 0, len(n.peers))
	for _, p := range n.peers {
		peers = append(peers, p)
	}
	n.mu.RUnlock()

	for _, p := range peers {
		// 记忆路径：重启/NAT 重绑定后重新把上次成功的端点加入候选，
		// 由本轮探测验证是否仍然可用（≤4 个，开销可忽略）。
		n.applyMemorizedPaths(p)
		n.mu.RLock()
		last := time.Unix(0, p.lastRecv.Load())
		if t := time.Unix(0, p.lastSend.Load()); t.After(last) {
			last = t
		}
		active := p.active
		has := p.hasActive
		cands := append([]netip.AddrPort(nil), p.candidates...)
		n.mu.RUnlock()

		if has && now.Sub(last) < 12*time.Second {
			// 已直连：仅保活
			keepInner := append([]byte{proto.InnerKeep}, keep...)
			_ = n.sendInner(p, proto.TypeData, keepInner)
			// 顺带测时延：每 3 秒一次，用于状态页展示传输层 RTT
			ping := make([]byte, 9)
			ping[0] = proto.InnerPing
			binaryPutU64(ping[1:], uint64(now.UnixNano()))
			if sess, err := n.session(p); err == nil {
				if px, err := n.sealFor(p, sess, proto.TypeData, ping, nil); err == nil {
					// 已直连时 PING 也只发 active：底层节点若还是旧版，会把收到的
					// PING 当数据包并按静态分数切换 active，向全部候选发 PING 会
					// 诱导对端把路径切到不可达地址，导致下载掉速。
					if active.IsValid() {
						_ = n.udpWrite(px, active)
					}
				}
			}
			continue
		}
		if has && now.Sub(last) >= 12*time.Second {
			n.mu.Lock()
			p.hasActive = false
			p.activeFast.Store(netip.AddrPort{})
			n.mu.Unlock()
			n.log.Printf("与 %s 的直连超时，重新打洞", p.Name)
		}
		sess, err := n.session(p)
		if err != nil {
			continue
		}
		pkt, err := n.sealFor(p, sess, proto.TypePunch, append([]byte{proto.InnerKeep}, keep...), nil)
		if err != nil {
			continue
		}
		for _, c := range cands {
			_ = n.udpWriteHole(pkt, c)
		}
		if has {
			_ = n.udpWriteHole(pkt, active)
		}
		// 顺带测一下时延：无条件探测所有候选，让 PONG 找出真正双向可达的地址。
		ping := make([]byte, 9)
		ping[0] = proto.InnerPing
		binaryPutU64(ping[1:], uint64(now.UnixNano()))
		if px, err := n.sealFor(p, sess, proto.TypeData, ping, nil); err == nil {
			for _, c := range cands {
				_ = n.udpWriteHole(px, c)
			}
			if has {
				_ = n.udpWriteHole(px, active)
			}
			// 记录"本轮已探测"，私网候选连续 privProbeTimeout 无回包即降级，
			// 让真正可达的公网地址顶上来（多站点同名 192.168.1.0/24 的典型症状）。
			n.mu.Lock()
			for _, c := range cands {
				n.noteProbeLocked(p, c, now)
			}
			if has && active.IsValid() {
				n.noteProbeLocked(p, active, now)
			}
			n.mu.Unlock()
		}
		// 传统候选全部打不通时，对公网地址做端口预测扫描（对称 NAT 兜底）。
		n.scanPeer(p, cands, sess, now)
	}
}

// ---------------------------------------------------------------- 激进打洞
//
// 对称型 NAT（Symmetric NAT 与运营商级 CGNAT）按「目标地址+端口」独立分配外部
// 端口：双方从服务端拿到的都是"朝服务器方向"的映射，互相对打时包既撞不上对方
// 的映射，回包也会被自己的 NAT 当成新连接丢掉，纯候选互打必然失败。
//
// 纯 P2P 下唯一可行的办法是"把对端端口扫出来，并且双方同时扫"：
//  1. 端口预测：家用/企业 NAT 常按 +1、+2 递增分配外部端口，围绕观测端口探测 ±N；
//  2. 随机扫描：其余配额在 1024..65535 均匀取样，双方同时扫描时构成生日悖论，
//     端口撞上的概率随时间快速累积；
//  3. peer-reflexive 回包：对端从未知源端口打进来时，PONG 必须回到该源地址，
//     而不是旧 active——否则扫描方永远收不到确认，扫了也白扫。
//
// 带宽上限约 96 包/秒/对端（每包 ~40 字节），只在长时间未直连时启用，
// 打满 40 秒后冷却 25 秒，不会长时间持续扫描。
const (
	scanBatch      = 96               // 每轮探测端口数
	scanPredict    = 32               // 以观测端口为中心做 ±N 精确预测
	scanIdleAfter  = 8 * time.Second  // 双向静默超过这个时间才启用扫描
	scanFirstGrace = 6 * time.Second  // 首次发现后的宽限期；覆盖开局高频打洞，避免瞬时突发
	scanRunFor     = 40 * time.Second // 单次连续扫描时长
	scanCooldown   = 25 * time.Second // 扫描窗口结束后的冷却时长
)

// predictPorts 生成一轮探测端口：先围绕观测端口做小步长预测，再随机补齐。
func predictPorts(base uint16) []uint16 {
	out := make([]uint16, 0, scanBatch)
	for d := 1; d <= scanPredict/2; d++ {
		if v := int(base) + d; v <= 65535 {
			out = append(out, uint16(v))
		}
		if v := int(base) - d; v >= 1024 {
			out = append(out, uint16(v))
		}
	}
	var b [2]byte
	for len(out) < scanBatch {
		if _, err := rand.Read(b[:]); err != nil {
			break
		}
		if v := int(binary.BigEndian.Uint16(b[:])); v >= 1024 {
			out = append(out, uint16(v))
		}
	}
	return out
}

// scanPeer 对长期打不通的对端做端口预测扫描（只针对公网候选）。
func (n *Node) scanPeer(p *Peer, cands []netip.AddrPort, sess *proto.Session, now time.Time) {
	if !n.Cfg.AggressivePunch || len(cands) == 0 {
		return
	}
	// 双向静默不足 scanIdleAfter 说明链路正常，不需要扫。
	if seen := p.activeSeen.Load(); seen != 0 && now.Sub(time.Unix(0, seen)) < scanIdleAfter {
		return
	}
	// 首次发现后的宽限期内不扫：开局 8 轮 500ms 的高频互打需要上行队列余量，
	// 此时叠加 96 包/轮会制造无谓的瞬时突发。
	//
	// 但不能用「必须收到过对端任何包」（lastRecv!=0）作为永久门槛：对称 NAT /
	// CGNAT 下双方从服务端拿到的都只是"朝服务器方向"的映射，互打全部落空，
	// lastRecv 恒为 0，双方都在等对方先发包 → 扫描永不启动 → 死锁。这正是
	// "异地多站点私网撞车、升级后反而连不上"的根因。宽限期过后即便零回包也
	// 主动扫描，单方扫中对端映射后由 peer-reflexive 回包完成握手，打破僵局。
	first := p.firstSeenNano.Load()
	if first == 0 {
		first = now.UnixNano()
		p.firstSeenNano.Store(first)
	}
	if now.Sub(time.Unix(0, first)) < scanFirstGrace {
		return
	}
	pub := make([]netip.AddrPort, 0, 2)
	for _, c := range cands {
		ip := c.Addr()
		if ip.IsValid() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsUnspecified() {
			pub = append(pub, c)
		}
	}
	if len(pub) == 0 {
		return // 只有私网候选：属于局域网可达场景，扫描没有意义
	}

	n.mu.Lock()
	cycle := scanRunFor + scanCooldown
	if p.scanStart.IsZero() || now.Sub(p.scanStart) > cycle {
		p.scanStart = now
		p.scanRound = 0
	}
	round := p.scanRound
	if now.Sub(p.scanStart) > scanRunFor {
		n.mu.Unlock()
		return // 冷却中，避免长时间持续扫描
	}
	p.scanRound++
	n.mu.Unlock()

	if round == 0 {
		n.log.Printf("与 %s 长时间未直连，开始端口预测扫描（对称 NAT 兜底，%d 包/轮）", p.Name, scanBatch)
	}

	ping := make([]byte, 9)
	ping[0] = proto.InnerPing
	binaryPutU64(ping[1:], uint64(now.UnixNano()))
	pkt, err := n.sealFor(p, sess, proto.TypeData, ping, nil)
	if err != nil {
		return
	}
	// 基线端口优先用对端最近一次打进来的真实源端口：它代表对端 NAT 刚刚
	// 分配出来的端口，围绕它做递增预测比围绕服务端记录的旧映射准得多。
	base := pub[0].Port()
	if v := p.lastPort.Load(); v >= 1024 && v <= 65535 {
		base = uint16(v)
	}
	// 同一个加密包可以复用到多个目标端口：外层 UDP 目标不参与认证，
	// 对端解密后按**来源地址**识别路径，这正是 peer-reflexive 的基础。
	for i, port := range predictPorts(base) {
		// 有多个公网候选时按包轮换目标 IP，保证每条出口都能被扫到。
		dst := pub[i%len(pub)].Addr()
		_ = n.udpWrite(pkt, netip.AddrPortFrom(dst, port))
	}
}

// replyTo 把回应包发回"这个包的来源地址"。
//
// 传统打洞里对端只会从已知候选发探测，回 active 就够了。但端口预测扫描会从
// 未知源端口打进来；如果 PONG 仍发往旧 active，扫描方永远收不到确认。
// 来源就是当前 active 时仍走 sendInner（保留黑洞发散逻辑），否则直接回源地址。
func (n *Node) replyTo(p *Peer, addr netip.AddrPort, inner []byte) error {
	n.mu.RLock()
	active := p.active
	has := p.hasActive
	n.mu.RUnlock()
	if has && active == addr {
		return n.sendInner(p, proto.TypeData, inner)
	}
	if !addr.IsValid() || n.isVirtualIP(addr.Addr()) {
		return nil
	}
	sess, err := n.session(p)
	if err != nil {
		return err
	}
	pkt, err := n.sealFor(p, sess, proto.TypeData, inner, nil)
	if err != nil {
		return err
	}
	return n.udpWrite(pkt, addr)
}

// ---------------------------------------------------------------- 状态文件

// PeerStatus 状态输出。
type PeerStatus struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	IP       string `json:"ip"`
	Platform string `json:"platform"`
	Direct   bool   `json:"direct"`
	// Relay 是本机当前为该对端选择的转发节点名称；空表示直连或未开启中继。
	// 服务器中继显示为“服务端”，客户端中继显示中继节点名称。
	Relay string `json:"relay"`
	// RelayPolicy 是该对端当前生效的中继策略，与 relayFor 的优先级一致：
	// 直连（拒绝中继） / 相互中继 / 指定的中继设备 / 服务器中继 /
	// 自动学习中继 / 跟随默认。用于 lynet peers 的策略列。
	RelayPolicy string `json:"relay_policy"`
	// Cost 是到达该对端的链路代价：1=直连，2=中继，0=暂不可达。
	// 数值越小越优先，与 EasyTier 的智能路由 cost 语义一致。
	Cost     int    `json:"cost"`
	Endpoint string `json:"endpoint"`
	RTTms    int64  `json:"rtt_ms"`
	LastRecv string `json:"last_recv"`
	Online   bool   `json:"online"`
}

// Status 节点状态。
type Status struct {
	Updated         string `json:"updated"`
	NodeID          string `json:"node_id"`
	Name            string `json:"name"`
	VirtualIP       string `json:"virtual_ip"`
	CIDR            string `json:"cidr"`
	Mode            string `json:"mode"`
	Server          string `json:"server"`
	ServerConnected bool   `json:"server_connected"`
	LastSync        string `json:"last_sync"`
	LastError       string `json:"last_error"`
	// 数据面封包方式统计，用于核对 fast/raw 是否真的生效。
	TxFull uint64       `json:"tx_full"`
	TxFast uint64       `json:"tx_fast"`
	TxRaw  uint64       `json:"tx_raw"`
	RxFull uint64       `json:"rx_full"`
	RxFast uint64       `json:"rx_fast"`
	RxRaw  uint64       `json:"rx_raw"`
	Peers  []PeerStatus `json:"peers"`
}

// Snapshot 生成当前状态。
func (n *Node) Snapshot() Status {
	st := Status{
		Updated:         time.Now().Format(time.RFC3339),
		NodeID:          n.Identity.ID,
		Name:            n.Cfg.Name,
		VirtualIP:       n.MyIP(),
		Mode:            n.Cfg.Mode,
		Server:          n.Cfg.Server,
		ServerConnected: n.serverOK.Load(),
		TxFull:          n.txFull.Load(),
		TxFast:          n.txFast.Load(),
		TxRaw:           n.txRaw.Load(),
		RxFull:          n.rxFull.Load(),
		RxFast:          n.rxFast.Load(),
		RxRaw:           n.rxRaw.Load(),
	}
	if v, ok := n.cidr.Load().(string); ok {
		st.CIDR = v
	}
	if v := n.lastSync.Load(); v > 0 {
		st.LastSync = time.Unix(v, 0).Format(time.RFC3339)
	}
	if v, ok := n.lastErr.Load().(string); ok {
		st.LastError = v
	}
	n.mu.RLock()
	ids := make([][8]byte, 0, len(n.peers))
	for id, p := range n.peers {
		sinceActive := time.Duration(1 << 62)
		if v := p.activeSeen.Load(); v > 0 {
			sinceActive = time.Since(time.Unix(0, v))
		}
		ps := PeerStatus{
			ID:       p.IDString(),
			Name:     p.Name,
			IP:       p.IP.String(),
			Platform: p.Platform,
			Direct:   p.hasActive && sinceActive < 15*time.Second,
			RTTms:    p.rtt.Milliseconds(),
			Online:   p.online,
		}
		if p.hasActive {
			ps.Endpoint = p.active.String()
		}
		if v := p.lastRecv.Load(); v > 0 {
			ps.LastRecv = time.Unix(0, v).Format(time.RFC3339)
		}
		st.Peers = append(st.Peers, ps)
		ids = append(ids, id)
	}
	n.mu.RUnlock()

	// 中继决策要读 peer 锁，不能在上面的 n.mu 持锁期间调用，避免读锁递归
	// 在有写者等待时死锁。这里按同一顺序补齐每个对端的当前中继节点。
	for i, id := range ids {
		st.Peers[i].RelayPolicy = n.relayPolicyFor(id)
		via, ok := n.relayFor(id)
		if !ok {
			continue
		}
		// 实际数据帧已按该中继转发（sendInner 使用同一个 relayFor），这一行
		// 就不能再显示“直连”：否则 Cost/颜色/排序都会与真实链路自相矛盾。
		// 典型场景：active 端点还在收控制包，但超过 12 秒没有数据/PONG 确认，
		// 中继被选中，此时 Display 必须跟着改成非直连。
		st.Peers[i].Direct = false
		if via == serverRelayID {
			st.Peers[i].Relay = "服务端"
			continue
		}
		n.mu.RLock()
		rp := n.peers[via]
		name := ""
		if rp != nil {
			name = rp.Name
		}
		n.mu.RUnlock()
		if name == "" {
			name = "节点" + hex.EncodeToString(via[:])[:8]
		}
		st.Peers[i].Relay = name
	}
	// 链路代价：直连 1，中继 2，未连通 0（数值越小越优先）。
	for i := range st.Peers {
		switch {
		case st.Peers[i].Direct:
			st.Peers[i].Cost = 1
		case st.Peers[i].Relay != "":
			st.Peers[i].Cost = 2
		default:
			st.Peers[i].Cost = 0
		}
	}
	return st
}

func (n *Node) statusLoop() {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	ticks := 0
	for {
		select {
		case <-n.stop:
			return
		case <-t.C:
			st := n.Snapshot()
			b, err := json.MarshalIndent(st, "", "  ")
			if err != nil {
				continue
			}
			ticks++

			if rx := n.rxPkts.Load(); rx > 0 && ticks%20 == 0 {

				n.mu.RLock()
				var sb strings.Builder
				for _, pp := range n.peers {
					if pp.rtt > 0 {
						fmt.Fprintf(&sb, " %s=%.2fms", pp.Name, float64(pp.rtt.Microseconds())/1000)
					}
				}
				n.mu.RUnlock()
				n.log.Printf("统计: 收 %d 包 / 发 %d 包 / 数据面 发[全加密=%d 头认证=%d 明文=%d] 收[全加密=%d 头认证=%d 明文=%d] / 写网卡失败 %d / 发送失败 %d / TUN 出包 tcp=%d udp=%d icmp=%d 广播=%d 非IPv4丢弃=%d 端口过滤丢弃=%d 自环丢弃=%d 虚拟网段拦截=%d 传输时延:%s", rx, n.txPkts.Load(), n.txFull.Load(), n.txFast.Load(), n.txRaw.Load(), n.rxFull.Load(), n.rxFast.Load(), n.rxRaw.Load(), n.tunDrop.Load(), n.sendDrop.Load(), n.tcpTx.Load(), n.udpTx.Load(), n.icmpTx.Load(), n.bcastTx.Load(), n.badPkt.Load(), n.blockedPkt.Load(), n.loopDrop.Load(), n.virtualDrop.Load(), sb.String())
			}
			path := filepath.Join(n.Cfg.DataDir, "status.json")
			tmp := path + ".tmp"
			if err := os.WriteFile(tmp, b, 0o644); err == nil {
				_ = os.Rename(tmp, path)
			}
		}
	}
}

// IDString 返回节点 ID 的十六进制字符串。
func (p *Peer) IDString() string { return hex.EncodeToString(p.ID[:]) }

// isLoopedTunnelPacket 判断 TUN 读出的包是否是本机隧道封包被系统路由回虚拟网卡。
// 自激环路的包一定同时满足：IPv4 + UDP + 目的 IP 在虚拟网段 + UDP 载荷带
// lynet 报文魔数 'L”Y'（全加密/明文头）或可匹配任一会话的 fast 掩码头。
// 正常业务包（即便发往虚拟 IP）载荷不会带 lynet 魔数，因此不会误伤。
func (n *Node) isLoopedTunnelPacket(ip []byte) bool {
	if len(ip) < 20 || ip[0]>>4 != 4 || ip[9] != 17 {
		return false
	}
	ihl := int(ip[0]&0x0f) * 4
	if ihl < 20 || len(ip) < ihl+8 {
		return false
	}
	dst := netip.AddrFrom4([4]byte{ip[16], ip[17], ip[18], ip[19]})
	if !n.isVirtualIP(dst) {
		return false
	}
	payload := ip[ihl+8:]
	if len(payload) < 4 {
		return false
	}
	if payload[0] == proto.Magic0 && payload[1] == proto.Magic1 && payload[2] == proto.Version {
		return true
	}
	// fast 头的 magic 被会话掩码隐藏，逐个会话尝试还原后校验。
	if len(payload) >= proto.FastHeaderLen {
		n.mu.RLock()
		defer n.mu.RUnlock()
		for _, p := range n.peers {
			if p.sess == nil {
				continue
			}
			m := p.sess.HeaderMask()
			if payload[0]^m[0] == proto.Magic0 && payload[1]^m[1] == proto.Magic1 && payload[2]^m[2] == proto.Version {
				return true
			}
		}
	}
	return false
}

// blockedIPv4 解析一个原始 IPv4 报文并检查端口黑名单。
func (n *Node) blockedIPv4(ip []byte) bool {
	if len(ip) < 20 || ip[0]>>4 != 4 {
		return false
	}
	ihl := int(ip[0]&0x0f) * 4
	if ihl < 20 || len(ip) < ihl {
		return false
	}
	// 非首片没有 TCP/UDP 头，按端口解析会误判或漏判；直接放行。
	frag := uint16(ip[6])<<8 | uint16(ip[7])
	if frag&0x3fff != 0 {
		return false
	}
	return n.blockedTUNPort(ip[9], ip, ihl, len(ip))
}

// blockedTUNPort 检查原始 IPv4 报文的 TCP/UDP 源端口或目的端口是否在黑名单中。
// ip 从 IPv4 头第 0 字节开始，ihl 为头部长度，total 为整个 IP 报文长度。
func (n *Node) blockedTUNPort(ipProto byte, ip []byte, ihl, total int) bool {
	if len(n.Cfg.BlockedPorts) == 0 || (ipProto != 6 && ipProto != 17) {
		return false
	}
	if ihl < 20 || total < ihl+4 || len(ip) < ihl+4 {
		return false
	}
	sport := int(ip[ihl])<<8 | int(ip[ihl+1])
	dport := int(ip[ihl+2])<<8 | int(ip[ihl+3])
	for _, p := range n.Cfg.BlockedPorts {
		if p > 0 && p <= 65535 && (sport == p || dport == p) {
			return true
		}
	}
	return false
}

func binaryPutU64(b []byte, v uint64) {
	for i := 0; i < 8; i++ {
		b[i] = byte(v >> (56 - 8*i))
	}
}

func binaryU64(b []byte) uint64 {
	var v uint64
	for i := 0; i < 8; i++ {
		v = v<<8 | uint64(b[i])
	}
	return v
}
