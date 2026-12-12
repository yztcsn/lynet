// lynet-server 是 lynet 的公网协调服务器：负责节点注册、虚拟 IP 分配、
// 心跳与公网地址交换（供客户端同时打洞）。
//
// 服务端不接触数据面：所有报文都在节点之间点对点传输。
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"lynet/internal/model"
	"lynet/internal/proto"
)

// Version 服务端版本。
const Version = "2.0.14"

// onlineTimeout 节点心跳超时。客户端每 10 秒同步一次、每 15 秒 UDP 注册一次，
// 30 秒足以判定离线，同时允许少量丢包；旧值 45 秒偏保守。
const onlineTimeout = int64(30)

const (
	// prflxTTL keeps peer-reflexive candidates fresh across a few sync cycles.
	prflxTTL int64 = 120
	// maxPrflxEndpointsPerPeer bounds memory and hint size for noisy peers.
	maxPrflxEndpointsPerPeer = 8
	// relayQueueTTL bounds how long a downlink frame waits to be pulled back by
	// a symmetric-NAT target. Long enough to cover a couple of heartbeat cycles
	// (clients pull frequently), short enough to avoid stale packets on recovery.
	relayQueueTTL = 8 * time.Second
	// relayQueueMaxPerTarget caps buffered frames per target to bound memory if
	// a node goes silent mid-transfer.
	relayQueueMaxPerTarget = 512
)

func nodeOnline(n *nodeState, now int64) bool {
	return n != nil && !n.Banned && n.LastSeen > 0 && now-n.LastSeen < onlineTimeout
}

// Config 服务端配置。
type Config struct {
	Secret      string `json:"secret"`    // 网络加入密钥，客户端须一致
	Listen      string `json:"listen"`    // 监听地址，TCP+UDP 同端口
	CIDR        string `json:"cidr"`      // 虚拟网段
	Advertise   string `json:"advertise"` // 对外通告地址，留空自动推断
	StatePath   string `json:"state_path"`
	AdminListen string `json:"admin_listen"`        // Web 管理界面监听地址
	OpenJoin    *bool  `json:"open_join,omitempty"` // 是否允许仅凭服务器地址自动领取网络密钥（默认 true）
	// LeaseTTLHours 租约有效期（小时）。节点离线超过该时长后，地址被回收，
	// 重新上线时重新分配。默认 168（7 天），设为负数表示永不回收。
	LeaseTTLHours int `json:"lease_ttl_hours,omitempty"`
}

type nodeState struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Platform   string   `json:"platform"`
	Version    string   `json:"version,omitempty"`
	PubKey     string   `json:"pubkey"`
	IP         string   `json:"ip"`
	SegmentID  string   `json:"segment_id,omitempty"` // 该客户端所属网段，空值按默认网段处理
	Token      string   `json:"token"`
	UDPPort    int      `json:"udp_port"`
	LastSeen   int64    `json:"last_seen"`
	Local      []string `json:"local"`
	Observed   string   `json:"observed"`
	ObservedV6 string   `json:"observed_v6,omitempty"` // 经 IPv6 观测到的公网地址
	Banned     bool     `json:"banned"`
	CustomName bool     `json:"custom_name"`
	ObservedAt int64    `json:"observed_at"`
	CreatedAt  int64    `json:"created_at"`
	// NeedP2P is set from the client's register/sync request. Such nodes act as
	// hole-punching anchors: the server matches every peer in the same segment
	// toward them so internal clients dial out proactively.
	NeedP2P bool `json:"need_p2p,omitempty"`
	// MutualRelay (per-node) opts this node INTO mutual relay even when the
	// global switch is off. MutualRelayOff opts it OUT even when the global
	// switch is on. Both false means "follow the global switch" (tri-state).
	MutualRelay bool `json:"mutual_relay,omitempty"`
	// MutualRelayOff is the explicit per-node opt-out that overrides a globally
	// enabled mutual-relay switch. It is set when an admin toggles the device
	// capsule off, and cleared when toggled back on.
	MutualRelayOff bool `json:"mutual_relay_off,omitempty"`
	// NoRelay forbids this node from acting as a relay for others. It does NOT
	// prevent others from relaying traffic addressed to this node.
	NoRelay bool `json:"no_relay,omitempty"`
	// Rtts is the latest RTT matrix reported by this node: peer hex ID -> ms.
	// In-memory only (a restart is repopulated on the next heartbeat).
	Rtts map[string]int64 `json:"-"`
	// RttsAt is the measurement time (UnixNano) of the current Rtts batch.
	// Mutual-relay selection rejects stale RTT reports: a symmetric-NAT node
	// may punch through once, report an RTT, then lose the path. Without an
	// age check that stale value keeps routing traffic into a dead hop.
	// Zero means an old client that does not report a timestamp; such reports
	// are treated as fresh for backward compatibility.
	RttsAt int64 `json:"-"`
}

// leaseState 租约：节点与虚拟 IP 的绑定关系。
// 不再永久保留——节点删除/注销立即释放，长期离线由 sweepLeases 回收。
type leaseState struct {
	IP        string `json:"ip"`
	SegmentID string `json:"segment_id,omitempty"` // 租约绑定的网段
	Name      string `json:"name,omitempty"`       // 节点名称快照，便于回收日志辨认
	CreatedAt int64  `json:"created_at,omitempty"` // 租约创建时间
}

type state struct {
	Nodes  map[string]*nodeState  `json:"nodes"`
	Leases map[string]*leaseState `json:"leases"` // nodeID -> 租约
	// Segments 是全部可加入网段；空 map 会在首次使用时从 cfg.CIDR 升级。
	Segments map[string]*segmentState `json:"segments,omitempty"`
	// DefaultSegment 是新装客户端未指定网段名称时自动加入的网段 ID。
	DefaultSegment string `json:"default_segment,omitempty"`
	// Denied 记录被管理员删除的客户端：这些 ID 不再允许注册或申请网段。
	Denied map[string]int64 `json:"denied,omitempty"`
	// Relays maps a target node ID to the node ID selected by the administrator
	// as its designated relay. Persisted so a server restart keeps the topology.
	Relays map[string]string `json:"relays,omitempty"`
	// Migration is pushed to every client on the next heartbeat. Clients that
	// apply it re-join the target server as if starting for the first time.
	Migration *model.MigrationInfo `json:"migration,omitempty"`
	// Update is the administrator-configured forced client update, pushed to
	// every client on register/heartbeat. Persisted so a restart does not lose it.
	Update *updateState `json:"update,omitempty"`
	// DefaultServerRelay makes the server relay traffic for node pairs that
	// cannot connect directly and have no explicit client relay configured.
	DefaultServerRelay bool `json:"default_server_relay,omitempty"`
	// MutualRelay is the global switch for latency-aware peer relaying. When on,
	// node pairs that cannot connect directly are routed via the third party
	// with the smallest combined RTT (unless either side opted out via NoRelay).
	// It has priority over DefaultServerRelay but below explicit relays.
	MutualRelay bool `json:"mutual_relay,omitempty"`
	// RelayEpoch increases on every relay configuration edit. Clients compare
	// it across heartbeats and drop learned relayVia routes when it changes,
	// so an edit takes effect without waiting for the 5-minute route TTL.
	RelayEpoch int64 `json:"relay_epoch,omitempty"`
	// GhostPurge tracks the latest "clear ghost nodes" command issued by the
	// admin. Seq increments on every purge so clients apply it exactly once;
	// IDs are the removed node IDs whose local caches should be dropped.
	GhostPurge *ghostPurgeState `json:"ghost_purge,omitempty"`
}

// bumpRelayEpochLocked marks a relay configuration change. Callers must hold s.mu.
func (s *server) bumpRelayEpochLocked() {
	s.st.RelayEpoch++
	// An admin relay edit changes the topology: drop hysteresis history so the
	// next heartbeat re-evaluates mutual relays from scratch.
	s.autoRelayPrev = nil
}

