// lynet-server 是 lynet 的公网协调服务器：负责节点注册、虚拟 IP 分配、
// 心跳与公网地址交换（供客户端同时打洞）。数据面不经过服务器。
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
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"lynet/internal/model"
)

// Version 服务端版本。
const Version = "1.0.0"

// onlineTimeout 节点心跳超时。客户端每 10 秒同步一次、每 15 秒 UDP 注册一次，
// 30 秒足以判定离线，同时允许少量丢包；旧值 45 秒偏保守。
const onlineTimeout = int64(30)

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
}

type nodeState struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Platform   string   `json:"platform"`
	PubKey     string   `json:"pubkey"`
	IP         string   `json:"ip"`
	Token      string   `json:"token"`
	UDPPort    int      `json:"udp_port"`
	LastSeen   int64    `json:"last_seen"`
	Local      []string `json:"local"`
	Observed   string   `json:"observed"`
	Banned     bool     `json:"banned"`
	CustomName bool     `json:"custom_name"`
	ObservedAt int64    `json:"observed_at"`
	CreatedAt  int64    `json:"created_at"`
}

// leaseState 永久租约：节点注销/删除后 IP 仍归该 ID，直到管理员手动释放。
type leaseState struct {
	IP        string `json:"ip"`
	Name      string `json:"name,omitempty"`       // 节点名称快照，节点删除后仍可辨认
	CreatedAt int64  `json:"created_at,omitempty"` // 租约创建时间
}

type state struct {
	Nodes  map[string]*nodeState  `json:"nodes"`
	Leases map[string]*leaseState `json:"leases"` // nodeID -> 永久租约
}

type server struct {
	cfg   Config
	mu    sync.Mutex
	st    *state
	udp   *net.UDPConn
	adv   string
	lg    *log.Logger
	admin *adminAccount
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
		Listen:      "0.0.0.0:7788",
		CIDR:        "10.88.0.0/16",
		StatePath:   "/var/lib/lynet/state.json",
		AdminListen: "0.0.0.0:19999",
	}
	if b, err := os.ReadFile(*cfgPath); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil {
			lg.Fatalf("解析配置失败: %v", err)
		}
	} else if !os.IsNotExist(err) {
		lg.Fatalf("读取配置失败: %v", err)
	}
	if cfg.Secret == "" {
		lg.Fatalf("配置缺少 secret")
	}
	if _, err := netip.ParsePrefix(cfg.CIDR); err != nil {
		lg.Fatalf("cidr 非法: %v", err)
	}

	s := &server{cfg: cfg, lg: lg, st: &state{Nodes: map[string]*nodeState{}}}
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
	go s.udpLoop()

	if err := s.startAdmin(); err != nil {
		lg.Printf("警告: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/register", s.auth(s.handleRegister))
	mux.HandleFunc("/api/sync", s.auth(s.handleSync))
	mux.HandleFunc("/api/deregister", s.auth(s.handleDeregister))
	mux.HandleFunc("/api/status", s.auth(s.handleStatus))
	mux.HandleFunc("/api/ping", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "version": Version, "time": time.Now().Unix()})
	})
	// 免密钥加入：客户端安装脚本只给服务器地址即可自动领取网络密钥
	mux.HandleFunc("/api/join", func(w http.ResponseWriter, r *http.Request) {
		if !s.openJoin() {
			http.Error(w, `{"error":"open_join disabled"}`, http.StatusForbidden)
			return
		}
		lg.Printf("节点请求加入网络（自动领取密钥），来源 %s", r.RemoteAddr)
		writeJSON(w, map[string]any{"ok": true, "secret": cfg.Secret, "cidr": cfg.CIDR, "advertise": s.adv, "version": Version})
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

func (s *server) handleRegister(w http.ResponseWriter, r *http.Request, body []byte) {
	var req model.RegisterReq
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, model.RegisterResp{Error: "请求解析失败"})
		return
	}
	if len(req.ID) != 16 || req.PubKey == "" {
		writeJSON(w, model.RegisterResp{Error: "节点 ID 或公钥非法"})
		return
	}
	s.mu.Lock()
	ns := s.st.Nodes[req.ID]
	if ns != nil && ns.Banned {
		s.mu.Unlock()
		writeJSON(w, model.RegisterResp{Error: "该节点已被管理员禁用"})
		return
	}
	if ns == nil {
		ip, err := s.allocIPLocked(req.ID, req.Name)
		if err != nil {
			s.mu.Unlock()
			writeJSON(w, model.RegisterResp{Error: err.Error()})
			return
		}
		ns = &nodeState{
			ID:        req.ID,
			IP:        ip,
			Token:     randHex(16),
			CreatedAt: time.Now().Unix(),
		}
		s.st.Nodes[req.ID] = ns
		s.lg.Printf("新节点注册 %s (%s) -> %s", req.Name, req.ID, ip)
	}
	ns.Name = req.Name
	ns.Platform = req.Platform
	ns.PubKey = req.PubKey
	ns.UDPPort = req.UDPPort
	ns.LastSeen = time.Now().Unix()
	ip, token := ns.IP, ns.Token
	s.mu.Unlock()
	s.save()

	writeJSON(w, model.RegisterResp{Token: token, IP: ip, CIDR: s.cfg.CIDR, ServerUDP: s.adv})
}

