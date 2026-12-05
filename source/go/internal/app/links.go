package app

// 多链路管理：每条链路 = 一个心跳服务器 + 一个虚拟网段 + 独立 TUN/UDP/身份。
// 同一客户端可以同时连接多个服务器、加入多个网段；不同网段的 TUN 与路由互不重叠。

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"lynet/internal/cfg"
	"lynet/internal/ctl"
	"lynet/internal/discover"
	"lynet/internal/node"
)

// Link 是一条链路的持久化描述。
type Link struct {
	ID          string `json:"id"`
	Server      string `json:"server"`
	Secret      string `json:"secret"`
	Name        string `json:"name"`
	SegmentName string `json:"segment_name,omitempty"`
	Iface       string `json:"iface,omitempty"`
	Listen      int    `json:"listen,omitempty"`
	Token       string `json:"token,omitempty"`
	CIDR        string `json:"cidr,omitempty"`
}

type linkStore struct {
	mu    sync.Mutex
	path  string
	Links []Link `json:"links"`
}

func loadLinkStore(path string, base *cfg.Config) (*linkStore, error) {
	st := &linkStore{path: path}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, st); err != nil {
			return nil, fmt.Errorf("解析链路配置失败: %w", err)
		}
	}
	if len(st.Links) == 0 {
		st.Links = []Link{{
			ID: "default", Server: base.Server, Secret: base.Secret, Name: base.Name,
			Iface: base.Iface, Listen: base.Listen, Token: base.Token,
		}}
		if err := st.saveLocked(); err != nil {
			return nil, err
		}
	}
	return st, nil
}

func (s *linkStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, b, 0o600)
}

func (s *linkStore) add(l Link) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.Links {
		if existing.ID == l.ID {
			return errors.New("链路已存在")
		}
	}
	s.Links = append(s.Links, l)
	return s.saveLocked()
}

func (s *linkStore) remove(id string) (Link, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, l := range s.Links {
		if l.ID == id {
			s.Links = append(s.Links[:i], s.Links[i+1:]...)
			_ = s.saveLocked()
			return l, true
		}
	}
	return Link{}, false
}

func (s *linkStore) setCIDR(id, cidr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.Links {
		if s.Links[i].ID == id && s.Links[i].CIDR != cidr {
			s.Links[i].CIDR = cidr
			_ = s.saveLocked()
			return
		}
	}
}

// Manager 管理所有运行中的链路，并实现本地控制接口所需的操作。
type Manager struct {
	base  cfg.Config
	ident *cfg.Identity
	priv  *ecdh.PrivateKey
	lg    *log.Logger
	store *linkStore

	mu    sync.Mutex
	nodes map[string]*node.Node
	stop  chan struct{}
	http  *http.Client
}

// NewManager 从基础配置加载/创建链路清单。
func NewManager(cfgPath string, lg *log.Logger) (*Manager, error) {
	base, err := cfg.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	ident, priv, err := cfg.LoadOrCreateIdentity(base.DataDir)
	if err != nil {
		return nil, fmt.Errorf("加载身份失败: %w", err)
	}
	store, err := loadLinkStore(filepath.Join(base.DataDir, "links.json"), base)
	if err != nil {
		return nil, err
	}
	return &Manager{base: *base, ident: ident, priv: priv, lg: lg, store: store,
		nodes: map[string]*node.Node{}, stop: make(chan struct{}),
		http: &http.Client{Timeout: 12 * time.Second}}, nil
}

// Start 启动清单中的全部链路。单条失败不影响其它链路。
func (m *Manager) Start() error {
	for _, l := range m.snapshotLinks() {
		if err := m.startLink(l); err != nil {
			m.lg.Printf("链路 %s 启动失败: %v", l.ID, err)
		}
	}
	go m.monitor()
	return nil
}

func (m *Manager) snapshotLinks() []Link {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	return append([]Link(nil), m.store.Links...)
}

// FirstNode 返回主链路，供托盘和代理模式使用。
func (m *Manager) FirstNode() *node.Node {
	for _, l := range m.snapshotLinks() {
		m.mu.Lock()
		n := m.nodes[l.ID]
		m.mu.Unlock()
		if n != nil {
			return n
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.nodes {
		return n
	}
	return nil
}

func (m *Manager) derivedIdentity(key string) *cfg.Identity {
	sum := sha256.Sum256([]byte(m.ident.ID + "|" + key))
	return &cfg.Identity{ID: hex.EncodeToString(sum[:8]), PrivKey: m.ident.PrivKey, PubKey: m.ident.PubKey}
}

func (m *Manager) linkConfigPath(id string) string {
	return filepath.Join(m.base.DataDir, "links", sanitizeID(id)+".json")
}

func sanitizeID(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteString("_")
		}
	}
	return b.String()
}