type server struct {
	cfg    Config
	mu     sync.Mutex
	saveMu sync.Mutex // 串行化落盘，避免多个协程写同一个 .tmp 文件
	st     *state
	udp    *net.UDPConn
	udp6   *net.UDPConn // 可选 IPv6 辅助通道
	adv    string
	lg     *log.Logger
	admin  *adminAccount

	// wantPunch 记录"谁想在会合时隙和谁打洞"：from ID -> to ID -> 最近请求时刻（Unix 秒）。
	// 纯内存、不持久化：打洞是即时需求，服务重启后客户端下一轮心跳会重新上报。
	// 受 s.mu 保护。TTL 略大于两个同步周期，过期请求自动清理。
	wantPunch map[string]map[string]int64
	// prflx stores peer endpoints observed by each node in recent data-plane packets.
	// Layout: observer ID -> peer ID -> endpoint -> observation timestamp.
	// The server feeds these endpoints back into punch hints as ICE-style
	// peer-reflexive candidates. Pure memory, protected by s.mu.
	prflx map[string]map[string]map[string]int64
	// punchLog/punchLogged 记录最近一次撮合下发的日志并按 (self,target,at) 去重，
	// 供 Web 管理端「双向撮合」选项卡展示。纯内存，重启即清空。
	punchLog    []punchLogEntry
	punchLogged map[string]int64
	// autoRelayPrev remembers the relay last chosen for each target so that
	// millisecond-level RTT jitter does not flip routes on every heartbeat.
	// Pure memory, reset on relay config edits; protected by s.mu.
	autoRelayPrev map[string]autoRelayPick

	// relayQueue holds recently forwarded server-relay downlink frames so that
	// symmetric-NAT targets can pull them back over the heartbeat TCP channel
	// instead of relying on the (unstable) observed UDP mapping. Pure memory,
	// protected by s.mu. Entries older than relayQueueTTL are dropped lazily.
	relayQueue    map[string][]queuedRelay // target hex -> frames in arrival order
	relayQueueSeq uint64                   // global monotonically increasing frame seq
}

// queuedRelay is one cached downlink frame plus its global sequence number.
type queuedRelay struct {
	seq uint64
	buf []byte
	at  time.Time
}

func main() {
	if len(os.Args) == 1 {
		fmt.Print(cliUsage)
		return
	}
	if isSubcommand(os.Args[1]) {
		handleCLI(os.Args)
		return
	}
	cfgPath := flag.String("config", "/etc/lynet/server.json", "配置文件路径")
	flag.Parse()

	lg := log.New(os.Stdout, "", log.LstdFlags)
	cfg := Config{
		Listen:        "0.0.0.0:7788",
		CIDR:          "10.88.0.0/16",
		StatePath:     "/var/lib/lynet/state.json",
		AdminListen:   "127.0.0.1:19999",
		LeaseTTLHours: 168,
	}
	if b, err := os.ReadFile(*cfgPath); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil {
			lg.Fatalf("解析配置失败: %v", err)
		}
	} else if !os.IsNotExist(err) {
		lg.Fatalf("读取配置失败: %v", err)
	}
	// 0 视为未配置，用默认 7 天；负数表示不回收。
	if cfg.LeaseTTLHours == 0 {
		cfg.LeaseTTLHours = 168
	}
	// leaseJanitor 会换算成秒，过大时乘法会溢出成负数，等同于意外关闭回收。
	if cfg.LeaseTTLHours > 0 && int64(cfg.LeaseTTLHours) > math.MaxInt64/3600 {
		lg.Fatalf("lease_ttl_hours 过大，可能导致溢出")
	}
	if cfg.Secret == "" {
		lg.Fatalf("配置缺少 secret")
	}
	pfx, err := netip.ParsePrefix(cfg.CIDR)
	if err != nil {
		lg.Fatalf("cidr 非法: %v", err)
	}
	// 地址分配把 IPv4 当作 uint32 计算，必须拒绝 IPv6 与掩码过宽/过窄的网段。
	if !pfx.Addr().Is4() || pfx.Bits() < 8 || pfx.Bits() > 30 {
		lg.Fatalf("cidr 非法: 必须是 IPv4 且掩码位数在 8-30 之间（当前 %s）", cfg.CIDR)
	}

	s := &server{cfg: cfg, lg: lg, st: &state{Nodes: map[string]*nodeState{}, Leases: map[string]*leaseState{}, Relays: map[string]string{}}, wantPunch: map[string]map[string]int64{}, prflx: map[string]map[string]map[string]int64{}, punchLogged: map[string]int64{}, relayQueue: map[string][]queuedRelay{}}
	s.load()
	s.adv = cfg.Advertise
	if s.adv == "" {
		host, port, err := net.SplitHostPort(cfg.Listen)
		if err == nil && (host == "" || host == "0.0.0.0" || host == "::") {
			host = guessPublicIP()
		}
		if host != "" && host != "0.0.0.0" {
			s.adv = net.JoinHostPort(host, port)
		}
	}

	// UDP 用于观测客户端公网地址
	ua, err := net.ResolveUDPAddr("udp4", cfg.Listen)
	if err != nil {
		lg.Fatalf("UDP 地址非法: %v", err)
	}
	s.udp, err = net.ListenUDP("udp4", ua)
	if err != nil {
		lg.Fatalf("UDP 监听失败: %v", err)
	}
	// 可选 IPv6 辅助观测通道：同一端口的 IPv6 socket，失败静默跳过。
	// 让只有 IPv6 出口的节点也能被服务端观测到地址并参与打洞。
	_, port, _ := net.SplitHostPort(cfg.Listen)
	if a6, e6 := net.ResolveUDPAddr("udp6", net.JoinHostPort("", port)); e6 == nil {
		if c6, e6 := net.ListenUDP("udp6", a6); e6 == nil {
			s.udp6 = c6
			lg.Printf("IPv6 辅助观测通道已启用（端口 %s）", port)
		}
	}
	go s.udpLoop()
	if s.udp6 != nil {
		go s.udpLoop6()
	}
	go s.leaseJanitor()

	if err := s.startAdmin(); err != nil {
		lg.Printf("警告: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/register", s.auth(s.handleRegister))
	mux.HandleFunc("/api/sync", s.auth(s.handleSync))
	// 服务器中继回源拉取：对称 NAT 目标主动取回缓存的中继帧。
	mux.HandleFunc("/api/relay/pull", s.auth(s.handleRelayPull))
	// 客户端按名称解析网段（名称不公开列出，必须知道才能加入）。
	mux.HandleFunc("/api/segment", s.auth(func(w http.ResponseWriter, r *http.Request, body []byte) {
		var req struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, map[string]any{"error": "请求解析失败"})
			return
		}
		s.mu.Lock()
		seg := s.segmentByNameLocked(req.Name)
		if seg == nil {
			s.mu.Unlock()
			writeJSON(w, map[string]any{"error": "网段名称不存在"})
			return
		}
		id, cidr := seg.ID, seg.CIDR
		s.mu.Unlock()
		writeJSON(w, map[string]any{"ok": true, "id": id, "cidr": cidr})
	}))
	mux.HandleFunc("/api/deregister", s.auth(s.handleDeregister))
	mux.HandleFunc("/api/status", s.auth(s.handleStatus))
	mux.HandleFunc("/api/ping", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "version": Version, "time": time.Now().Unix()})
	})
	// 免密钥加入：客户端安装脚本只给服务器地址即可自动领取网络密钥
	// 客户端强制更新包下载：与 register/sync 同监听，客户端只需网络密钥。
	s.registerClientUpdateRoute(mux)
	mux.HandleFunc("/api/join", func(w http.ResponseWriter, r *http.Request) {
		if !s.openJoin() {
			http.Error(w, `{"error":"open_join disabled"}`, http.StatusForbidden)
			return
		}
		lg.Printf("节点请求加入网络（自动领取密钥），来源 %s", r.RemoteAddr)
		s.mu.Lock()
		seg := s.defaultSegmentLocked()
		cidr := cfg.CIDR
		if seg != nil {
			cidr = seg.CIDR
		}
		s.mu.Unlock()
		writeJSON(w, map[string]any{"ok": true, "secret": cfg.Secret, "cidr": cidr, "advertise": s.adv, "version": Version})
	})

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		lg.Printf("lynet-server %s 启动，API %s，网段 %s，通告地址 %s", Version, cfg.Listen, cfg.CIDR, s.adv)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			lg.Fatalf("HTTP 监听失败: %v", err)
		}
	}()

	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)

	// 周期落盘：心跳/观测地址只改内存，定期写入一次，保证 lynet-server nodes 与外部工具看到的是实时数据
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ch:
				return
			case <-t.C:
				s.save()
			}
		}
	}()

	<-ch
	lg.Printf("正在退出")
	s.save()
	s.udp.Close()
	_ = srv.Close()
}