func (s *server) handleSync(w http.ResponseWriter, r *http.Request, body []byte) {
	var req model.SyncReq
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, model.SyncResp{Error: "请求解析失败"})
		return
	}
	s.mu.Lock()
	ns := s.st.Nodes[req.ID]
	if ns == nil || req.Token == "" || ns.Token != req.Token {
		s.mu.Unlock()
		writeJSON(w, model.SyncResp{Error: "节点未注册或令牌失效"})
		return
	}
	if ns.Banned {
		ns.LastSeen = 0
		s.mu.Unlock()
		writeJSON(w, model.SyncResp{Error: "该节点已被管理员禁用"})
		return
	}
	lease := s.st.Leases[req.ID]
	// 租约被管理端释放、或网段调整过（例如从 10.88 迁移），在下次心跳重新分配新地址，
	// 让「释放IP」对在线客户端也能真正生效（约 10 秒后热更新）。
	if lease == nil || lease.IP == "" || !s.inCIDRLocked(ns.IP) || lease.IP != ns.IP {
		if newIP, err := s.allocIPLocked(req.ID, ns.Name); err == nil {
			s.lg.Printf("节点 %s 的地址 %s 租约失效/网段变更，重新分配为 %s", ns.Name, ns.IP, newIP)
			ns.IP = newIP
		}
	}
	ns.LastSeen = time.Now().Unix()
	ns.Local = req.LocalEndpoints
	if req.Name != "" && !ns.CustomName {
		ns.Name = req.Name
	}
	if req.PubKey != "" {
		ns.PubKey = req.PubKey
	}
	now := time.Now().Unix()
	resp := model.SyncResp{IP: ns.IP, CIDR: s.cfg.CIDR, ServerUDP: s.adv, Now: now}
	for id, other := range s.st.Nodes {
		if id == req.ID {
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
		pi.Endpoints = append(pi.Endpoints, other.Local...)
		resp.Peers = append(resp.Peers, pi)
	}
	s.mu.Unlock()
	sort.Slice(resp.Peers, func(i, j int) bool { return resp.Peers[i].ID < resp.Peers[j].ID })
	writeJSON(w, resp)
}