func (m *Manager) configForLink(l Link) (*cfg.Config, *cfg.Identity, error) {
	path := m.linkConfigPath(l.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, nil, err
	}
	if _, err := os.Stat(path); err != nil {
		// 从基础配置复制全部字段，只覆盖链路相关项，保证新增配置项自动继承。
		raw, err := json.Marshal(m.base)
		if err != nil {
			return nil, nil, err
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, nil, err
		}
		put := func(key, value string) {
			b, _ := json.Marshal(value)
			obj[key] = b
		}
		put("server", l.Server)
		put("secret", l.Secret)
		put("name", l.Name)
		put("token", l.Token)
		put("segment_name", l.SegmentName)
		put("link_id", l.ID)
		put("iface", l.Iface)
		put("data_dir", filepath.Join(m.base.DataDir, "links", sanitizeID(l.ID)))
		if l.Listen > 0 {
			obj["listen"] = []byte(strconv.Itoa(l.Listen))
		}
		out, err := json.MarshalIndent(obj, "", "  ")
		if err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(path, out, 0o600); err != nil {
			return nil, nil, err
		}
	}
	c, err := cfg.Load(path)
	if err != nil {
		return nil, nil, err
	}
	return c, m.derivedIdentity(l.Server + "|" + l.SegmentName + "|" + l.ID), nil
}

func (m *Manager) startLink(l Link) error {
	c, ident, err := m.configForLink(l)
	if err != nil {
		return err
	}
	n, err := node.New(c, ident, m.priv, m.lg)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if old := m.nodes[l.ID]; old != nil {
		old.Stop()
	}
	m.nodes[l.ID] = n
	m.mu.Unlock()
	go func() { _ = n.Start() }()
	m.lg.Printf("链路 %s 已启动：服务器 %s，网段名 %q", l.ID, l.Server, l.SegmentName)
	return nil
}

func (m *Manager) stopLink(id string) {
	m.mu.Lock()
	n := m.nodes[id]
	delete(m.nodes, id)
	m.mu.Unlock()
	if n != nil {
		n.Stop()
	}
}

// Stop 停止全部链路。
func (m *Manager) Stop() {
	select {
	case <-m.stop:
	default:
		close(m.stop)
	}
	m.mu.Lock()
	nodes := make([]*node.Node, 0, len(m.nodes))
	for _, n := range m.nodes {
		nodes = append(nodes, n)
	}
	m.nodes = map[string]*node.Node{}
	m.mu.Unlock()
	for _, n := range nodes {
		n.Stop()
	}
}

// Statuses 返回所有链路的实时状态。
func (m *Manager) Statuses() []node.Status {
	m.mu.Lock()
	nodes := make([]*node.Node, 0, len(m.nodes))
	order := m.snapshotLinks()
	m.mu.Unlock()
	out := make([]node.Status, 0, len(nodes))
	seen := map[string]bool{}
	for _, l := range order {
		m.mu.Lock()
		n := m.nodes[l.ID]
		m.mu.Unlock()
		if n != nil {
			out = append(out, n.Snapshot())
			seen[l.ID] = true
		}
	}
	m.mu.Lock()
	for id, n := range m.nodes {
		if !seen[id] {
			out = append(out, n.Snapshot())
		}
	}
	m.mu.Unlock()
	return out
}

// Links 返回管理命令展示用的链路列表。
func (m *Manager) Links() []ctl.LinkInfo {
	links := m.snapshotLinks()
	out := make([]ctl.LinkInfo, 0, len(links))
	for _, l := range links {
		item := ctl.LinkInfo{ID: l.ID, Server: l.Server, SegmentName: l.SegmentName, CIDR: l.CIDR}
		m.mu.Lock()
		n := m.nodes[l.ID]
		m.mu.Unlock()
		if n != nil {
			st := n.Snapshot()
			item.CIDR = st.CIDR
			item.IP = st.VirtualIP
			item.Connected = st.ServerConnected
		}
		out = append(out, item)
	}
	return out
}