func guessPublicIP() string {
	// 通过默认路由探测出口地址（不发包）
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipn.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
				continue
			}
			return ip.String()
		}
	}
	return ""
}

func (s *server) auth(next func(http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Lynet-Secret") != s.cfg.Secret {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]string{"error": "网络密钥错误"})
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		next(w, r, body)
	}
}

// validNodeID 校验节点 ID 是否为 8 字节的十六进制串（16 个 hex 字符）。
func validNodeID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 8
}

func (s *server) handleRegister(w http.ResponseWriter, r *http.Request, body []byte) {
	var req model.RegisterReq
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, model.RegisterResp{Error: "请求解析失败"})
		return
	}
	if !validNodeID(req.ID) || req.PubKey == "" {
		writeJSON(w, model.RegisterResp{Error: "节点 ID 或公钥非法"})
		return
	}
	// 已注册节点用该头证明所有权；令牌只在首次注册时下发。
	claimToken := r.Header.Get("X-Lynet-Token")
	s.mu.Lock()
	ns := s.st.Nodes[req.ID]
	if _, gone := s.st.Denied[req.ID]; gone {
		s.mu.Unlock()
		writeJSON(w, model.RegisterResp{Error: "LYNET_DELETED:该客户端已被管理员删除，不再允许申请网段"})
		return
	}
	if ns != nil && ns.Banned {
		s.mu.Unlock()
		writeJSON(w, model.RegisterResp{Error: "该节点已被管理员禁用"})
		return
	}
	// 新节点按客户端提供的网段名称入网；已注册节点以管理端记录的网段为准，
	// 这样管理员批量迁移后，即使客户端仍带着旧名称也不会被踢回原网段。
	var seg *segmentState
	if ns != nil {
		seg = s.segmentForNodeLocked(ns)
	} else if strings.TrimSpace(req.SegmentName) != "" {
		seg = s.segmentByNameLocked(req.SegmentName)
		if seg == nil {
			s.mu.Unlock()
			writeJSON(w, model.RegisterResp{Error: "网段名称不存在，无法加入"})
			return
		}
	} else {
		seg = s.defaultSegmentLocked()
	}
	if seg == nil {
		s.mu.Unlock()
		writeJSON(w, model.RegisterResp{Error: "服务端未配置可用网段"})
		return
	}
	// 无论新节点还是老节点重连，都把权威令牌回传给客户端。老版本客户端
	// 忽略该字段不受影响；新版本据此持久化，重启后不再因丢令牌被 403。
	token := ""
	if ns != nil {
		// 已有节点必须证明所有权。首选令牌；令牌丢失（客户端升级/重装/旧版本
		// 未持久化）时，若请求携带的公钥与记录一致，则视为同一节点本人：
		// 所有 API 都必须先通过 X-Lynet-Secret 网络密钥校验，能到这里说明
		// 持有网络密钥；公钥是节点私钥推导的，匹配即可证明是原节点。
		// 这样重装系统/升级客户端不再需要管理员手工删除节点记录。
		if claimToken == "" || claimToken != ns.Token {
			sameKey := req.PubKey != "" && ns.PubKey != "" && req.PubKey == ns.PubKey
			if !sameKey {
				s.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				writeJSON(w, model.RegisterResp{Error: "节点令牌缺失或不匹配，拒绝接管已有节点"})
				return
			}
			s.lg.Printf("节点 %s (%s) 令牌缺失但公钥匹配，允许重新认领并续发令牌", ns.Name, req.ID)
		}
		token = ns.Token
		// 租约被释放后 ns.IP 会被清空，重连时在这里重新分配。
		if ns.IP == "" {
			ip, err := s.allocIPInSegmentLocked(req.ID, req.Name, seg.ID)
			if err != nil {
				s.mu.Unlock()
				writeJSON(w, model.RegisterResp{Error: err.Error()})
				return
			}
			ns.IP = ip
		}
	} else {
		ip, err := s.allocIPInSegmentLocked(req.ID, req.Name, seg.ID)
		if err != nil {
			s.mu.Unlock()
			writeJSON(w, model.RegisterResp{Error: err.Error()})
			return
		}
		ns = &nodeState{
			ID:        req.ID,
			IP:        ip,
			SegmentID: seg.ID,
			Token:     randHex(16),
			CreatedAt: time.Now().Unix(),
		}
		s.st.Nodes[req.ID] = ns
		token = ns.Token
		s.lg.Printf("新节点注册 %s (%s) -> %s", req.Name, req.ID, ip)
	}
	// 管理端重命名过的节点（CustomName）不被客户端上报的名字覆盖，
	// 否则在线客户端重连/重启后名字会被改回去。
	if req.Name != "" && !ns.CustomName {
		ns.Name = req.Name
	}
	ns.Platform = req.Platform
	if req.Version != "" {
		ns.Version = req.Version
	}
	ns.PubKey = req.PubKey
	ns.UDPPort = req.UDPPort
	ns.NeedP2P = req.NeedP2P
	ns.LastSeen = time.Now().Unix()
	ip := ns.IP
	migration := s.migrationLocked()
	update := s.updateForClient(req.ID)
	relayEpoch := s.st.RelayEpoch
	purge := s.purgeForClient()
	s.mu.Unlock()
	s.save()

	writeJSON(w, model.RegisterResp{Token: token, IP: ip, CIDR: seg.CIDR, ServerUDP: s.adv, Migration: migration, Update: update, DefaultServerRelay: s.st.DefaultServerRelay, RelayEpoch: relayEpoch, Purge: purge})
}

// publicDirectEndpoint returns the server-observed endpoint of a node that can
// be reached directly from the public Internet without any hole punching.
//
// The decisive signal is that the source port observed by the server equals
// the port the node reports listening on (ns.UDPPort, default 7789). If a NAT
// had rewritten the port, the observed port would differ. A matching port
// means the endpoint is simply "public IP : listening port", which any peer
// can send to immediately.
//
// Returns "" when the port was rewritten, the address is not publicly
// routable (RFC1918 / loopback / link-local / CGNAT / multicast), the
// observation is stale, or the port is unknown (older clients).
func publicDirectEndpoint(ns *nodeState, now int64) string {
	if ns == nil || ns.UDPPort <= 0 || now-ns.ObservedAt > 120 {
		return ""
	}
	// Prefer the IPv4 observation (the classic "public IP:7789" case), then
	// fall back to the IPv6 one; both must still pass the port-equality test.
	for _, observed := range []string{ns.Observed, ns.ObservedV6} {
		if observed == "" {
			continue
		}
		ap, err := netip.ParseAddrPort(observed)
		if err != nil || ap.Port() == 0 || int(ap.Port()) != ns.UDPPort {
			continue
		}
		if !isPubliclyRoutable(ap.Addr()) {
			continue
		}
		return ap.String()
	}
	return ""
}