func (s *server) handleDeregister(w http.ResponseWriter, r *http.Request, body []byte) {
	var req model.SyncReq
	_ = json.Unmarshal(body, &req)
	s.mu.Lock()
	if ns := s.st.Nodes[req.ID]; ns != nil && ns.Token == req.Token {
		delete(s.st.Nodes, req.ID)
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

// allocIPLocked 为新节点分配虚拟 IP。
// 规则：1) 同一节点 ID 重连时优先复用其永久租约；2) 新节点从可用地址中随机取一个，
// 而不是从 .2 开始顺序分配；3) 分配结果写入 Leases 永久保留，节点注销/删除后不回收。
func (s *server) allocIPLocked(id string, name string) (string, error) {
	pfx, err := netip.ParsePrefix(s.cfg.CIDR)
	if err != nil {
		return "", err
	}
	base := pfx.Masked().Addr()

	// 永久租约：同一 ID 之前分过的 IP 且仍在当前网段内，直接复用
	if leased := s.st.Leases[id]; leased != nil && leased.IP != "" {
		if a, err := netip.ParseAddr(leased.IP); err == nil && pfx.Contains(a) {
			// 名称快照随时间更新，便于租约列表辨认已删除的节点
			if name != "" && leased.Name != name {
				leased.Name = name
			}
			return leased.IP, nil
		}
	}

	// 汇总已被占用的地址：在线节点 + 全部永久租约
	used := map[string]bool{}
	for _, n := range s.st.Nodes {
		used[n.IP] = true
	}
	for _, lease := range s.st.Leases {
		used[lease.IP] = true
	}

	b := base.As4()
	limit := 1 << (32 - pfx.Bits())
	// 可用区间 [2, limit-2]，即排除网络地址、base+1 保留位与广播地址。
	span := limit - 3
	if span <= 0 {
		return "", errors.New("地址池太小，无法分配")
	}
	// 用 crypto/rand 生成随机偏移，从随机位置起环形扫描到第一个空闲地址，
	// 保证分配结果分散、不按 .2/.3/.4 顺序增长。
	offBig, err := rand.Int(rand.Reader, big.NewInt(int64(span)))
	if err != nil {
		return "", err
	}
	start := 2 + int(offBig.Int64())
	for k := 0; k < span; k++ {
		i := 2 + (start-2+k)%span
		ip := netip.AddrFrom4([4]byte{b[0], b[1], byte(i >> 8), byte(i)})
		if !used[ip.String()] {
			if s.st.Leases == nil {
				s.st.Leases = map[string]*leaseState{}
			}
			s.st.Leases[id] = &leaseState{IP: ip.String(), Name: name, CreatedAt: time.Now().Unix()}
			return ip.String(), nil
		}
	}
	return "", errors.New("地址池已耗尽")
}

// releaseLease 仅供管理端显式释放永久租约使用（客户端注销不会调用）。
func (s *server) releaseLease(id string) {
	delete(s.st.Leases, id)
}

// udpLoop 只观测客户端公网地址（供打洞）并回带观测结果，不转发任何节点间数据。
func (s *server) udpLoop() {
	buf := make([]byte, 65536)
	for {
		n, addr, err := s.udp.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		if n < 12 {
			continue
		}
		switch {
		case buf[0] == 'L' && buf[1] == 'Y' && buf[2] == 'S' && buf[3] == 1:
			id := hex.EncodeToString(buf[4:12])
			token := string(buf[12:n])
			observed := s.observe(addr)
			s.mu.Lock()
			ns := s.st.Nodes[id]
			ok := ns != nil && ns.Token == token
			if ok {
				ns.Observed = observed
				ns.ObservedAt = time.Now().Unix()
				ns.LastSeen = time.Now().Unix()
			}
			s.mu.Unlock()
			if !ok {
				continue
			}
			reply := append([]byte{'L', 'Y', 'S', 2}, []byte(observed)...)
			_, _ = s.udp.WriteToUDPAddrPort(reply, addr)
		}
	}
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
	s.mu.Lock()
	b, err := json.MarshalIndent(s.st, "", "  ")
	s.mu.Unlock()
	if err != nil {
		return
	}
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
		Nodes  map[string]*nodeState `json:"nodes"`
		Leases json.RawMessage       `json:"leases"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		s.lg.Printf("状态文件损坏，忽略: %v", err)
		return
	}
	st := state{Nodes: raw.Nodes, Leases: map[string]*leaseState{}}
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
	s.st = &st
	// 老版本状态文件可能没有 created_at：用已有的首次心跳记录补齐显示。
	// 同时把当前在册节点的 IP 作为永久租约继承，升级后这些 IP 不会被随机分配给新节点。
	for id, n := range st.Nodes {
		if n.CreatedAt == 0 && n.LastSeen > 0 {
			n.CreatedAt = n.LastSeen
		}
		if st.Leases[id] == nil && n.IP != "" {
			st.Leases[id] = &leaseState{IP: n.IP, Name: n.Name, CreatedAt: n.CreatedAt}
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