// ErrDuplicateSegment 表示本地已有同名网段，需要用户决定更换网段或退出当前网段。
type ErrDuplicateSegment struct {
	LinkID string
	CIDR   string
}

func (e *ErrDuplicateSegment) Error() string {
	return fmt.Sprintf("LYNET_DUP:IP 网段冲突：本地链路 %s 已加入 %s，请更换网段名称或退出当前网段后重试", e.LinkID, e.CIDR)
}

// localDuplicate 检查本地是否已有同 CIDR 的链路。
func (m *Manager) localDuplicate(cidr string) *ErrDuplicateSegment {
	if cidr == "" {
		return nil
	}
	for _, l := range m.Links() {
		if strings.EqualFold(l.CIDR, cidr) {
			return &ErrDuplicateSegment{LinkID: l.ID, CIDR: cidr}
		}
	}
	return nil
}

func (m *Manager) nextIDs() (string, string, int) {
	links := m.snapshotLinks()
	usedPort := map[int]bool{}
	for _, l := range links {
		usedPort[l.Listen] = true
	}
	port := m.base.Listen
	if port <= 0 {
		port = 7789
	}
	for usedPort[port] {
		port++
	}
	if port > 65535 {
		port = 0 // 0 表示由系统分配，避免端口耗尽时彻底无法加入。
	}
	usedIface := map[string]bool{}
	for _, l := range links {
		usedIface[l.Iface] = true
	}
	iface := m.base.Iface
	for n := 0; usedIface[iface]; n++ {
		iface = fmt.Sprintf("%s%d", m.base.Iface, n+1)
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d", iface, port, time.Now().UnixNano())))
	return hex.EncodeToString(sum[:6]), iface, port
}

// joinTarget 是查到的入网目标：网段位于哪台心跳服务器、对应密钥与 CIDR。
type joinTarget struct {
	Server string
	Secret string
	CIDR   string
}

// findJoinTarget 在所有已连接的心跳服务器上按名称查找网段。
// 同一服务器/密钥只查一次；找不到时汇总最后一次错误，便于用户判断。
func (m *Manager) findJoinTarget(links []Link, name string, resolve func(server, secret, name string) (string, error)) (joinTarget, error) {
	seen := map[string]bool{}
	var lastErr error
	for _, l := range links {
		key := strings.ToLower(l.Server) + "|" + l.Secret
		if seen[key] {
			continue
		}
		seen[key] = true
		cidr, err := resolve(l.Server, l.Secret, name)
		if err == nil && cidr != "" {
			return joinTarget{Server: l.Server, Secret: l.Secret, CIDR: cidr}, nil
		}
		if err != nil {
			lastErr = err
		}
	}
	if lastErr != nil {
		return joinTarget{}, fmt.Errorf("在所有心跳服务器上都找不到网段 %q（最后错误：%v）", name, lastErr)
	}
	return joinTarget{}, fmt.Errorf("所有心跳服务器均未返回网段 %q 的信息", name)
}

// Join 按网段名称加入一条新链路：遍历全部心跳服务器，找到含该网段的服务器后加入。
// replace=true 时先退出与本地 CIDR 冲突的链路。
func (m *Manager) Join(name string, replace bool) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("请输入网段名称")
	}
	links := m.snapshotLinks()
	if len(links) == 0 {
		return errors.New("本机没有可用链路，请先启动 lynet")
	}
	target, err := m.findJoinTarget(links, name, m.resolveSegment)
	if err != nil {
		return err
	}
	cidr := target.CIDR
	if dup := m.localDuplicate(cidr); dup != nil {
		if !replace {
			return dup
		}
		m.lg.Printf("加入网段 %s：按用户选择退出冲突链路 %s", cidr, dup.LinkID)
		if err := m.leaveInternal(dup.LinkID); err != nil {
			return err
		}
	}
	id, iface, port := m.nextIDs()
	l := Link{ID: id, Server: target.Server, Secret: target.Secret, Name: m.base.Name,
		SegmentName: name, Iface: iface, Listen: port, CIDR: cidr}
	if err := m.store.add(l); err != nil {
		return err
	}
	if err := m.startLink(l); err != nil {
		_, _ = m.store.remove(id)
		return err
	}
	m.lg.Printf("已加入心跳服务器 %s 的网段 %s（%s）", target.Server, name, cidr)
	return nil
}