// isPubliclyRoutable reports whether ip is a globally routable unicast
// address. Go's IsPrivate covers RFC1918 but not the CGNAT 100.64.0.0/10 block,
// which is also not reachable directly, so it is excluded explicitly.
func isPubliclyRoutable(ip netip.Addr) bool {
	if !ip.IsValid() || ip.IsPrivate() || ip.IsLoopback() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}
	if ip.Is4() {
		v := ip.As4()
		if v[0] == 100 && v[1] >= 64 && v[1] <= 127 { // 100.64.0.0/10 CGNAT
			return false
		}
	}
	return true
}

func (s *server) handleSync(w http.ResponseWriter, r *http.Request, body []byte) {
	var req model.SyncReq
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, model.SyncResp{Error: "请求解析失败"})
		return
	}
	s.mu.Lock()
	// 被删除的客户端即使在册记录已清空，也要收到明确指令，客户端据此退出网段。
	if _, gone := s.st.Denied[req.ID]; gone {
		s.mu.Unlock()
		writeJSON(w, model.SyncResp{Error: "LYNET_DELETED:该客户端已被管理员删除，不再允许申请网段"})
		return
	}
	ns := s.st.Nodes[req.ID]
	if ns == nil || req.Token == "" || ns.Token != req.Token {
		s.mu.Unlock()
		writeJSON(w, model.SyncResp{Error: "节点未注册或令牌失效"})
		return
	}
	seg := s.segmentForNodeLocked(ns)
	if ns.Banned {
		ns.LastSeen = 0
		s.mu.Unlock()
		writeJSON(w, model.SyncResp{Error: "该节点已被管理员禁用"})
		return
	}
	lease := s.st.Leases[req.ID]
	// 租约被管理端释放、或网段调整过（例如从 10.88 迁移），在下次心跳重新分配新地址，
	// 让「释放IP」对在线客户端也能真正生效（约 10 秒后热更新）。
	if lease == nil || lease.IP == "" || !s.inSegmentLocked(seg.ID, ns.IP) ||
		(lease.SegmentID != "" && lease.SegmentID != seg.ID) ||
		lease.IP != ns.IP || s.ipUsedByOtherOnlineLocked(ns.IP, req.ID) {
		if newIP, err := s.allocIPInSegmentLocked(req.ID, ns.Name, seg.ID); err == nil {
			s.lg.Printf("节点 %s 的地址 %s 租约失效/网段变更/地址冲突，重新分配为 %s", ns.Name, ns.IP, newIP)
			ns.IP = newIP
		}
	}
	ns.LastSeen = time.Now().Unix()
	ns.Local = req.LocalEndpoints
	ns.NeedP2P = req.NeedP2P
	// 保存客户端实测的 RTT 矩阵，供相互中继挑选中转节点。
	ns.Rtts = req.Rtts
	ns.RttsAt = req.RttsAt
	// 端口可能随客户端重启变化；保持最新值，publicDirectEndpoint 依赖它
	// 判断观测端口是否被 NAT 改写。
	if req.UDPPort > 0 {
		ns.UDPPort = req.UDPPort
	}
	if req.Name != "" && !ns.CustomName {
		ns.Name = req.Name
	}
	if req.PubKey != "" {
		ns.PubKey = req.PubKey
	}
	if req.Version != "" {
		ns.Version = req.Version
	}
	now := time.Now().Unix()
	// 全局会合时隙：下一个 10 秒整点。所有在线节点按同一批时刻同时发包，
	// 让对称 NAT 两端几乎同时打开映射，提高纯 P2P 打洞命中率。
	rendezvousAt := (now/10 + 1) * 10
	resp := model.SyncResp{IP: ns.IP, CIDR: seg.CIDR, ServerUDP: s.adv, Now: now, RendezvousAt: rendezvousAt, DefaultServerRelay: s.st.DefaultServerRelay, RelayEpoch: s.st.RelayEpoch}
	// 记录本节点上报的"未直连对端"，并清理过期请求（TTL 40 秒，约两个同步周期）。
	if s.wantPunch == nil {
		s.wantPunch = map[string]map[string]int64{}
	}
	for from, m := range s.wantPunch {
		for to, ts := range m {
			if now-ts > 40 {
				delete(m, to)
			}
		}
		if len(m) == 0 {
			delete(s.wantPunch, from)
		}
	}
	for _, to := range req.Unconnected {
		if to == req.ID {
			continue
		}
		if other := s.st.Nodes[to]; other == nil || other.Banned {
			continue
		}
		if s.wantPunch[req.ID] == nil {
			s.wantPunch[req.ID] = map[string]int64{}
		}
		s.wantPunch[req.ID][to] = now
	}
	// Peer-reflexive endpoints observed by this node are part of the current
	// NAT mapping toward each peer. Feed them back as punch candidates so both
	// sides keep targeting the mapping that actually carried a packet.
	s.recordPrflxLocked(req.ID, req.Prflx, now)
	// 为每个"互相想连"的节点对生成定向打洞任务：A 想连 B 时，A 和 B 都会
	// 收到指向对方的 hint（同一 At 时刻 + 服务端最新观测地址），双方同时发包。
	resp.PunchHints = s.punchHintsLocked(req.ID, rendezvousAt)
	// 相互中继路由先算一次：既下发给客户端，也用于给每个 PeerInfo 标注策略。
	autoRelays := s.computeMutualRelaysLocked()
	for id, other := range s.st.Nodes {
		if id == req.ID {
			continue
		}
		// 网段隔离：不同网段的节点互不出现在对端列表，也不会收到打洞任务。
		if segmentIDForNode(s, other) != seg.ID {
			continue
		}
		pi := model.PeerInfo{
			ID:       id,
			Name:     other.Name,
			Platform: other.Platform,
			IP:       other.IP,
			PubKey:   other.PubKey,
			Online:   nodeOnline(other, now),
			LastSeen: other.LastSeen,
		}
		if other.Banned {
			continue
		}
		if other.Observed != "" && now-other.ObservedAt < 120 {
			pi.Endpoints = append(pi.Endpoints, other.Observed)
		}
		if other.ObservedV6 != "" && now-other.ObservedAt < 120 {
			pi.Endpoints = append(pi.Endpoints, other.ObservedV6)
		}
		pi.Endpoints = append(pi.Endpoints, s.prflxForLocked(req.ID, id, now)...)
		pi.Endpoints = append(pi.Endpoints, other.Local...)
		// Tell peers that this node is publicly reachable so they can connect
		// straight to its listening port without waiting for hole punching.
		if pi.Online {
			pi.PublicEP = publicDirectEndpoint(other, now)
		}
		// NeedP2P peers (or server-detected public anchors) are advertised so
		// clients punch toward them proactively without waiting for Unconnected.
		pi.NeedP2P = other.NeedP2P || pi.PublicEP != ""
		pi.RelayPolicy = s.relayPolicyLocked(id, autoRelays)
		pi.NoRelay = other.NoRelay
		resp.Peers = append(resp.Peers, pi)
	}
	resp.Relays = s.relayMapLocked()
	// 相互中继：为开启该模式的节点计算"延迟最小的可用中继"。走独立的
	// AutoRelays 通道，客户端即使未开启本地 relay_enabled 也会遵守（这是
	// 管理员在服务端明确勾选的指令）。优先级低于手动指定的服务器/节点中继，
	// 高于"默认服务器中继"兜底；双方都由服务端下发的显式指令决定。
	resp.AutoRelays = autoRelays
	resp.Migration = s.migrationLocked()
	resp.Update = s.updateForClient(req.ID)
	// 清除幽灵节点指令：所有在线客户端都会收到，按 Seq 去重后清理本地缓存。
	resp.Purge = s.purgeForClient()
	s.mu.Unlock()
	sort.Slice(resp.Peers, func(i, j int) bool { return resp.Peers[i].ID < resp.Peers[j].ID })
	writeJSON(w, resp)
}

// recordPrflxLocked stores peer endpoints observed by a node in the data plane.
// Reports are encoded as "<peer-id>=<ip:port>" so all clients can send them
// without relying on nested JSON support. Callers must hold s.mu.
func (s *server) recordPrflxLocked(observer string, reports []string, now int64) {
	if len(reports) == 0 {
		return
	}
	if s.prflx == nil {
		s.prflx = map[string]map[string]map[string]int64{}
	}
	for _, report := range reports {
		parts := strings.SplitN(report, "=", 2)
		if len(parts) != 2 {
			continue
		}
		peer, endpoint := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		if peer == "" || peer == observer || endpoint == "" {
			continue
		}
		ap, err := netip.ParseAddrPort(endpoint)
		if err != nil || !ap.IsValid() || ap.Port() == 0 {
			continue
		}
		if s.st != nil {
			if n := s.st.Nodes[peer]; n == nil || n.Banned {
				continue
			}
		}
		byPeer := s.prflx[observer]
		if byPeer == nil {
			byPeer = map[string]map[string]int64{}
			s.prflx[observer] = byPeer
		}
		eps := byPeer[peer]
		if eps == nil {
			eps = map[string]int64{}
			byPeer[peer] = eps
		}
		for ep, at := range eps {
			if now-at > prflxTTL {
				delete(eps, ep)
			}
		}
		eps[endpoint] = now
		if len(eps) > maxPrflxEndpointsPerPeer {
			type prflxItem struct {
				endpoint string
				at       int64
			}
			items := make([]prflxItem, 0, len(eps))
			for ep, at := range eps {
				items = append(items, prflxItem{endpoint: ep, at: at})
			}
			sort.Slice(items, func(i, j int) bool { return items[i].at > items[j].at })
			next := map[string]int64{}
			for i := 0; i < maxPrflxEndpointsPerPeer && i < len(items); i++ {
				next[items[i].endpoint] = items[i].at
			}
			byPeer[peer] = next
		}
	}
	s.prunePrflxLocked(now)
}

// prunePrflxLocked removes stale peer-reflexive observations. Callers must hold s.mu.
func (s *server) prunePrflxLocked(now int64) {
	for observer, byPeer := range s.prflx {
		for peer, eps := range byPeer {
			for endpoint, at := range eps {
				if now-at > prflxTTL {
					delete(eps, endpoint)
				}
			}
			if len(eps) == 0 {
				delete(byPeer, peer)
			}
		}
		if len(byPeer) == 0 {
			delete(s.prflx, observer)
		}
	}
}

// prflxForLocked returns fresh peer endpoints observed by observer, newest first.
// Callers must hold s.mu.
func (s *server) prflxForLocked(observer, peer string, now int64) []string {
	eps := s.prflx[observer][peer]
	if len(eps) == 0 {
		return nil
	}
	type prflxItem struct {
		endpoint string
		at       int64
	}
	items := make([]prflxItem, 0, len(eps))
	for endpoint, at := range eps {
		if now-at <= prflxTTL {
			items = append(items, prflxItem{endpoint: endpoint, at: at})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at > items[j].at })
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.endpoint)
	}
	return out
}

// punchPortSpan 是定向打洞时对每个观测端口向两侧预测的候选数（±1…±64）。
// 对称 NAT 的访问目标不同会分配不同外部端口，服务端观测端口只是起点。
// 展开范围要与客户端定向打洞轮次匹配：每个观测地址展开成 2*span+1 个候选，
// 客户端再乘打洞轮次和每轮包数。span 过大会制造海量无效探测包（曾有
// span=64 + 15 轮 = 每地址近 4000 包/会合，收发比 15:1，反而冲垮 NAT 映射
// 窗口，导致固定公网 IP 的对端长期收不到回包、显示非直连）。收敛到 ±8，
// 与客户端端口预测范围一致，命中率不降、发包量减少约 80%。
const punchPortSpan = 8

// expandPunchEndpoints 把观测地址扩展为“精确端口 + ±1…±8”候选。
// 顺序为 exact, +1, -1, +2, -2 ...，让最可能的端口先被扫到；结果去重且保序。
func expandPunchEndpoints(endpoints []string) []string {
	out := make([]string, 0, len(endpoints)*(2*punchPortSpan+1))
	seen := make(map[string]bool, cap(out))
	add := func(s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, ep := range endpoints {
		ap, err := netip.ParseAddrPort(ep)
		if err != nil || ap.Port() == 0 || ap.Port() > 65535 {
			add(ep)
			continue
		}
		add(ep)
		base := int(ap.Port())
		for d := 1; d <= punchPortSpan; d++ {
			for _, sign := range [...]int{1, -1} {
				p := base + sign*d
				if p < 1 || p > 65535 {
					continue
				}
				add(net.JoinHostPort(ap.Addr().String(), strconv.Itoa(p)))
			}
		}
	}
	return out
}

// punchHintsLocked 为 self 计算定向打洞任务。调用方须持有 s.mu。
// 覆盖两个方向：self 上报未直连的对端（self→other），以及别人上报未直连
// self（other→self）。两种情况都要让双方在同一 at 时刻互打，所以给双方的
// hint 指向彼此，并附带服务端最新观测到的公网地址（比本地缓存更准）。
func (s *server) punchHintsLocked(self string, at int64) []model.PunchHint {
	selfSeg := segmentIDForNode(s, s.st.Nodes[self])
	wanted := map[string]bool{} // self 想连的（self→other）
	for to := range s.wantPunch[self] {
		if other := s.st.Nodes[to]; other != nil && !other.Banned && nodeOnline(other, time.Now().Unix()) &&
			segmentIDForNode(s, other) == selfSeg {
			wanted[to] = true
		}
	}
	incoming := map[string]bool{} // 想连 self 的（other→self）
	for from, m := range s.wantPunch {
		if from == self || m[self] == 0 {
			continue
		}
		if other := s.st.Nodes[from]; other != nil && !other.Banned && nodeOnline(other, time.Now().Unix()) &&
			segmentIDForNode(s, other) == selfSeg {
			incoming[from] = true
		}
	}
	// 锚点撮合：NeedP2P 节点或服务端确认的公网可达节点，作为公网锚点主动
	// 与同网段所有其他节点撮合。内网节点不必先上报 Unconnected 也能收到
	// 打向锚点的 hint——这正是一方有公网 IP 时最有效的"直接敲门"方式。
	newAnchor := func(other *nodeState) bool {
		return other != nil && other.ID != self && !other.Banned && nodeOnline(other, time.Now().Unix()) &&
			segmentIDForNode(s, other) == selfSeg &&
			(other.NeedP2P || publicDirectEndpoint(other, time.Now().Unix()) != "")
	}
	if newAnchor(s.st.Nodes[self]) {
		// self 自己是锚点：让它主动打向所有同网段在线节点。
		for id, other := range s.st.Nodes {
			if newAnchor(other) {
				continue // 两个锚点之间仍走常规互打，避免双向重复
			}
			wanted[id] = true
		}
	}
	for id, anchor := range s.st.Nodes {
		if id == self || !newAnchor(anchor) {
			continue
		}
		incoming[id] = true // 锚点想连 self，双向都会收到 hint
		wanted[id] = true
	}
	targets := make([]string, 0, len(wanted)+len(incoming))
	seen := map[string]bool{}
	for id := range wanted {
		if !seen[id] {
			seen[id] = true
			targets = append(targets, id)
		}
	}
	for id := range incoming {
		if !seen[id] {
			seen[id] = true
			targets = append(targets, id)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	now := time.Now().Unix()
	out := make([]model.PunchHint, 0, len(targets))
	for _, id := range targets {
		other := s.st.Nodes[id]
		h := model.PunchHint{TargetID: id, At: at}
		// Peer-reflexive endpoints seen by this node are the freshest mapping
		// toward the target, so they go ahead of server-observed candidates.
		h.Endpoints = append(h.Endpoints, s.prflxForLocked(self, id, now)...)
		// 服务端最近观测到的公网地址优先（IPv4 与 IPv6 都给，客户端自行选择可用族）。
		if other.Observed != "" && now-other.ObservedAt < 120 {
			h.Endpoints = append(h.Endpoints, other.Observed)
		}
		if other.ObservedV6 != "" && now-other.ObservedAt < 120 {
			h.Endpoints = append(h.Endpoints, other.ObservedV6)
		}
		if len(h.Endpoints) == 0 {
			continue
		}
		h.Endpoints = expandPunchEndpoints(h.Endpoints)
		out = append(out, h)
		s.recordPunchLocked(self, id, h.Endpoints, at)
	}
	return out
}

// handleDeregister 节点主动退出网络：删除节点并释放租约，地址立刻回到池子。
// 正常关机不走这个接口（客户端不发注销），所以重启不会换 IP。
func (s *server) handleDeregister(w http.ResponseWriter, r *http.Request, body []byte) {
	var req model.SyncReq
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, map[string]string{"error": "请求解析失败"})
		return
	}
	s.mu.Lock()
	if ns := s.st.Nodes[req.ID]; ns != nil && ns.Token == req.Token {
		delete(s.st.Nodes, req.ID)
		s.releaseLease(req.ID)
		s.cleanupRelaysLocked(req.ID)
	}
	s.mu.Unlock()
	s.save()
	writeJSON(w, map[string]string{"ok": "1"})
}

func (s *server) handleStatus(w http.ResponseWriter, r *http.Request, body []byte) {
	now := time.Now().Unix()
	s.mu.Lock()
	type item struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		IP       string `json:"ip"`
		Platform string `json:"platform"`
		Online   bool   `json:"online"`
		Observed string `json:"observed"`
	}
	out := make([]item, 0, len(s.st.Nodes))
	for _, n := range s.st.Nodes {
		out = append(out, item{n.ID, n.Name, n.IP, n.Platform, nodeOnline(n, now), n.Observed})
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	writeJSON(w, map[string]any{"count": len(out), "nodes": out})
}

// addrToU32 / u32ToAddr 用于把 IPv4 地址当作序号计算，避免手工拼字节。
func addrToU32(a netip.Addr) uint32 {
	b := a.As4()
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func u32ToAddr(u uint32) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(u >> 24), byte(u >> 16), byte(u >> 8), byte(u)})
}