// AddServer 同时连接一个新的心跳服务器（使用其默认网段）。
func (m *Manager) AddServer(addr string, replace bool) error {
	norm, err := discover.NormalizeServer(addr, discover.DefaultPort)
	if err != nil {
		return err
	}
	for _, l := range m.snapshotLinks() {
		if strings.EqualFold(l.Server, norm) {
			return errors.New("该心跳服务器已在本地链路中")
		}
	}
	secret, cidr, err := m.joinInfo(norm)
	if err != nil {
		return err
	}
	if dup := m.localDuplicate(cidr); dup != nil {
		if !replace {
			return dup
		}
		m.lg.Printf("添加服务器 %s：按用户选择退出冲突链路 %s", norm, dup.LinkID)
		if err := m.leaveInternal(dup.LinkID); err != nil {
			return err
		}
	}
	id, iface, port := m.nextIDs()
	l := Link{ID: id, Server: norm, Secret: secret, Name: m.base.Name,
		Iface: iface, Listen: port, CIDR: cidr}
	if err := m.store.add(l); err != nil {
		return err
	}
	if err := m.startLink(l); err != nil {
		_, _ = m.store.remove(id)
		return err
	}
	return nil
}

func (m *Manager) Leave(id string) error {
	if len(m.snapshotLinks()) <= 1 {
		return errors.New("至少保留一条链路")
	}
	return m.leaveInternal(id)
}

func (m *Manager) leaveInternal(id string) error {
	l, ok := m.store.remove(id)
	if !ok {
		return errors.New("链路不存在")
	}
	m.stopLink(id)
	_ = os.Remove(m.linkConfigPath(id))
	m.lg.Printf("链路 %s 已退出网段 %s", id, l.CIDR)
	return nil
}

func (m *Manager) postJSON(server, secret, token, path string, req, out any) error {
	serverAddr, err := discover.NormalizeServer(server, discover.DefaultPort)
	if err != nil {
		return err
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequest(http.MethodPost, "http://"+serverAddr+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if secret != "" {
		httpReq.Header.Set("X-Lynet-Secret", secret)
	}
	if token != "" {
		httpReq.Header.Set("X-Lynet-Token", token)
	}
	resp, err := m.http.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("服务端返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var envelope struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &envelope); err == nil && envelope.Error != "" {
		return errors.New(envelope.Error)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (m *Manager) resolveSegment(server, secret, name string) (string, error) {
	var resp struct {
		CIDR string `json:"cidr"`
	}
	if err := m.postJSON(server, secret, "", "/api/segment", map[string]string{"name": name}, &resp); err != nil {
		return "", err
	}
	if resp.CIDR == "" {
		return "", errors.New("服务端未返回网段信息")
	}
	return resp.CIDR, nil
}

// joinInfo 读取新服务器的自动加入信息与默认网段 CIDR。
func (m *Manager) joinInfo(server string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+server+"/api/join", nil)
	if err != nil {
		return "", "", err
	}
	resp, err := m.http.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("新服务器返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var v struct {
		OK     bool   `json:"ok"`
		Secret string `json:"secret"`
		CIDR   string `json:"cidr"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return "", "", err
	}
	if v.Error != "" {
		return "", "", errors.New(v.Error)
	}
	if v.Secret == "" {
		return "", "", errors.New("新服务器未开放自动加入，需要管理员开启 open_join")
	}
	if v.CIDR == "" {
		return "", "", errors.New("新服务器未返回默认网段")
	}
	return v.Secret, v.CIDR, nil
}

// monitor 周期性同步链路地址并清理被服务端删除的客户端。
func (m *Manager) monitor() {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
			var gone []string
			for _, l := range m.snapshotLinks() {
				m.mu.Lock()
				n := m.nodes[l.ID]
				m.mu.Unlock()
				if n == nil {
					continue
				}
				st := n.Snapshot()
				if st.CIDR != "" {
					m.store.setCIDR(l.ID, st.CIDR)
				}
				if strings.Contains(st.LastError, "LYNET_DELETED") {
					gone = append(gone, l.ID)
				}
			}
			for _, id := range gone {
				m.lg.Printf("服务端已删除客户端 %s，自动退出网段", id)
				_ = m.leaveInternal(id)
			}
		}
	}
}