// allocIPLocked 为新节点分配虚拟 IP。
// 规则：
//  1. 同一节点 ID 重连时沿用现有租约，避免每次重连换地址；
//  2. 新节点按 /24 成段顺序填充：先把 10.88.0.1~10.88.0.254 用完，再开 10.88.1.x，
//     地址在管理页和日志里成段聚集，便于人眼排查；网段本身小于 /24 时按网段本身；
//  3. 段内地址仍然随机取，不暴露节点数量或上线顺序；
//  4. 租约不再永久，节点删除/长期离线由 sweepLeases 回收。
func (s *server) allocIPLocked(id string, name string) (string, error) {
	return s.allocIPInSegmentLocked(id, name, "")
}

// allocIPInSegmentLocked 在指定网段内分配地址；segID 为空表示默认网段。
func (s *server) allocIPInSegmentLocked(id, name, segID string) (string, error) {
	seg := s.segmentByIDLocked(segID)
	if seg == nil {
		return "", errors.New("目标网段不存在")
	}
	pfx, err := netip.ParsePrefix(seg.CIDR)
	if err != nil {
		return "", err
	}
	// 防御性校验：addrToU32 只能处理 IPv4，掩码过宽/过窄也会让块计算失真。
	if !pfx.Addr().Is4() || pfx.Bits() < 8 || pfx.Bits() > 30 {
		return "", fmt.Errorf("网段 %s 非法：仅支持 IPv4 且掩码位数 8-30", seg.CIDR)
	}

	// 已有租约：同一 ID 之前分过的 IP 且仍在当前网段内，直接复用。
	// 但若该地址仍被其他在线节点引用，说明状态已冲突，不能复用，重新分配。
	if leased := s.st.Leases[id]; leased != nil && leased.IP != "" {
		a, parseErr := netip.ParseAddr(leased.IP)
		if (leased.SegmentID == "" || leased.SegmentID == seg.ID) && parseErr == nil && pfx.Contains(a) {
			if !s.ipUsedByOtherOnlineLocked(leased.IP, id) {
				// 名称快照随时间更新，便于回收日志辨认
				if name != "" && leased.Name != name {
					leased.Name = name
				}
				return leased.IP, nil
			}
			s.lg.Printf("节点 %s 的租约地址 %s 仍被其他在线节点占用，改为重新分配", id, leased.IP)
		}
	}

	// 汇总已被占用的地址：节点 + 全部租约
	used := map[string]bool{}
	for _, n := range s.st.Nodes {
		used[n.IP] = true
	}
	for _, lease := range s.st.Leases {
		used[lease.IP] = true
	}

	baseU := addrToU32(pfx.Masked().Addr())
	total := uint32(1) << (32 - pfx.Bits())
	if total <= 2 {
		return "", errors.New("地址池太小，无法分配")
	}
	// 填充块大小：默认按 /24 成段分配；网段本身比 /24 还小时按网段本身。
	blockBits := pfx.Bits()
	if blockBits < 24 {
		blockBits = 24
	}
	blockSize := uint32(1) << (32 - blockBits)
	lastU := baseU + total - 1 // 整个网段的广播地址

	for off := uint32(0); off < total; off += blockSize {
		lo := off + 1             // 跳过 10.88.x.0（网络地址）
		hi := off + blockSize - 1 // 上界排除，即跳过 10.88.x.255（广播地址）
		free := make([]uint32, 0, hi-lo)
		for i := lo; i < hi; i++ {
			u := baseU + i
			if u == baseU || u == lastU {
				continue
			}
			if !used[u32ToAddr(u).String()] {
				free = append(free, u)
			}
		}
		if len(free) == 0 {
			// 该段已满，继续下一个段（10.88.0.x -> 10.88.1.x）
			continue
		}
		offBig, err := rand.Int(rand.Reader, big.NewInt(int64(len(free))))
		if err != nil {
			return "", err
		}
		ip := u32ToAddr(free[offBig.Int64()])
		if s.st.Leases == nil {
			s.st.Leases = map[string]*leaseState{}
		}
		s.st.Leases[id] = &leaseState{IP: ip.String(), SegmentID: seg.ID, Name: name, CreatedAt: time.Now().Unix()}
		return ip.String(), nil
	}
	return "", errors.New("地址池已耗尽")
}

// ipUsedByOtherOnlineLocked 判断 ip 是否仍被除 exceptID 之外的在线节点引用。
// 调用方需持有 s.mu。
func (s *server) ipUsedByOtherOnlineLocked(ip, exceptID string) bool {
	now := time.Now().Unix()
	for id, n := range s.st.Nodes {
		if id != exceptID && n != nil && n.IP == ip && nodeOnline(n, now) {
			return true
		}
	}
	return false
}

// releaseLease 释放某个节点的租约，地址回到池子。
// 所有仍引用该 IP 的节点都被清空 IP，等待下一次心跳/注册重新分配，
// 避免租约删除后旧地址仍被在线节点占用、又被分给新节点造成双节点同 IP。
func (s *server) releaseLease(id string) {
	lease := s.st.Leases[id]
	if lease != nil {
		for _, n := range s.st.Nodes {
			if n != nil && n.IP == lease.IP {
				n.IP = ""
			}
		}
	}
	delete(s.st.Leases, id)
}

// sweepLeases 回收不再需要的租约，使租约不再"永久"：
//   - 节点记录已不存在（被删除/注销）→ 立即释放其租约；
//   - 节点离线超过 ttl 秒 → 连节点带租约一起清理，地址回到池子。
//
// 返回被回收的条数，调用方据此决定是否落盘。
func (s *server) sweepLeases(now, ttl int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := 0
	for id, lease := range s.st.Leases {
		ns := s.st.Nodes[id]
		if ns == nil {
			delete(s.st.Leases, id)
			s.cleanupRelaysLocked(id)
			s.lg.Printf("租约回收：节点 %s (%s) 已不存在，释放 %s", lease.Name, id, lease.IP)
			removed++
			continue
		}
		if ttl > 0 && ns.LastSeen > 0 && now-ns.LastSeen > ttl {
			delete(s.st.Leases, id)
			delete(s.st.Nodes, id)
			s.cleanupRelaysLocked(id)
			s.lg.Printf("租约回收：节点 %s (%s) 离线超过 %d 小时，释放 %s", ns.Name, id, ttl/3600, ns.IP)
			removed++
		}
	}
	return removed
}

// leaseJanitor 周期性回收租约。
func (s *server) leaseJanitor() {
	ttl := int64(s.cfg.LeaseTTLHours) * 3600
	// 启动先扫一次，清掉旧版本遗留的孤儿租约。
	if s.sweepLeases(time.Now().Unix(), ttl) > 0 {
		s.save()
	}
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for range t.C {
		if s.sweepLeases(time.Now().Unix(), ttl) > 0 {
			s.save()
		}
	}
}

// udpLoop 观测客户端公网地址，用于节点之间的同时打洞。
func (s *server) udpLoop() {
	s.serveUDP(s.udp, false)
}

// udpLoop6 在 IPv6 辅助通道上观测节点地址。
func (s *server) udpLoop6() {
	s.serveUDP(s.udp6, true)
}

// serveUDP 处理一个 UDP socket 的注册报到：校验身份后记录观测地址。
// isV6 决定写入 ObservedV6（IPv6）还是 Observed（IPv4）字段。
func (s *server) serveUDP(conn *net.UDPConn, isV6 bool) {
	buf := make([]byte, 65536)
	for {
		n, addr, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		if n < 12 {
			continue
		}
		// Server-relay upstream: 'L' 'Y' 'R' 1 | target(8) | origin(8) |
		// toklen(1) | token(N) | encrypted LY frame. Pure forward: the server
		// never decrypts the payload, preserving end-to-end encryption.
		if buf[0] == proto.RelayUp0 && buf[1] == proto.RelayUp1 && buf[2] == proto.RelayUp2 && buf[3] == proto.RelayEnvVer {
			s.forwardRelay(conn, buf[:n], isV6)
			continue
		}
		if buf[0] == 'L' && buf[1] == 'Y' && buf[2] == 'S' && buf[3] == 1 {
			id := hex.EncodeToString(buf[4:12])
			if !validNodeID(id) {
				continue
			}
			token := string(buf[12:n])
			// 先校验身份，未注册/令牌错误的报文不做任何观测处理。
			s.mu.Lock()
			ns := s.st.Nodes[id]
			ok := ns != nil && validNodeID(ns.ID) && ns.Token == token
			var observed string
			if ok {
				observed = s.observe(addr)
				if isV6 {
					ns.ObservedV6 = observed
				} else {
					ns.Observed = observed
				}
				ns.ObservedAt = time.Now().Unix()
				ns.LastSeen = time.Now().Unix()
			}
			s.mu.Unlock()
			if !ok {
				continue
			}
			reply := append([]byte{'L', 'Y', 'S', 2}, []byte(observed)...)
			_, _ = conn.WriteToUDPAddrPort(reply, addr)
		}
	}
}

// forwardRelay forwards an authenticated server-relay upstream frame to the
// target node's observed public address. Layout of pkt:
//
//	'L' 'Y' 'R' 1 | target(8) | origin(8) | toklen(1) | token(N) | LY frame
//
// The forwarded downstream frame is:
//
//	'L' 'Y' 'F' 1 | origin(8) | LY frame
//
// The LY frame is already end-to-end encrypted between origin and target; the
// server only authenticates the origin token and routes by target ID. A frame
// is forwarded only while the current admin configuration still authorizes
// server relaying for that target, so clearing the relay takes effect on the
// very next packet even if a client still has a cached learned route.
func (s *server) forwardRelay(conn *net.UDPConn, pkt []byte, isV6 bool) {
	if len(pkt) < proto.RelayUpHeadLen+1 {
		return
	}
	targetID := hex.EncodeToString(pkt[4:12])
	originID := hex.EncodeToString(pkt[12:20])
	tokLen := int(pkt[20])
	if tokLen <= 0 || len(pkt) < proto.RelayUpHeadLen+tokLen+1 {
		return
	}
	token := string(pkt[21 : 21+tokLen])
	frame := pkt[21+tokLen:]
	if len(frame) < 1 {
		return
	}
	now := time.Now().Unix()
	s.mu.Lock()
	origin := s.st.Nodes[originID]
	target := s.st.Nodes[targetID]
	if origin == nil || target == nil || origin.Banned || target.Banned ||
		origin.Token != token || !nodeOnline(origin, now) || !nodeOnline(target, now) {
		s.mu.Unlock()
		return
	}
	// 网段隔离：即使客户端拿到了跨段的节点 ID，服务器也绝不转发跨段流量。
	if segmentIDForNode(s, origin) != segmentIDForNode(s, target) {
		s.mu.Unlock()
		return
	}
	// Server relaying is authorized by the current admin configuration on EVERY
	// packet, so an edit takes effect immediately even if a client still holds a
	// stale learned route. Both endpoints are checked because clients learn a
	// reverse server route from the first relayed packet.
	//
	// Priority (explicit settings override the global fallback):
	//   1. Either endpoint explicitly "direct only" -> never relay, regardless
	//      of the global default switch. This is what makes "取消中继" real.
	//   2. Target/origin selects the reserved server relay -> forward.
	//   3. Target/origin selects a client relay -> the server must NOT forward
	//      (those packets travel node-to-node through the chosen relay).
	//   4. No explicit setting -> fall back to the global default switch.
	relayTarget := s.st.Relays[targetID]
	relayOrigin := s.st.Relays[originID]
	allowed := false
	switch {
	case relayTarget == proto.DirectRelayIDHex || relayOrigin == proto.DirectRelayIDHex:
		allowed = false
	case relayTarget == proto.ServerRelayIDHex:
		allowed = true
	case relayTarget != "":
		allowed = false
	case relayOrigin == proto.ServerRelayIDHex:
		allowed = true
	case relayOrigin != "":
		allowed = false
	default:
		allowed = s.st.DefaultServerRelay
	}
	if !allowed {
		s.mu.Unlock()
		return
	}
	// Choose the observed address matching this socket family. On the IPv4
	// socket prefer Observed (v4); on the IPv6 socket prefer ObservedV6.
	obs := target.Observed
	if isV6 && target.ObservedV6 != "" {
		obs = target.ObservedV6
	}
	s.mu.Unlock()
	down := make([]byte, 0, proto.RelayDownHeadLen+len(frame))
	down = append(down, proto.RelayDown0, proto.RelayDown1, proto.RelayDown2, proto.RelayEnvVer)
	raw, _ := hex.DecodeString(originID)
	for len(raw) < 8 {
		raw = append(raw, 0)
	}
	down = append(down, raw[:8]...)
	down = append(down, frame...)
	// 回源缓存：对称 NAT 目标的 observed 地址会持续漂移，按它盲发的 LYF 帧
	// 很可能到不了。把帧同时存入队列，目标节点用心跳 TCP 通道主动拉取，
	// 绕开失效的 UDP 映射。入队在 observed 缺失/族不匹配时也照常进行——这正是
	// 回源通道存在的意义。UDP 直发保留为快路径，两端都能收时按 seq 去重。
	s.enqueueRelayLocked(targetID, down)
	if obs == "" {
		return
	}
	dst, err := netip.ParseAddrPort(obs)
	if err != nil {
		return
	}
	// Skip family mismatches: an IPv6 target address cannot be written to the
	// IPv4 socket and vice versa.
	if isV6 != dst.Addr().Is6() {
		return
	}
	_, _ = conn.WriteToUDPAddrPort(down, dst)
}

// enqueueRelayLocked 把一个中继下行帧放进目标的回源队列，并顺带清理过期帧。
// 调用方不一定持有 s.mu，因此这里自行加锁。
func (s *server) enqueueRelayLocked(targetID string, down []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.relayQueue == nil {
		s.relayQueue = map[string][]queuedRelay{}
	}
	s.relayQueueSeq++
	now := time.Now()
	q := s.relayQueue[targetID]
	// 惰性清理：丢掉过期帧。
	kept := q[:0]
	for _, it := range q {
		if now.Sub(it.at) <= relayQueueTTL {
			kept = append(kept, it)
		}
	}
	q = kept
	if len(q) >= relayQueueMaxPerTarget {
		// 队列满：丢弃最旧的一帧，保证新帧仍能入队（实时性优先）。
		q = q[1:]
	}
	buf := make([]byte, len(down))
	copy(buf, down)
	s.relayQueue[targetID] = append(q, queuedRelay{seq: s.relayQueueSeq, buf: buf, at: now})
}

// handleRelayPull 处理客户端的回源拉取：返回序号大于 req.Seq 且未过期的帧。
// 走 s.auth 鉴权（网络密钥），并在 body 内用节点令牌二次校验身份。
func (s *server) handleRelayPull(w http.ResponseWriter, r *http.Request, body []byte) {
	var req model.RelayPullReq
	if err := json.Unmarshal(body, &req); err != nil || !validNodeID(req.ID) {
		writeJSON(w, model.RelayPullResp{Error: "请求解析失败"})
		return
	}
	s.mu.Lock()
	ns := s.st.Nodes[req.ID]
	if ns == nil || ns.Token == "" || ns.Token != req.Token {
		s.mu.Unlock()
		writeJSON(w, model.RelayPullResp{Error: "节点未注册或令牌失效"})
		return
	}
	now := time.Now()
	q := s.relayQueue[req.ID]
	// 清理过期帧并按序号筛选客户端尚未处理的新帧。
	kept := q[:0]
	resp := model.RelayPullResp{Seq: s.relayQueueSeq}
	for _, it := range q {
		if now.Sub(it.at) > relayQueueTTL {
			continue
		}
		kept = append(kept, it)
		if it.seq > req.Seq {
			resp.Frames = append(resp.Frames, model.QueuedRelay{Seq: it.seq, Data: it.buf})
		}
	}
	s.relayQueue[req.ID] = kept
	s.mu.Unlock()
	writeJSON(w, resp)
}

// observe 返回对端可被其它节点回连的地址（同机/回环地址改写为公网地址）。
func (s *server) observe(addr netip.AddrPort) string {
	if addr.Addr().IsLoopback() || s.localIP(addr.Addr()) {
		if pip := s.pubIP(); pip.IsValid() {
			return netip.AddrPortFrom(pip, addr.Port()).String()
		}
	}
	return addr.String()
}

// localIP 判断地址是否为本机网卡地址。
func (s *server) localIP(ip netip.Addr) bool {
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, ifc := range ifaces {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if got, ok := netip.AddrFromSlice(ipn.IP.To4()); ok && got == ip {
					return true
				}
			}
		}
	}
	return false
}

// pubIP 返回服务端配置的对外地址（不含端口）。
func (s *server) pubIP() netip.Addr {
	if s.adv == "" {
		return netip.Addr{}
	}
	if ap, err := netip.ParseAddrPort(s.adv); err == nil {
		return ap.Addr()
	}
	if ip, err := netip.ParseAddr(s.adv); err == nil {
		return ip
	}
	return netip.Addr{}
}

func (s *server) save() {
	// 先在 s.mu 下序列化快照，释放锁后再做文件 IO，避免与持有 s.mu 的路径死锁。
	s.mu.Lock()
	b, err := json.MarshalIndent(s.st, "", "  ")
	s.mu.Unlock()
	if err != nil {
		return
	}
	// 多个协程（心跳落盘、管理端操作、退出）可能同时 save，必须串行化整个
	// marshal→写 tmp→rename 过程，否则共用 .tmp 会互相覆盖/读到半截文件。
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	_ = os.MkdirAll(filepath.Dir(s.cfg.StatePath), 0o755)
	tmp := s.cfg.StatePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		_ = os.Rename(tmp, s.cfg.StatePath)
	}
}

func (s *server) load() {
	b, err := os.ReadFile(s.cfg.StatePath)
	if err != nil {
		return
	}
	// leases 单独用 RawMessage 解析，兼容早期版本的 map[string]string 格式。
	var raw struct {
		Nodes              map[string]*nodeState    `json:"nodes"`
		Leases             json.RawMessage          `json:"leases"`
		Relays             map[string]string        `json:"relays"`
		Migration          *model.MigrationInfo     `json:"migration"`
		Update             *updateState             `json:"update,omitempty"`
		DefaultServerRelay bool                     `json:"default_server_relay,omitempty"`
		MutualRelay        bool                     `json:"mutual_relay,omitempty"`
		RelayEpoch         int64                    `json:"relay_epoch,omitempty"`
		GhostPurge         *ghostPurgeState         `json:"ghost_purge,omitempty"`
		Segments           map[string]*segmentState `json:"segments,omitempty"`
		DefaultSegment     string                   `json:"default_segment,omitempty"`
		Denied             map[string]int64         `json:"denied,omitempty"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		s.lg.Printf("状态文件损坏，忽略: %v", err)
		return
	}
	st := state{Nodes: raw.Nodes, Leases: map[string]*leaseState{}, Relays: raw.Relays, Migration: raw.Migration, Update: raw.Update,
		DefaultServerRelay: raw.DefaultServerRelay, MutualRelay: raw.MutualRelay, RelayEpoch: raw.RelayEpoch, GhostPurge: raw.GhostPurge,
		Segments: raw.Segments, DefaultSegment: raw.DefaultSegment, Denied: raw.Denied}
	if st.Nodes == nil {
		st.Nodes = map[string]*nodeState{}
	}
	if len(raw.Leases) > 0 {
		// 先尝试新格式 map[string]*leaseState，失败再尝试旧格式 map[string]string。
		var modern map[string]*leaseState
		if json.Unmarshal(raw.Leases, &modern) == nil {
			st.Leases = modern
		} else {
			var legacy map[string]string
			if json.Unmarshal(raw.Leases, &legacy) == nil {
				for id, ip := range legacy {
					st.Leases[id] = &leaseState{IP: ip}
				}
			}
		}
	}
	if st.Leases == nil {
		st.Leases = map[string]*leaseState{}
	}
	if st.Relays == nil {
		st.Relays = map[string]string{}
	}
	s.st = &st
	s.ensureSegmentsLocked()
	// 老版本状态文件可能没有 created_at：用已有的首次心跳记录补齐显示。
	// 同时把当前在册节点的 IP 继承为租约，升级后这些 IP 不会被分给新节点。
	for id, n := range st.Nodes {
		if n == nil {
			delete(st.Nodes, id)
			continue
		}
		if n.CreatedAt == 0 && n.LastSeen > 0 {
			n.CreatedAt = n.LastSeen
		}
		if st.Leases[id] == nil && n.IP != "" {
			st.Leases[id] = &leaseState{IP: n.IP, SegmentID: st.DefaultSegment, Name: n.Name, CreatedAt: n.CreatedAt}
		} else if lease := st.Leases[id]; lease != nil && lease.Name == "" {
			lease.Name = n.Name
		}
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(b)
}

var _ = fmt.Sprintf
