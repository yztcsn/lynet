package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"lynet/internal/proto"
)

// ---------------------------------------------------------------- 管理员账户

type adminAccount struct {
	User    string `json:"user"`
	Salt    string `json:"salt"`
	Hash    string `json:"hash"`
	Key     string `json:"session_key"`
	Created int64  `json:"created"`
}

func (s *server) adminPath() string {
	return filepath.Join(filepath.Dir(s.cfg.StatePath), "admin.json")
}

func (s *server) loadAdmin() {
	b, err := os.ReadFile(s.adminPath())
	if err != nil {
		return
	}
	var a adminAccount
	if json.Unmarshal(b, &a) == nil && a.User != "" {
		s.admin = &a
	}
}

func (s *server) saveAdmin(a *adminAccount) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	_ = os.MkdirAll(filepath.Dir(s.adminPath()), 0o755)
	return os.WriteFile(s.adminPath(), b, 0o600)
}

// pbkdf2 是 PBKDF2-HMAC-SHA256 的最小实现（避免引入第三方依赖）。
func pbkdf2(password, salt []byte, iter, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hashLen := prf.Size()
	blocks := (keyLen + hashLen - 1) / hashLen
	out := make([]byte, 0, blocks*hashLen)
	u := make([]byte, hashLen)
	for b := 1; b <= blocks; b++ {
		prf.Reset()
		prf.Write(salt)
		prf.Write([]byte{byte(b >> 24), byte(b >> 16), byte(b >> 8), byte(b)})
		u = prf.Sum(u[:0])
		t := make([]byte, hashLen)
		copy(t, u)
		for n := 2; n <= iter; n++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(u[:0])
			for i := range t {
				t[i] ^= u[i]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func (s *server) hashPass(pass string) (saltB64, hashB64 string) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	h := pbkdf2([]byte(pass), salt, 120000, 32)
	return base64.StdEncoding.EncodeToString(salt), base64.StdEncoding.EncodeToString(h)
}

func (s *server) checkPass(a *adminAccount, pass string) bool {
	salt, err := base64.StdEncoding.DecodeString(a.Salt)
	if err != nil {
		return false
	}
	want, err := base64.StdEncoding.DecodeString(a.Hash)
	if err != nil {
		return false
	}
	got := pbkdf2([]byte(pass), salt, 120000, 32)
	return subtle.ConstantTimeCompare(got, want) == 1
}

func (s *server) signSession(user string) string {
	s.mu.Lock()
	key, _ := hex.DecodeString(s.admin.Key)
	s.mu.Unlock()
	exp := time.Now().Add(24 * time.Hour).Unix()
	payload := fmt.Sprintf("%s|%d", user, exp)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(payload))
	return payload + "|" + hex.EncodeToString(m.Sum(nil))
}

func (s *server) checkSession(tok string) bool {
	s.mu.Lock()
	a := s.admin
	s.mu.Unlock()
	if a == nil {
		return false
	}
	parts := strings.Split(tok, "|")
	if len(parts) != 3 {
		return false
	}
	var exp int64
	if _, err := fmt.Sscanf(parts[1], "%d", &exp); err != nil || time.Now().Unix() > exp {
		return false
	}
	if parts[0] != a.User {
		return false
	}
	key, _ := hex.DecodeString(a.Key)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(parts[0] + "|" + parts[1]))
	want := hex.EncodeToString(m.Sum(nil))
	return hmac.Equal([]byte(want), []byte(parts[2]))
}

func (s *server) authed(r *http.Request) bool {
	c, err := r.Cookie("lynet_admin")
	if err != nil {
		return false
	}
	return s.checkSession(c.Value)
}

// ---------------------------------------------------------------- 路由

func (s *server) adminMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(strings.Replace(adminHTML, "__SERVER_VERSION__", Version, 1)))
	})
	mux.HandleFunc("/api/admin/anonymous", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		init := s.admin != nil
		s.mu.Unlock()
		writeJSON(w, map[string]any{"initialized": init, "authed": s.authed(r)})
	})
	mux.HandleFunc("/api/admin/setup", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		var req struct {
			User string `json:"user"`
			Pass string `json:"pass"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, map[string]any{"error": "请求格式错误"})
			return
		}
		req.User = strings.TrimSpace(req.User)
		if len(req.User) < 2 || len(req.Pass) < 6 {
			writeJSON(w, map[string]any{"error": "用户名至少 2 位，密码至少 6 位"})
			return
		}
		s.mu.Lock()
		if s.admin != nil {
			s.mu.Unlock()
			writeJSON(w, map[string]any{"error": "管理员已存在"})
			return
		}
		salt, hash := s.hashPass(req.Pass)
		k := make([]byte, 32)
		_, _ = rand.Read(k)
		a := &adminAccount{User: req.User, Salt: salt, Hash: hash, Key: hex.EncodeToString(k), Created: time.Now().Unix()}
		err := s.saveAdmin(a)
		s.admin = a
		s.mu.Unlock()
		if err != nil {
			writeJSON(w, map[string]any{"error": "保存失败: " + err.Error()})
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "lynet_admin", Value: s.signSession(a.User), Path: "/", HttpOnly: true, MaxAge: 86400})
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/admin/login", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			User string `json:"user"`
			Pass string `json:"pass"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, map[string]any{"error": "请求格式错误"})
			return
		}
		s.mu.Lock()
		a := s.admin
		s.mu.Unlock()
		if a == nil {
			writeJSON(w, map[string]any{"error": "尚未初始化"})
			return
		}
		if req.User != a.User || !s.checkPass(a, req.Pass) {
			time.Sleep(400 * time.Millisecond)
			writeJSON(w, map[string]any{"error": "用户名或密码错误"})
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "lynet_admin", Value: s.signSession(a.User), Path: "/", HttpOnly: true, MaxAge: 86400})
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/admin/logout", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "lynet_admin", Value: "", Path: "/", MaxAge: -1})
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/admin/nodes", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(401)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		writeJSON(w, s.adminNodes())
	})
	mux.HandleFunc("/api/admin/action", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(401)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		var req struct {
			Action string   `json:"action"`
			ID     string   `json:"id"`
			IDs    []string `json:"ids"`
			Value  string   `json:"value"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, map[string]any{"error": "请求格式错误"})
			return
		}
		if req.Action == "movesegment" {
			n, err := s.adminMoveSegment(req.IDs, req.Value)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error(), "moved": n})
				return
			}
			writeJSON(w, map[string]any{"ok": true, "moved": n})
			return
		}
		if req.Action == "releaseips" {
			n, err := s.adminReleaseLeases(req.IDs)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, map[string]any{"ok": true, "released": n})
			return
		}
		if req.Action == "batchrelay" {
			n, err := s.adminBatchRelay(req.IDs, req.Value)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, map[string]any{"ok": true, "changed": n})
			return
		}
		if err := s.adminAction(req.Action, req.ID, req.Value); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/admin/delete-offline", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(401)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		removed, err := s.adminDeleteOffline()
		if err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "removed": removed})
	})
	mux.HandleFunc("/api/admin/segments", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(401)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		writeJSON(w, s.adminSegments())
	})
	mux.HandleFunc("/api/admin/leases", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(401)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		writeJSON(w, s.adminLeases())
	})
	mux.HandleFunc("/api/admin/punch", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(401)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		writeJSON(w, s.adminPunch())
	})
	s.registerMigrationRoutes(mux)
	s.registerAdminUpdateRoutes(mux)
	s.registerGhostPurgeRoutes(mux)
	return mux
}

type adminNode struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IP        string `json:"ip"`
	SegmentID string `json:"segment_id,omitempty"`
	Segment   string `json:"segment,omitempty"` // 网段 CIDR，管理端展示用
	Platform  string `json:"platform"`
	Version   string `json:"version"`
	Online    bool   `json:"online"`
	Banned    bool   `json:"banned"`
	Observed  string `json:"observed"`
	// Unconnected 是客户端自己上报的「当前未确认双向直连」的对端 ID。
	// 管理页用它从可选中继里隐藏与该节点无法直连的机器。
	Unconnected []string `json:"unconnected,omitempty"`
	Relay       string   `json:"relay,omitempty"` // relay node ID (hex), empty when direct-only
	// MutualRelay is the EFFECTIVE mutual-relay state for display: true when
	// the node actually participates (global switch on unless explicitly
	// opted out, or explicitly opted in). MutualRelayOff is the raw per-device
	// opt-out flag, so the UI can tell an explicit "off" from "follow global".
	MutualRelay    bool `json:"mutual_relay,omitempty"`
	MutualRelayOff bool `json:"mutual_relay_off,omitempty"`
	// NoRelay forbids this node from relaying for others.
	NoRelay   bool   `json:"no_relay,omitempty"`
	LastSeen  string `json:"last_seen"`
	AgeSec    int64  `json:"age_sec"`
	CreatedAt string `json:"created_at"`
}

// relayMapLocked returns the active relay routes for client sync. Reserved IDs
// ("server relay" and "explicit direct") are delivered as-is because they are
// instructions, not real nodes. Client relay routes are delivered only when the
// target and relay both exist, are enabled and are online.
// Callers must hold s.mu.
func (s *server) relayMapLocked() map[string]string {
	out := make(map[string]string, len(s.st.Relays))
	now := time.Now().Unix()
	for target, relay := range s.st.Relays {
		if target == "" || relay == "" || target == relay {
			continue
		}
		t := s.st.Nodes[target]
		if t == nil || t.Banned || !nodeOnline(t, now) {
			continue
		}
		// Reserved IDs are instructions, not real nodes: deliver them as-is.
		// Explicit direct must reach clients so they can override the global
		// default-relay fallback and their own learned relayVia routes.
		if relay == proto.ServerRelayIDHex || relay == proto.DirectRelayIDHex {
			out[target] = relay
			continue
		}
		r := s.st.Nodes[relay]
		if r == nil || r.Banned || !nodeOnline(r, now) {
			continue
		}
		// 网段隔离：跨网段节点不能互为中继。
		if segmentIDForNode(s, t) != segmentIDForNode(s, r) {
			continue
		}
		out[target] = relay
	}
	return out
}

// validateRelayLocked checks that a relay assignment cannot form a loop.
// Callers must hold s.mu.
func (s *server) validateRelayLocked(target, relay string) error {
	if target == "" || relay == "" {
		return fmt.Errorf("目标节点和中继节点都不能为空")
	}
	if target == relay {
		return fmt.Errorf("节点不能给自己做中继")
	}
	t := s.st.Nodes[target]
	if t == nil {
		return fmt.Errorf("目标节点不存在")
	}
	// Reserved sentinels are always valid: they are instructions, never part
	// of a client-side relay chain.
	if relay == proto.ServerRelayIDHex || relay == proto.DirectRelayIDHex {
		return nil
	}
	r := s.st.Nodes[relay]
	if r == nil {
		return fmt.Errorf("中继节点不存在")
	}
	if r.Banned {
		return fmt.Errorf("中继节点已被禁用")
	}
	if segmentIDForNode(s, t) != segmentIDForNode(s, r) {
		return fmt.Errorf("中继节点与目标节点不在同一网段")
	}
	seen := map[string]bool{}
	cur := relay
	for i := 0; i < 8; i++ {
		if cur == target {
			return fmt.Errorf("中继链不能成环")
		}
		if seen[cur] {
			return fmt.Errorf("中继链不能成环")
		}
		seen[cur] = true
		next := s.st.Relays[cur]
		if next == "" {
			break
		}
		cur = next
	}
	return nil
}

// cleanupRelaysLocked drops every route that references one of the given IDs.
// Callers must hold s.mu.
func (s *server) cleanupRelaysLocked(ids ...string) {
	drop := make(map[string]bool, len(ids))
	for _, id := range ids {
		drop[id] = true
	}
	changed := false
	for target, relay := range s.st.Relays {
		if drop[target] || drop[relay] {
			delete(s.st.Relays, target)
			changed = true
		}
	}
	if changed {
		s.bumpRelayEpochLocked()
	}
}

func (s *server) adminNodes() map[string]any {
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]adminNode, 0, len(s.st.Nodes))
	for id, n := range s.st.Nodes {
		an := adminNode{
			ID: id, Name: n.Name, IP: n.IP, Platform: n.Platform, Version: n.Version, Banned: n.Banned,
			Observed: n.Observed, Online: nodeOnline(n, now), Relay: s.st.Relays[id],
			SegmentID: segmentIDForNode(s, n), MutualRelay: effectiveMutualRelay(s.st.MutualRelay, n),
			MutualRelayOff: n.MutualRelayOff, NoRelay: n.NoRelay,
		}
		for peer, ts := range s.wantPunch[id] {
			if now-ts <= 40 {
				an.Unconnected = append(an.Unconnected, peer)
			}
		}
		if seg := s.segmentForNodeLocked(n); seg != nil {
			an.Segment = seg.CIDR
		}
		if n.LastSeen > 0 {
			an.LastSeen = time.Unix(n.LastSeen, 0).Format("2006-01-02 15:04:05")
			if age := now - n.LastSeen; age > 0 {
				an.AgeSec = age
			}
		}
		if n.CreatedAt > 0 {
			an.CreatedAt = time.Unix(n.CreatedAt, 0).Format("2006-01-02 15:04:05")
		}
		list = append(list, an)
	}
	sort.Slice(list, func(i, j int) bool {
		a, _ := netip.ParseAddr(list[i].IP)
		b, _ := netip.ParseAddr(list[j].IP)
		return a.Less(b)
	})
	return map[string]any{"ok": true, "cidr": s.cfg.CIDR, "nodes": list,
		"default_server_relay": s.st.DefaultServerRelay, "mutual_relay": s.st.MutualRelay,
		"server_relay_id": proto.ServerRelayIDHex,
		"direct_relay_id": proto.DirectRelayIDHex, "relay_epoch": s.st.RelayEpoch}
}

// adminLease 是管理端看到的租约条目。即使节点已被删除，租约仍会出现在这里。
type adminLease struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IP        string `json:"ip"`
	SegmentID string `json:"segment_id,omitempty"`
	CreatedAt string `json:"created_at"`
	HasNode   bool   `json:"has_node"` // 节点是否仍在册
	Online    bool   `json:"online"`
}

func (s *server) adminLeases() map[string]any {
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]adminLease, 0, len(s.st.Leases))
	for id, lease := range s.st.Leases {
		if lease == nil {
			continue
		}
		segmentID := lease.SegmentID
		if segmentID == "" {
			if n := s.st.Nodes[id]; n != nil {
				segmentID = segmentIDForNode(s, n)
			} else {
				segmentID = s.st.DefaultSegment
			}
		}
		item := adminLease{ID: id, Name: lease.Name, IP: lease.IP, SegmentID: segmentID}
		if lease.CreatedAt > 0 {
			item.CreatedAt = time.Unix(lease.CreatedAt, 0).Format("2006-01-02 15:04:05")
		}
		if n := s.st.Nodes[id]; n != nil {
			item.HasNode = true
			item.Online = nodeOnline(n, now)
			if item.Name == "" {
				item.Name = n.Name
			}
		}
		list = append(list, item)
	}
	sort.Slice(list, func(i, j int) bool {
		a, _ := netip.ParseAddr(list[i].IP)
		b, _ := netip.ParseAddr(list[j].IP)
		return a.Less(b)
	})
	return map[string]any{"ok": true, "cidr": s.cfg.CIDR, "leases": list}
}

// adminReleaseLeases 批量释放租约，地址回到池子。
func (s *server) adminReleaseLeases(ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, fmt.Errorf("未选择任何租约")
	}
	s.mu.Lock()
	released := 0
	for _, id := range ids {
		lease := s.st.Leases[id]
		if lease == nil {
			continue
		}
		s.releaseLease(id)
		released++
		s.lg.Printf("管理端：批量释放租约 %s (%s) -> %s", lease.Name, id, lease.IP)
	}
	s.mu.Unlock()
	if released > 0 {
		s.save()
	}
	return released, nil
}

// adminBatchRelay 批量修改选中节点的中继策略。
// spec 为 JSON：{"op":"setrelay|clearrelay|setnodemutualrelay|setnorelay|resetall","value":"..."}
// 一次加锁、一次 bump epoch、一次落盘；单个节点失败不影响其余节点。
func (s *server) adminBatchRelay(ids []string, spec string) (int, error) {
	if len(ids) == 0 {
		return 0, fmt.Errorf("未选择任何节点")
	}
	var req struct {
		Op    string `json:"op"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(spec), &req); err != nil {
		return 0, fmt.Errorf("批量中继参数错误")
	}
	switch req.Op {
	case "setrelay", "clearrelay", "setnodemutualrelay", "setnorelay", "resetall":
	default:
		return 0, fmt.Errorf("未知的批量中继操作")
	}
	s.mu.Lock()
	changed := 0
	var firstErr error
	for _, id := range ids {
		ns := s.st.Nodes[id]
		if ns == nil {
			continue
		}
		switch req.Op {
		case "setrelay":
			relay := strings.TrimSpace(req.Value)
			if err := s.validateRelayLocked(id, relay); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if s.st.Relays == nil {
				s.st.Relays = map[string]string{}
			}
			s.st.Relays[id] = relay
		case "clearrelay":
			if _, ok := s.st.Relays[id]; !ok {
				continue
			}
			delete(s.st.Relays, id)
		case "setnodemutualrelay":
			wantOn := req.Value == "1"
			if wantOn {
				if ns.MutualRelay && !ns.MutualRelayOff {
					continue
				}
				ns.MutualRelay = true
				ns.MutualRelayOff = false
			} else {
				if !ns.MutualRelay && ns.MutualRelayOff {
					continue
				}
				ns.MutualRelay = false
				ns.MutualRelayOff = true
			}
		case "setnorelay":
			want := req.Value == "1"
			if ns.NoRelay == want {
				continue
			}
			ns.NoRelay = want
		case "resetall":
			dirty := false
			if _, ok := s.st.Relays[id]; ok {
				delete(s.st.Relays, id)
				dirty = true
			}
			if ns.MutualRelay || ns.MutualRelayOff {
				ns.MutualRelay = false
				ns.MutualRelayOff = false
				dirty = true
			}
			if ns.NoRelay {
				ns.NoRelay = false
				dirty = true
			}
			if !dirty {
				continue
			}
		}
		changed++
	}
	if changed > 0 {
		s.bumpRelayEpochLocked()
	}
	s.mu.Unlock()
	if changed > 0 {
		s.save()
	}
	if changed == 0 && firstErr != nil {
		return 0, firstErr
	}
	s.lg.Printf("管理端：批量修改 %d 台节点的中继策略（%s）", changed, req.Op)
	return changed, nil
}

// adminDeleteOffline 删除所有离线节点并释放其租约，返回删除数量。
// 在线节点（含 30 秒宽限内）不会被删除，避免误删正在重连的客户端。
func (s *server) adminDeleteOffline() (int, error) {
	now := time.Now().Unix()
	s.mu.Lock()
	removed := 0
	for id, n := range s.st.Nodes {
		if nodeOnline(n, now) {
			continue
		}
		name, ip := n.Name, n.IP
		delete(s.st.Nodes, id)
		s.releaseLease(id)
		s.cleanupRelaysLocked(id)
		removed++
		s.lg.Printf("管理端：一键清理离线节点 %s (%s)，已释放 IP %s", name, id, ip)
	}
	s.mu.Unlock()
	if removed > 0 {
		s.save()
	}
	return removed, nil
}

func (s *server) adminAction(action, id, value string) error {
	s.mu.Lock()
	err := s.applyActionLocked(action, id, value)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.save()
	return nil
}

func (s *server) applyActionLocked(action, id, value string) error {
	ns := s.st.Nodes[id]
	switch action {
	case "rename":
		if ns == nil {
			return fmt.Errorf("节点不存在")
		}
		v := strings.TrimSpace(value)
		if v == "" || len(v) > 32 {
			return fmt.Errorf("名称长度需在 1-32 之间")
		}
		ns.Name = v
		ns.CustomName = true
		// 管理页表格以租约为基础渲染，租约名不同步会导致改完仍显示旧名字。
		if lease := s.st.Leases[id]; lease != nil {
			lease.Name = v
		}
		s.lg.Printf("管理端：%s 重命名为 %s", id, v)
	case "setip":
		if ns == nil {
			return fmt.Errorf("节点不存在")
		}
		ip, err := netip.ParseAddr(strings.TrimSpace(value))
		if err != nil || !ip.Is4() {
			return fmt.Errorf("IP 格式错误")
		}
		seg := s.segmentForNodeLocked(ns)
		pfx, err := netip.ParsePrefix(seg.CIDR)
		if err != nil || !pfx.Contains(ip) {
			return fmt.Errorf("IP 不在该客户端所属网段 %s 内", seg.CIDR)
		}
		// 与 allocIPLocked 保持一致：只排除网段地址与广播地址。
		// .1 是可用地址，不能当作保留地址拒绝。
		base := pfx.Masked().Addr()
		if !base.Is4() {
			return fmt.Errorf("IP 不在网段 %s 内", s.cfg.CIDR)
		}
		last := u32ToAddr(addrToU32(base) + (uint32(1) << (32 - pfx.Bits())) - 1)
		if ip == base || ip == last {
			return fmt.Errorf("该 IP 为保留地址")
		}
		for oid, on := range s.st.Nodes {
			if oid != id && on.IP == ip.String() {
				return fmt.Errorf("IP 已被 %s 占用", on.Name)
			}
		}
		// 其它节点的租约也可能占用该 IP（节点离线但租约未回收）
		for oid, leased := range s.st.Leases {
			if oid != id && leased != nil && leased.IP == ip.String() {
				return fmt.Errorf("IP 已被节点 %s 的租约占用", oid)
			}
		}
		old := ns.IP
		ns.IP = ip.String()
		if s.st.Leases == nil {
			s.st.Leases = map[string]*leaseState{}
		}
		lease := s.st.Leases[id]
		if lease == nil {
			lease = &leaseState{CreatedAt: time.Now().Unix()}
			s.st.Leases[id] = lease
		}
		lease.IP = ip.String()
		lease.SegmentID = ns.SegmentID
		lease.Name = ns.Name
		s.lg.Printf("管理端：%s 的 IP 由 %s 改为 %s", id, old, ns.IP)
	case "delete":
		if ns == nil {
			return fmt.Errorf("节点不存在")
		}
		// 删除节点同时列入拒绝名单：客户端下次心跳会被明确告知退出网段，
		// 并且不再允许用同一身份重新申请网段。管理员可在网段页恢复。
		if s.st.Denied == nil {
			s.st.Denied = map[string]int64{}
		}
		s.st.Denied[id] = time.Now().Unix()
		delete(s.st.Nodes, id)
		s.releaseLease(id)
		s.cleanupRelaysLocked(id)
		s.lg.Printf("管理端：删除节点 %s (%s)，已释放 IP %s 并禁止重新申请网段", ns.Name, id, ns.IP)
	case "restore":
		if _, ok := s.st.Denied[id]; !ok {
			return fmt.Errorf("该客户端不在拒绝名单中")
		}
		delete(s.st.Denied, id)
		s.lg.Printf("管理端：恢复客户端 %s 的入网资格", id)
	case "deletedenied":
		var ids []string
		if err := json.Unmarshal([]byte(value), &ids); err != nil || len(ids) == 0 {
			return fmt.Errorf("批量删除记录参数错误")
		}
		removed := 0
		for _, deniedID := range ids {
			if _, ok := s.st.Denied[deniedID]; ok {
				delete(s.st.Denied, deniedID)
				removed++
			}
		}
		if removed == 0 {
			return fmt.Errorf("所选记录不存在")
		}
		s.lg.Printf("管理端：批量删除 %d 条拒绝记录", removed)
	case "releaseip":
		// 显式释放租约；节点若在线，下一次心跳会重新分配地址。
		// 节点可能已被删除（孤儿租约），ns 为 nil 时不能取 ns.Name。
		lease := s.st.Leases[id]
		if lease == nil {
			return fmt.Errorf("该节点没有租约")
		}
		name := lease.Name
		if name == "" && ns != nil {
			name = ns.Name
		}
		s.releaseLease(id)
		s.lg.Printf("管理端：释放节点 %s (%s) 的 IP %s", name, id, lease.IP)
	case "ban":
		if ns == nil {
			return fmt.Errorf("节点不存在")
		}
		ns.Banned = value == "1"
		// 禁用时清掉在线状态，客户端下次同步即被拒绝
		if ns.Banned {
			ns.LastSeen = 0
			// 禁用节点可能正被其它节点用作中继，清掉相关路由并通知客户端。
			s.cleanupRelaysLocked(id)
		}
		s.bumpRelayEpochLocked()
		s.lg.Printf("管理端：%s 禁用状态 = %v", ns.Name, ns.Banned)
	case "setrelay":
		relay := strings.TrimSpace(value)
		if err := s.validateRelayLocked(id, relay); err != nil {
			return err
		}
		if s.st.Relays == nil {
			s.st.Relays = map[string]string{}
		}
		s.st.Relays[id] = relay
		s.bumpRelayEpochLocked()
		label := relay
		switch relay {
		case proto.ServerRelayIDHex:
			label = "服务器中继"
		case proto.DirectRelayIDHex:
			label = "直连（禁用中继）"
		}
		s.lg.Printf("管理端：节点 %s (%s) 的流量指定由 %s 中继", ns.Name, id, label)
	case "setdefaultrelay":
		want := value == "1"
		if s.st.DefaultServerRelay == want {
			break
		}
		s.st.DefaultServerRelay = want
		s.bumpRelayEpochLocked()
		s.lg.Printf("管理端：默认服务器中继 = %v", s.st.DefaultServerRelay)
	case "setmutualrelay":
		// 全局相互中继开关：为所有节点按最小延迟自动挑选中继。
		want := value == "1"
		if s.st.MutualRelay == want {
			break
		}
		s.st.MutualRelay = want
		s.bumpRelayEpochLocked()
		s.lg.Printf("管理端：全局相互中继 = %v", s.st.MutualRelay)
	case "setnodemutualrelay":
		// 设备级相互中继 tri-state：开=显式开启(覆盖全局关)，关=显式关闭
		// (覆盖全局开)。点击胶囊传的是"当前有效状态的取反"，所以显式
		// 关要写 MutualRelayOff，而不是简单清 MutualRelay——否则全局开时
		// 又会被跟着点亮。
		if ns == nil {
			return fmt.Errorf("节点不存在")
		}
		wantOn := value == "1"
		if wantOn {
			if ns.MutualRelay && !ns.MutualRelayOff {
				break
			}
			ns.MutualRelay = true
			ns.MutualRelayOff = false
		} else {
			if !ns.MutualRelay && ns.MutualRelayOff {
				break
			}
			ns.MutualRelay = false
			ns.MutualRelayOff = true
		}
		s.bumpRelayEpochLocked()
		s.lg.Printf("管理端：节点 %s (%s) 的相互中继显式设为 %v", ns.Name, id, wantOn)
	case "setnorelay":
		// 不当中继：禁止该节点为别人转发，不影响别人为它转发。
		if ns == nil {
			return fmt.Errorf("节点不存在")
		}
		want := value == "1"
		if ns.NoRelay == want {
			break
		}
		ns.NoRelay = want
		s.bumpRelayEpochLocked()
		s.lg.Printf("管理端：节点 %s (%s) 的「不当中继」 = %v", ns.Name, id, ns.NoRelay)
	case "createsegment":
		name, mid := value, -1
		if strings.HasPrefix(strings.TrimSpace(value), "{") {
			var spec struct {
				Name string `json:"name"`
				Mid  int    `json:"mid"`
			}
			if err := json.Unmarshal([]byte(value), &spec); err != nil {
				return fmt.Errorf("创建网段参数错误：%w", err)
			}
			name, mid = spec.Name, spec.Mid
		}
		seg, err := s.createSegmentLockedAt(name, mid)
		if err != nil {
			return err
		}
		_ = seg
	case "renamesegment":
		if err := s.renameSegmentLocked(id, value); err != nil {
			return err
		}
	case "setdefaultsegment":
		if err := s.setDefaultSegmentLocked(value); err != nil {
			return err
		}
	case "deletesegment":
		if err := s.deleteSegmentLocked(id); err != nil {
			return err
		}
	case "clearrelay":
		// "Follow default": remove the per-node override so the global default
		// server-relay switch applies. This is intentionally different from
		// "direct only", which stores the explicit DirectRelayID sentinel.
		if s.st.Relays == nil {
			s.st.Relays = map[string]string{}
		}
		if _, existed := s.st.Relays[id]; existed {
			delete(s.st.Relays, id)
			s.bumpRelayEpochLocked()
		}
		s.lg.Printf("管理端：节点 %s (%s) 的中继设置改为「跟随默认」", ns.Name, id)
	default:
		return fmt.Errorf("未知操作")
	}
	return nil
}

func (s *server) startAdmin() error {
	s.loadAdmin()
	s.startPunchLogCleanup()
	addr := s.cfg.AdminListen
	if addr == "" {
		addr = fmt.Sprintf("127.0.0.1:%d", 19999)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("Web 管理端口监听失败 %s: %w", addr, err)
	}
	srv := &http.Server{Handler: s.adminMux(), ReadHeaderTimeout: 10 * time.Second}
	s.lg.Printf("Web 管理端已启动: http://%s（默认仅本机可访问，首次使用请在浏览器打开该地址初始化管理员账户；如需对外开放请显式配置 admin_listen）", addr)
	go func() {
		if err := srv.Serve(ln); err != nil {
			s.lg.Printf("Web 管理端退出: %v", err)
		}
	}()
	return nil
}

const adminHTML = `<!DOCTYPE html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>lynet 管理控制台</title>
<style>
*{box-sizing:border-box}
body{margin:0;font-family:-apple-system,"Segoe UI","Microsoft YaHei",sans-serif;background:#050810;color:#d8f6ff;
 background-image:linear-gradient(rgba(34,211,238,.035) 1px,transparent 1px),linear-gradient(90deg,rgba(34,211,238,.035) 1px,transparent 1px);
 background-size:28px 28px}
a{color:#22d3ee;text-shadow:0 0 8px rgba(34,211,238,.5)}
.wrap{max-width:1360px;margin:16px auto;padding:0 12px;min-height:calc(100vh - 32px);display:flex;flex-direction:column}
#app{flex:1 0 auto;display:flex;flex-direction:column}
.card{background:linear-gradient(180deg,rgba(11,20,34,.96),rgba(7,13,25,.96));border:1px solid #1c4a5c;border-radius:4px;padding:16px;box-shadow:0 0 18px rgba(34,211,238,.08),inset 0 0 30px rgba(34,211,238,.03)}
h1{font-size:18px;margin:0 0 4px;color:#7df9ff;text-shadow:0 0 12px rgba(34,211,238,.6);letter-spacing:1px}
.sub{color:#7b9bb0;font-size:12px;margin-bottom:10px}
label{display:block;font-size:12px;color:#89b5c8;margin:8px 0 4px}
input{width:100%;padding:7px 10px;border-radius:3px;border:1px solid #1c4a5c;background:#06121c;color:#d8f6ff;font-size:13px;outline:none;box-shadow:inset 0 0 8px rgba(34,211,238,.05)}
select{padding:3px 4px;border-radius:3px;border:1px solid #1c4a5c;background:#06121c;color:#d8f6ff;font-size:11px;max-width:150px;outline:none}
input:focus,select:focus{border-color:#22d3ee;box-shadow:0 0 8px rgba(34,211,238,.35)}
button{cursor:pointer;border:1px solid #22d3ee;border-radius:3px;padding:7px 12px;font-size:13px;background:rgba(34,211,238,.12);color:#7df9ff;text-shadow:0 0 6px rgba(34,211,238,.4);transition:.15s}
button:hover{background:rgba(34,211,238,.28);box-shadow:0 0 12px rgba(34,211,238,.4)}
button:disabled{opacity:.35;cursor:default;box-shadow:none;background:rgba(34,211,238,.06)}
button.ghost{background:rgba(124,150,170,.08);border-color:#27465a;color:#9fc4d6}
button.danger{border-color:#ff4d6d;background:rgba(255,77,109,.14);color:#ff8fa3}
button.small{padding:3px 6px;font-size:11px;line-height:1.3;white-space:nowrap}
.inline-edit{width:120px;padding:3px 6px;font-size:11px}
.relay-pick{max-width:106px;padding:2px 7px;font-size:11px;line-height:1.4;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.relay-mask{position:fixed;inset:0;z-index:60;display:flex;align-items:center;justify-content:center;padding:16px;background:rgba(2,6,14,.72)}
.relay-dialog{width:min(460px,100%);max-height:80vh;display:flex;flex-direction:column;background:linear-gradient(180deg,rgba(11,20,34,.99),rgba(7,13,25,.99));border:1px solid #22d3ee;border-radius:5px;box-shadow:0 0 30px rgba(34,211,238,.2)}
.relay-dialog-head{padding:12px 14px;border-bottom:1px solid rgba(34,211,238,.18)}
.relay-dialog-head h2{margin:0 0 4px;font-size:14px;color:#7df9ff;text-shadow:0 0 8px rgba(34,211,238,.5)}
.relay-dialog-head div{font-size:11px;color:#6ea8c4;line-height:1.5}
.relay-options{display:flex;flex-direction:column;gap:5px;padding:8px;overflow:auto}
.relay-opt{width:100%;text-align:left;padding:7px 10px;font-size:12px;background:transparent;border:1px solid transparent;color:#b8dceb;white-space:normal;line-height:1.5}
.relay-opt:hover,.relay-opt.sel{background:rgba(34,211,238,.14);border-color:#22d3ee;color:#7df9ff}
.relay-dialog-foot{display:flex;justify-content:flex-end;padding:8px 12px;border-top:1px solid rgba(34,211,238,.18)}
.msg{margin-top:8px;font-size:12px;color:#ff6b6b;min-height:16px}
table{width:100%;min-width:1200px;border-collapse:collapse;font-size:12px}
.table-wrap{overflow-x:auto;scrollbar-width:none;-ms-overflow-style:none}
.table-wrap::-webkit-scrollbar{display:none}
th,td{text-align:left;padding:5px 6px;border-bottom:1px solid rgba(34,211,238,.12);vertical-align:middle;white-space:nowrap}
th{color:#6ea8c4;font-weight:500;font-size:11px;letter-spacing:.5px;background:rgba(34,211,238,.04)}
tbody tr:hover{background:rgba(34,211,238,.06)}
th.sortable{cursor:pointer;user-select:none}
th.sortable:hover{color:#7df9ff;text-shadow:0 0 8px rgba(34,211,238,.5)}
th.sortable .arrow{color:#c89bff;margin-left:3px;text-shadow:0 0 8px rgba(168,85,247,.6)}
.dot{display:inline-block;width:7px;height:7px;border-radius:50%;margin-right:5px}
.on{background:#22e3a3;box-shadow:0 0 8px #22e3a3}
.off{background:#4a5b70}
.tag{font-size:10px;padding:1px 5px;border-radius:3px;background:rgba(168,85,247,.15);border:1px solid rgba(168,85,247,.3);color:#c89bff}
.bar{display:flex;justify-content:space-between;align-items:center;margin-bottom:10px}
.bar-links{display:flex;gap:16px;align-items:center;flex-wrap:wrap;font-size:12px}
.bar-links a{color:#6ea8c4;text-decoration:none}
.bar-links a:hover{text-decoration:underline;color:#7df9ff}
@media(max-width:900px){.bar-links{display:none}}
.row{display:flex;gap:6px;flex-wrap:nowrap}
.mono{font-family:ui-monospace,Consolas,monospace;font-size:11px;color:#79c9dd}
.hide{display:none!important}
input[type=checkbox]{width:auto;cursor:pointer;accent-color:#22d3ee}
.section-title{font-size:13px;color:#7df9ff;margin:14px 0 8px;font-weight:500;text-shadow:0 0 8px rgba(34,211,238,.4)}
.count{color:#22d3ee}
.bar-actions{display:flex;gap:8px;align-items:center;flex-wrap:nowrap}
.actions{display:flex;gap:4px;align-items:center;flex-wrap:nowrap;white-space:nowrap}
.tabs{display:flex;gap:6px;margin:12px 0 10px;border-bottom:1px solid rgba(34,211,238,.2)}
.tab{border:0;border-radius:3px 3px 0 0;padding:8px 14px;font-size:13px;background:transparent;color:#6ea8c4}
.tab:hover{background:rgba(34,211,238,.08);color:#7df9ff}
.tab.active{background:rgba(34,211,238,.16);color:#7df9ff;box-shadow:inset 0 -2px 12px rgba(34,211,238,.3);text-shadow:0 0 8px rgba(34,211,238,.5)}
.log-line{border-bottom:1px solid rgba(34,211,238,.1);padding:5px 0;white-space:normal;word-break:break-all}
.log-line:last-child{border-bottom:0}
.log-time{color:#22d3ee;margin-right:8px}
.log-pair{color:#b8e8f7}
.log-note{color:#6ea8c4;margin-left:8px}
.linkbtn{border:0;background:transparent;padding:0;color:#7df9ff;text-shadow:0 0 8px rgba(34,211,238,.45);text-align:left;font-size:12px}
.linkbtn:hover{background:transparent;box-shadow:none;text-decoration:underline}
/* Keep the rightmost 操作 column visible even when the table scrolls
   horizontally, so the action buttons are never clipped at the viewport edge. */
table.node-table th:last-child,table.node-table td:last-child{
  position:sticky;right:0;z-index:2;
  background:linear-gradient(180deg,rgba(11,20,34,.99),rgba(7,13,25,.99));
  box-shadow:-1px 0 0 rgba(34,211,238,.28)}
table.node-table thead th:last-child{z-index:3;background:#0b1622}
/* 节点表：加宽中继列以并行显示中继方式+独立开关，收窄并压缩末尾操作列，
   整体字号略缩小以在一屏内放下更多节点。 */
table.node-table{font-size:11px}
table.node-table th,table.node-table td{padding:4px 6px}
table.node-table .op-col,table.node-table td:last-child{width:132px;min-width:132px}
table.node-table td:last-child .actions{gap:3px;flex-wrap:wrap}
table.node-table td:last-child button.small{padding:2px 5px;font-size:10px}
table.node-table .relay-col,table.node-table td.relay-cell{width:250px;min-width:250px;white-space:normal}
table.node-table .relay-pick{max-width:118px;font-size:10px}
/* 中继列：中继方式按钮 + 相互中继/不当中继两个独立开关胶囊，横向并列 */
.relay-flags{display:inline-flex;gap:3px;vertical-align:middle;margin-left:4px}
.relay-flags .rf{font-size:9px;line-height:1.3;padding:1px 4px;border-radius:3px;white-space:nowrap;cursor:pointer;border:1px solid transparent}
.relay-flags .rf.mut-on{color:#22e3a3;border-color:rgba(34,227,163,.45);background:rgba(34,227,163,.12)}
.relay-flags .rf.mut-off{color:#5c8199;border-color:rgba(92,129,153,.3);background:rgba(92,129,153,.08)}
.relay-flags .rf.no-on{color:#ff8fa3;border-color:rgba(255,77,109,.45);background:rgba(255,77,109,.12)}
.relay-flags .rf.no-off{color:#5c8199;border-color:rgba(92,129,153,.3);background:rgba(92,129,153,.08)}
/* Center the account setup / login / migration re-auth cards. */
#setup,#login,#mgLock{max-width:420px;margin-left:auto;margin-right:auto;margin-top:48px}
/* Auth screens: center the card in the viewport, pin footer text/links to the bottom. */
body.auth .wrap{display:grid;grid-template-rows:1fr auto;min-height:calc(100vh - 32px);align-items:center;justify-items:center}
body.auth #setup,body.auth #login{grid-row:1;grid-column:1;width:100%;max-width:420px;margin:0}
body.auth .footer{grid-row:2;grid-column:1;width:100%;margin:0}
.footer{display:flex;flex-wrap:wrap;gap:6px 18px;align-items:center;justify-content:center;margin:auto 0 8px;padding-top:12px;border-top:1px solid rgba(34,211,238,.15);color:#5c8199;font-size:11px;line-height:1.6}
.footer a{color:#6ea8c4;text-decoration:none}
.footer a:hover{text-decoration:underline}
.seg-grid{display:grid;grid-template-columns:minmax(280px,340px) minmax(0,860px);gap:10px;align-items:start;justify-content:start}
.seg-side{display:flex;flex-direction:column;gap:10px;min-width:0}
.seg-table-card{padding:10px 12px;min-width:0}
.seg-table-card table{min-width:620px}
.seg-table-card th:nth-child(1),.seg-table-card td:nth-child(1){width:52px}
.seg-table-card th:nth-child(2),.seg-table-card td:nth-child(2){width:118px}
.seg-table-card th:nth-child(4),.seg-table-card td:nth-child(4){width:86px}
.seg-table-card th:nth-child(5),.seg-table-card td:nth-child(5){width:58px}
.seg-table-card th:nth-child(6),.seg-table-card td:nth-child(6){width:180px}
.seg-table-card td:nth-child(3){white-space:normal;word-break:break-word;min-width:110px}
.seg-table-card .actions{flex-wrap:nowrap;white-space:nowrap;gap:3px}
.seg-table-card .seg-head{display:flex;align-items:center;gap:8px;margin:0 0 8px;flex-wrap:wrap}
.seg-table-card .seg-head h1{margin:0}
@media(max-width:900px){.seg-grid{grid-template-columns:1fr}.seg-side{order:2}}
</style></head>
<body>
<div class="wrap">
  <div id="setup" class="card hide">
    <h1>初始化 lynet 管理账户</h1>
    <div class="sub">首次使用，请创建管理员账户（仅本机服务器端有效）</div>
    <label>用户名</label><input id="su" autocomplete="username" placeholder="admin">
    <label>密码（至少 6 位）</label><input id="sp" type="password" autocomplete="new-password">
    <label>确认密码</label><input id="sp2" type="password" autocomplete="new-password">
    <div class="msg" id="smsg"></div>
    <button onclick="doSetup()">创建并登录</button>
  </div>

  <div id="login" class="card hide" style="max-width:420px">
    <h1>lynet 管理控制台</h1>
    <div class="sub">请登录后管理虚拟局域网节点</div>
    <label>用户名</label><input id="lu" autocomplete="username">
    <label>密码</label><input id="lp" type="password" autocomplete="current-password">
    <div class="msg" id="lmsg"></div>
    <button onclick="doLogin()">登录</button>
  </div>

  <div id="app" class="hide">
    <div class="bar">
      <div>
        <h1 style="margin:0">lynet 管理控制台 <span class="tag" id="serverVersion" title="服务端版本">服务端 v__SERVER_VERSION__</span></h1>
        <div class="sub" id="cidr" style="margin:4px 0 0"></div>
      </div>
      <div class="bar-links">
        <span>开源虚拟局域网 / 异地组网 / SD-WAN · 免费开源、不限设备数、无广告</span>
      </div>
      <div class="row">
        <button class="ghost" onclick="load()">刷新</button>
        <button class="ghost" onclick="doLogout()">退出</button>
      </div>
    </div>
    <div class="tabs">
      <button class="tab active" id="tabBtnNodes" onclick="switchTab('nodes')">节点管理</button>
      <button class="tab" id="tabBtnSegments" onclick="switchTab('segments')">网段管理</button>
      <button class="tab" id="tabBtnPunch" onclick="switchTab('punch')">双向撮合</button>
      <button class="tab" id="tabBtnMigration" onclick="switchTab('migration')">服务器迁移</button>
      <button class="tab" id="tabBtnUpdate" onclick="switchTab('update')">客户端更新</button>
    </div>
    <div id="viewNodes">
      <div class="card" style="padding:6px 10px">
        <div class="bar-actions" style="margin:4px 0;flex-wrap:wrap;row-gap:6px">
          <label style="margin:0;display:inline-flex;align-items:center;gap:6px"><input type="checkbox" id="allNode" onchange="toggleAll(this.checked)"> 全选本页</label>
          <button class="danger small" onclick="releaseSelected()">批量释放选中 IP</button>
          <select id="moveSegSel" title="批量迁移的目标网段" style="margin-left:6px"></select>
          <button class="small" onclick="moveSelected()">批量移动网段</button>
          <button class="small" onclick="openBatchRelay()" title="对勾选的一批节点统一设置中继策略">批量设置中继</button>
          <button class="danger small" onclick="deleteSelected()">删除选中客户端</button>
          <label style="margin:0 0 0 6px;display:inline-flex;align-items:center;gap:6px"><input type="checkbox" id="offlineOnly" onchange="renderRows()"> 只看离线</label>
          <span class="tag" id="offlineCount">离线 0</span>
          <button class="danger small" onclick="deleteOffline()">一键删除离线主机</button>
          <button class="danger small" onclick="purgeGhosts()" title="清除同名/同出口的旧身份幽灵节点，并下发指令让客户端也清理本地缓存">清除幽灵节点</button>
          <label style="margin:0 0 0 12px;display:inline-flex;align-items:center;gap:6px"><input type="checkbox" id="defaultRelay" onchange="toggleDefaultRelay(this.checked)"> 默认服务器中继</label>
          <label style="margin:0 0 0 12px;display:inline-flex;align-items:center;gap:6px"><input type="checkbox" id="mutualRelay" onchange="toggleMutualRelay(this.checked)"> 相互中继</label>
          <span class="sub" style="margin:0" id="mutualRelayHint">开启后，无法直连的节点自动经「延迟最小的空闲节点」中转，优先级高于「默认服务器中继」兜底、低于手动指定中继</span>
        </div>
        <div class="bar-actions hide" id="segFilterBar" style="margin:4px 0 8px"><span class="tag">当前只看网段：<b id="segFilterName"></b></span><button class="ghost small" onclick="clearSegmentFilter()">显示全部网段</button></div>
        <div class="table-wrap">
        <table class="node-table">
          <thead><tr><th style="width:36px"></th><th class="sortable" onclick="sortBy('status')" title="点击按状态排序">状态<span class="arrow" id="arrowStatus"></span></th><th class="sortable" onclick="sortBy('name')" title="点击按名称排序">名称<span class="arrow" id="arrowName"></span></th><th class="sortable" onclick="sortBy('ip')" title="点击按虚拟 IP 排序">虚拟 IP<span class="arrow" id="arrowIp"></span></th><th class="sortable" onclick="sortBy('segment')" title="点击按网段排序">网段<span class="arrow" id="arrowSegment"></span></th><th class="sortable" onclick="sortBy('platform')" title="点击按平台排序">平台<span class="arrow" id="arrowPlatform"></span></th><th class="sortable" onclick="sortBy('version')" title="点击按版本排序">版本<span class="arrow" id="arrowVersion"></span></th><th class="sortable" onclick="sortBy('observed')" title="点击按公网地址排序">公网地址<span class="arrow" id="arrowObserved"></span></th><th class="sortable" onclick="sortBy('createdAt')" title="点击按加入时间排序">加入时间<span class="arrow" id="arrowCreatedAt"></span></th><th class="sortable" onclick="sortBy('lastSeen')" title="点击按最近在线排序">最近在线<span class="arrow" id="arrowLastSeen"></span></th><th class="sortable relay-col" onclick="sortBy('relay')" title="点击按中继配置排序">中继<span class="arrow" id="arrowRelay"></span></th><th class="op-col">操作</th></tr></thead>
          <tbody id="tb"></tbody>
        </table>
        </div>
        <div class="bar-actions" id="pager" style="justify-content:flex-end;margin-top:8px;gap:6px">
          <button class="ghost small" id="pageFirst" onclick="gotoPage(1)">首页</button>
          <button class="ghost small" id="pagePrev" onclick="gotoPage((window._page||1)-1)">上一页</button>
          <span class="sub" id="pageInfo" style="margin:0"></span>
          <button class="ghost small" id="pageNext" onclick="gotoPage((window._page||1)+1)">下一页</button>
          <button class="ghost small" id="pageLast" onclick="gotoPage(window._pages||1)">末页</button>
        </div>
      </div>
      <div class="sub" style="margin-top:8px">提示：客户端按所属网段随机分配 IP，不同网段之间完全隔离。批量移动会保留 IP 后两段不变，只替换网段；目标地址被占用时会拒绝该节点并说明原因。租约不再永久：删除节点会立即释放 IP 并将其列入拒绝名单，节点离线超过 7 天也会被自动回收并清理。如需换 IP 请用「释放IP」，或「改IP」手动指定。彻底拒绝请先「禁用」。改 IP 会在客户端下一次心跳（约 10 秒）后生效。<br>
      「中继」列四种选择：<b>直连</b>＝强制直连，永久禁用中继（即使「默认服务器中继」开着也不会转发）；<b>跟随默认</b>＝交给全局兜底开关决定；<b>★ 服务器中继</b>＝由服务器转发；<b>某个节点</b>＝由该客户端转发。优先级：直连 &gt; 已选服务器/客户端中继 &gt; 跟随默认。直连恢复后自动优先直连。<br>
      <b>相互中继</b>（全局开关，或在某台机器的「中继」弹窗里单独开启）：无法直连时，服务端根据各节点上报的实测 RTT，自动挑选一台「与目标延迟最小、且双方都能直连、且未开启不当中继」的空闲节点做中转，优先级高于「默认服务器中继」、低于手动指定中继。延迟数据取最近 12 秒内确认直连的链路，无有效延迟的节点对不会被撮合。<br>
      <b>不当中继</b>（某台机器的「中继」弹窗里）：勾选后这台机器不会被选作别人的中转节点，但仍可被别人中转，两者互不影响。<br>
      服务器侧的转发授权每个数据包都重新检查，所以「取消中继 / 设为直连」对尚未升级的旧客户端也能<b>立即生效</b>；客户端侧还会收到中继配置版本号，下一次心跳（约 10 秒）清掉旧的中继学习缓存。</div>
    </div>
    <div id="viewSegments" class="hide">
      <div class="seg-grid">
        <div class="seg-side">
          <div class="card">
            <h1 style="font-size:15px">创建网段</h1>
            <div class="sub">最多 255 个 10.0.0.0/16 ~ 10.254.0.0/16 网段，彼此隔离。可指定中间段号（0-254），留空则自动分配；客户端需知道加入名称才能用 lynet join 加入。</div>
            <label>网段号（10.x.0.0/16 中的 x，0-254，留空自动分配）</label>
            <input id="segNewMid" type="number" min="0" max="254" step="1" placeholder="留空自动分配，例如 88">
            <label>网段名称（客户端加入时需要输入）</label>
            <input id="segNewName" placeholder="例如 office-shanghai" maxlength="64">
            <div class="msg" id="segMsg"></div>
            <div class="row" style="margin-top:8px"><button onclick="createSegment()">创建网段</button></div>
          </div>
          <div class="card">
            <h1 style="font-size:15px">已删除的客户端</h1>
            <div class="sub">被删除的客户端不再允许申请网段。恢复后可按原身份重新加入。</div>
            <div class="bar-actions" style="margin:6px 0"><label style="margin:0;display:inline-flex;align-items:center;gap:6px"><input type="checkbox" id="allDenied" onchange="toggleDenied(this.checked)"> 全选</label><button class="danger small" onclick="deleteDeniedSelected()">批量删除记录</button></div>
            <div id="deniedRows" class="sub">暂无</div>
          </div>
        </div>
        <div class="card table-wrap seg-table-card">
          <div class="seg-head"><h1 style="font-size:15px">网段列表</h1><span class="tag" id="segCount">0 个网段</span><button class="ghost small" onclick="loadSegments()">刷新</button></div>
          <div class="sub">点击「加入名称」可只查看该网段下的主机。</div>
          <table>
            <thead><tr><th>ID</th><th>虚拟网段</th><th>加入名称</th><th>在线客户端</th><th>默认</th><th>操作</th></tr></thead>
            <tbody id="segRows"></tbody>
          </table>
        </div>
      </div>
    </div>
    <div id="viewPunch" class="hide">
      <div class="card table-wrap" style="padding:6px 10px">
        <div class="bar-actions" style="margin:4px 0;flex-wrap:wrap;row-gap:6px">
          <span class="tag" id="punchCount">待撮合 0 对</span>
          <span class="tag" id="punchNext">下一时隙 -</span>
          <button class="ghost small" onclick="loadPunch()">刷新撮合</button>
          <span class="sub" style="margin:0">下列节点仍有未直连对端，服务端会按统一时隙向双方下发指向彼此实时地址的定向打洞任务。</span>
        </div>
        <table>
          <thead><tr><th>请求方</th><th>目标</th><th>状态</th><th>服务端观测地址</th><th>请求时间</th><th>最近下发时隙</th></tr></thead>
          <tbody id="punchPairs"></tbody>
        </table>
      </div>
      <div class="section-title">最近撮合日志 <span class="tag" id="punchLogCount">0 条</span></div>
      <div class="card" id="punchLogs" style="max-height:420px;overflow:auto"></div>
    </div>
    <div id="viewMigration" class="hide">
      <div id="mgLock" class="card" style="max-width:420px">
        <h1 style="font-size:15px">二次验证</h1>
        <div class="sub">修改心跳服务器属于敏感操作，请重新输入管理账户和密码解锁设置（15 分钟内有效）</div>
        <label>用户名</label><input id="mgUser" autocomplete="username">
        <label>密码</label><input id="mgPass" type="password" autocomplete="current-password">
        <div class="msg" id="mgLockMsg"></div>
        <button onclick="doMgReauth()">解锁设置</button>
      </div>
      <div id="mgPanel" class="card hide" style="max-width:680px">
        <h1 style="font-size:15px">心跳服务器迁移</h1>
        <div class="sub" id="mgCurrent">当前未设置迁移目标</div>
        <label>新的心跳服务器（IP 或域名 + 端口；留端口则使用默认端口）</label>
        <input id="mgServer" placeholder="例如 47.108.48.69:7788">
        <div class="msg" id="mgMsg"></div>
        <div class="row" style="margin-top:8px">
          <button onclick="saveMgServer()">下发迁移指令</button>
          <button class="ghost" onclick="clearMgServer()">取消迁移</button>
        </div>
        <div class="sub" style="margin-top:12px;line-height:1.7">
          下发后所有在线客户端会在下一次心跳（约 10 秒）收到新地址，随后像首次安装一样自动领取网络密钥、重新申请虚拟 IP 并重建连接。<br>
          若客户端暂时连不上原服务器，会自动访问 https://example.invalid/discovery1 获取可用的心跳服务器地址并完成同样的初始化流程。
        </div>
      </div>
    </div>
    <div id="viewUpdate" class="hide">
      <div id="upLock" class="card" style="max-width:420px">
        <h1 style="font-size:15px">二次验证</h1>
        <div class="sub">上传安装包和下发强制更新属于敏感操作，请重新输入管理账户和密码解锁（15 分钟内有效）</div>
        <label>用户名</label><input id="upUser" autocomplete="username">
        <label>密码</label><input id="upPass" type="password" autocomplete="current-password">
        <div class="msg" id="upLockMsg"></div>
        <button onclick="doUpReauth()">解锁设置</button>
      </div>
      <div id="upPanel" class="card hide" style="max-width:none">
        <h1 style="font-size:15px">客户端更新（定向推送）</h1>
        <div class="sub" id="upCurrent">未上传安装包</div>
        <div style="display:flex;gap:12px;flex-wrap:wrap">
          <div style="flex:1;min-width:260px">
            <label>Windows 客户端（.exe）</label>
            <input id="upFileWin" type="file" accept=".exe">
            <button class="small" style="margin-top:6px" onclick="uploadUpdate('windows')">上传 Windows 包</button>
            <span class="sub" id="upWinState" style="margin-left:8px"></span>
          </div>
          <div style="flex:1;min-width:260px">
            <label>Linux 客户端（amd64 ELF）</label>
            <input id="upFileLinux" type="file">
            <button class="small" style="margin-top:6px" onclick="uploadUpdate('linux')">上传 Linux 包</button>
            <span class="sub" id="upLinuxState" style="margin-left:8px"></span>
          </div>
        </div>
        <label>版本号（可选，用于日志与状态显示）</label>
        <input id="upVersion" placeholder="例如 1.0.50">
        <div class="section-title" style="margin-bottom:6px">选择要更新的客户端</div>
        <input id="upSearch" placeholder="输入电脑名字或 IP 地址查找客户端" oninput="upRenderNodes()" style="margin-bottom:8px">
        <div class="row" style="margin-bottom:6px">
          <button class="ghost small" onclick="upSelectVisible(true)">全选当前结果</button>
          <button class="ghost small" onclick="upSelectAll(false)">清空选择</button>
          <span class="sub" id="upSelCount" style="margin-left:6px">已选 0 个</span>
        </div>
        <div id="upNodes" style="max-height:440px;overflow:auto;border:1px solid rgba(34,211,238,.25);border-radius:8px;padding:4px 8px">
          <div class="sub">加载中...</div>
        </div>
        <div class="msg" id="upMsg"></div>
        <div class="row" style="margin-top:8px">
          <button class="danger" onclick="sendUpdate(true)">推送更新到选中客户端</button>
          <button class="ghost" onclick="sendUpdate(false)">取消更新指令</button>
        </div>
        <div class="sub" style="margin-top:12px;line-height:1.7">
          上传后勾选需要更新的客户端并点击「推送更新到选中客户端」，只有被勾选的节点会在下一次心跳（约 10 秒）内下载对应平台的安装包、校验 SHA256、替换自身并重启。<br>
          仅 Windows 与 Linux 的 Go 客户端支持自动更新；Android、Rust 与 ESET 客户端不受影响。<br>
          ⚠️ 请务必先用单台机器验证安装包可用，再批量推送。
        </div>
      </div>
    </div>
  </div>
  <div id="relayModal" class="relay-mask hide">
    <div class="relay-dialog" role="dialog" aria-modal="true" aria-labelledby="relayModalTitle">
      <div class="relay-dialog-head">
        <h2 id="relayModalTitle">设置中继</h2>
        <div id="relayModalHint">其它节点与该节点无法直连时由谁转发</div>
      </div>
      <div class="relay-options" id="relayOptions"></div>
      <div class="relay-dialog-foot"><button class="ghost small" onclick="closeRelayPicker()">取消</button></div>
    </div>
  </div>
  <div class="footer">
    <span>lynet 管理控制台 · 开源虚拟局域网 / 异地组网 / SD-WAN</span>
    <span>软件主页：<a href="https://lynet.1yz.me" target="_blank" rel="noopener">https://lynet.1yz.me</a></span>
    <span>GitHub：<a href="https://github.com/yztcsn/lynet" target="_blank" rel="noopener">github.com/yztcsn/lynet</a></span>
    <span>作者：yztcsn</span>
  </div>
</div>
<script>
var $=function(id){return document.getElementById(id)};
function api(p,body){return fetch(p,{method:body?'POST':'GET',headers:{'Content-Type':'application/json'},body:body?JSON.stringify(body):null}).then(function(r){return r.json()})}
function show(v){['setup','login','app'].forEach(function(k){$(k).classList.add('hide')});$(v).classList.remove('hide');document.body.classList.toggle('auth',v!=='app')}
function switchTab(k){
  window._punchTab=k;
  $('viewNodes').classList.toggle('hide',k!=='nodes');
  $('viewSegments').classList.toggle('hide',k!=='segments');
  $('viewPunch').classList.toggle('hide',k!=='punch');
  $('viewMigration').classList.toggle('hide',k!=='migration');
  $('viewUpdate').classList.toggle('hide',k!=='update');
  $('tabBtnNodes').classList.toggle('active',k==='nodes');
  $('tabBtnSegments').classList.toggle('active',k==='segments');
  $('tabBtnPunch').classList.toggle('active',k==='punch');
  $('tabBtnMigration').classList.toggle('active',k==='migration');
  $('tabBtnUpdate').classList.toggle('active',k==='update');
  if(k==='segments')loadSegments();
  if(k==='punch')loadPunch();
  if(k==='migration')loadMigration();
  if(k==='update')loadUpdate()
}
function loadMigration(){
  api('/api/admin/migration').then(function(d){
    if(d.error){$('mgLock').classList.remove('hide');$('mgPanel').classList.add('hide');return}
    $('mgLock').classList.add('hide');$('mgPanel').classList.remove('hide');
    $('mgCurrent').textContent=d.server?('迁移目标 '+d.server+'（序号 '+d.seq+'）'):'当前未设置迁移目标，客户端继续使用自身配置的心跳服务器';
    if(d.server)$('mgServer').value=d.server;
    else $('mgServer').placeholder='例如 47.108.48.69:'+(d.default_port||7788)
  })
}
function loadUpdate(){
  loadUpdateNodes();
  api('/api/admin/update').then(function(d){
    if(d.error){$('upLock').classList.remove('hide');$('upPanel').classList.add('hide');return}
    $('upLock').classList.add('hide');$('upPanel').classList.remove('hide');
    var active=!!d.active;
    var f=d.files||{},w=f.windows,l=f.linux,tg=d.targets||[];
    $('upCurrent').textContent=(active?('已下发 seq='+d.seq+'，目标 '+tg.length+' 台 '):'当前未下发更新指令')+
      ' · Windows '+(w&&w.size?((w.size/1048576).toFixed(1)+'MB'):'未上传')+
      ' · Linux '+(l&&l.size?((l.size/1048576).toFixed(1)+'MB'):'未上传');
    if(d.version)$('upVersion').value=d.version;
    window._upSelected={};
    if(active)tg.forEach(function(id){window._upSelected[id]=1});
    upRenderNodes()
  }).catch(function(){
    $('upMsg').style.color='#f87171';$('upMsg').textContent='更新状态加载失败，请刷新页面重试'
  })
}
function loadUpdateNodes(){
  api('/api/admin/nodes').then(function(nd){
    window._upNodes=nd.nodes||[];
    upRenderNodes()
  }).catch(function(){
    var box=$('upNodes');
    if(box)box.innerHTML='<div class="sub">节点列表加载失败，<a href="javascript:loadUpdateNodes()">点击重试</a></div>'
  })
}
function upRenderNodes(){
  var box=$('upNodes');if(!box)return;
  var nodes=window._upNodes||[];
  var kw=(($('upSearch')&&$('upSearch').value)||'').trim().toLowerCase();
  var shown=nodes.filter(function(n){
    return !kw||(n.name||'').toLowerCase().indexOf(kw)>=0||(n.ip||'').toLowerCase().indexOf(kw)>=0
  });
  if(!shown.length){
    box.innerHTML='<div class="sub">'+(nodes.length?'没有匹配的客户端（共 '+nodes.length+' 台）':'暂无节点')+'</div>';
    $('upSelCount').textContent='已选 '+Object.keys(window._upSelected||{}).length+' 个 / 共 '+nodes.length+' 台';return
  }
  var html='';
  shown.forEach(function(n){
    var checked=!!(window._upSelected||{})[n.id];
    html+='<label style="display:flex;align-items:center;gap:8px;padding:6px 4px;border-bottom:1px solid rgba(34,211,238,.08);cursor:pointer">'+
      '<input type="checkbox" class="upChk" value="'+esc(n.id)+'"'+(checked?' checked':'')+' onchange="upToggle(this)">'+
      '<span style="flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">'+esc(n.name||n.id)+'</span>'+
      '<span class="mono" style="width:132px;flex:none">'+esc(n.ip||'-')+'</span>'+
      '<span class="sub" style="width:110px;flex:none">'+esc(n.platform||'-')+'</span>'+
      '<span class="sub" style="width:72px;flex:none">v'+esc(n.version||'-')+'</span>'+
      '<span class="sub" style="width:48px;flex:none;color:'+(n.online?'#31c48d':'#8b98a8')+'">'+(n.online?'在线':'离线')+'</span>'+
      '</label>'
  });
  box.innerHTML=html;
  upUpdateCount()
}
function upToggle(el){
  if(!window._upSelected)window._upSelected={};
  if(el.checked)window._upSelected[el.value]=1;else delete window._upSelected[el.value];
  upUpdateCount()
}
function upUpdateCount(){
  $('upSelCount').textContent='已选 '+Object.keys(window._upSelected||{}).length+' 个 / 共 '+(window._upNodes||[]).length+' 台'
}
function upSelectVisible(on){
  document.querySelectorAll('.upChk').forEach(function(c){
    c.checked=on;
    if(on)window._upSelected[c.value]=1;else delete window._upSelected[c.value]
  });
  upUpdateCount()
}
function upSelectAll(on){
  if(!on){window._upSelected={};upRenderNodes();return}
  (window._upNodes||[]).forEach(function(n){window._upSelected[n.id]=1});
  upRenderNodes()
}
function doUpReauth(){
  $('upLockMsg').textContent='';
  api('/api/admin/reauth',{user:$('upUser').value.trim(),pass:$('upPass').value}).then(function(d){
    if(d.error){$('upLockMsg').textContent=d.error;return}
    $('upPass').value='';loadUpdate()
  })
}
function uploadUpdate(platform){
  var state=$(platform==='windows'?'upWinState':'upLinuxState');
  var el=$(platform==='windows'?'upFileWin':'upFileLinux');
  if(!el.files||!el.files[0]){state.style.color='#f87171';state.textContent='请先选择文件';return}
  state.style.color='#22d3ee';state.textContent='上传中…';
  var fd=new FormData();fd.append('platform',platform);fd.append('file',el.files[0]);
  fetch('/api/admin/update',{method:'POST',body:fd}).then(function(r){
    if(r.status===401){state.style.color='#f87171';state.textContent='验证已过期，请刷新后重新解锁';return null}
    return r.json()
  }).then(function(d){
    if(!d)return;
    if(d.error){state.style.color='#f87171';state.textContent=d.error;return}
    state.style.color='#31c48d';state.textContent='✓ 上传成功（'+(d.files&&d.files[platform]?(d.files[platform].size/1048576).toFixed(1)+'MB':'')+'）';
    loadUpdate()
  }).catch(function(e){state.style.color='#f87171';state.textContent='上传失败: '+e})
}
function sendUpdate(active){
  $('upMsg').style.color='';
  if(active){
    var ids=Object.keys(window._upSelected||{});
    if(!ids.length){$('upMsg').textContent='请先勾选要更新的客户端';return}
    if(!confirm('确认向选中的 '+ids.length+' 台客户端推送更新？这些节点会在下一次心跳自动下载并重启。'))return;
    $('upMsg').textContent='处理中...';
    api('/api/admin/update/send',{version:$('upVersion').value.trim(),active:true,ids:ids}).then(function(d){
      if(d.error){$('upMsg').textContent=d.error;return}
      $('upMsg').style.color='#31c48d';$('upMsg').textContent='已下发更新指令 seq='+d.seq+'，目标 '+d.targets+' 台';
      loadUpdate()
    })
    return
  }
  if(!confirm('确认取消更新指令？'))return;
  $('upMsg').textContent='处理中...';
  api('/api/admin/update/send',{active:false}).then(function(d){
    if(d.error){$('upMsg').textContent=d.error;return}
    $('upMsg').style.color='#31c48d';$('upMsg').textContent='已取消更新指令';
    loadUpdate()
  })
}
function doMgReauth(){
  $('mgLockMsg').textContent='';
  api('/api/admin/reauth',{user:$('mgUser').value.trim(),pass:$('mgPass').value}).then(function(d){
    if(d.error){$('mgLockMsg').textContent=d.error;return}
    $('mgPass').value='';loadMigration()
  })
}
function saveMgServer(){
  $('mgMsg').textContent='';
  var v=$('mgServer').value.trim();
  if(!v){$('mgMsg').textContent='请输入新的心跳服务器地址';return}
  api('/api/admin/migration',{server:v}).then(function(d){
    if(d.error){$('mgMsg').textContent=d.error;return}
    $('mgMsg').style.color='#31c48d';$('mgMsg').textContent='已下发，等待客户端下一次心跳生效';
    loadMigration()
  })
}
function clearMgServer(){
  if(!confirm('确认取消迁移？客户端将不再收到切换指令。'))return;
  api('/api/admin/migration',{server:''}).then(function(d){
    if(d.error){$('mgMsg').textContent=d.error;return}
    loadMigration()
  })
}
function timeOf(sec){return sec?new Date(sec*1000).toLocaleTimeString('zh-CN',{hour12:false}):'-'}
function loadPunch(){
  api('/api/admin/punch').then(function(d){
    if(d.error){show('login');return}
    var pairs=d.pairs||[],tb=$('punchPairs');tb.innerHTML='';
    $('punchCount').textContent='待撮合 '+pairs.length+' 对';
    $('punchNext').textContent='下一时隙 '+timeOf(d.next_at);
    $('punchLogCount').textContent=(d.log_total||0)+' 条';
    if(!pairs.length){
      var tr=document.createElement('tr');
      tr.innerHTML='<td colspan="6" class="sub">当前没有待撮合节点对</td>';
      tb.appendChild(tr)
    }
    pairs.forEach(function(p){
      var tr=document.createElement('tr');
      var state=p.mutual?'<span class="tag">双向请求</span>':'<span class="tag">单向请求</span>';
      var from=(p.from_name||p.from_id)+(p.from_ip?' ('+p.from_ip+')':'');
      var to=(p.to_name||p.to_id)+(p.to_ip?' ('+p.to_ip+')':'');
      tr.innerHTML='<td>'+esc(from)+'</td>'+
        '<td>'+esc(to)+'</td>'+
        '<td>'+state+(p.from_online?'':' <span class="tag">请求方离线</span>')+(p.to_online?'':' <span class="tag">目标离线</span>')+'</td>'+
        '<td class="mono">'+esc((p.endpoints||[]).join(' / ')||'-')+'</td>'+
        '<td>'+esc(p.ageSec)+' 秒前</td>'+
        '<td class="mono">'+esc(timeOf(p.last_hint_at))+'</td>';
      tb.appendChild(tr)
    });
    var logs=d.logs||[],box=$('punchLogs');
    if(!logs.length){box.innerHTML='<div class="sub">暂无撮合日志</div>';return}
    box.innerHTML=logs.map(function(e){
      return '<div class="log-line"><span class="log-time">['+esc(e.time)+']</span>'+
        '<span class="log-pair">'+esc(e.self_name||e.self_id)+' → '+esc(e.target_name||e.target_id)+'</span> '+
        '<span class="mono">'+esc((e.endpoints||[]).join(' / '))+'</span>'+
        '<span class="log-note">'+esc(e.note)+'</span></div>'
    }).join('')
  })
}
function boot(){api('/api/admin/anonymous').then(function(d){
  if(!d.initialized){show('setup')}else if(d.authed){show('app');load()}else{show('login')}
})}
function doSetup(){
  var u=$('su').value.trim(),p=$('sp').value,p2=$('sp2').value;
  if(p!==p2){$('smsg').textContent='两次输入的密码不一致';return}
  api('/api/admin/setup',{user:u,pass:p}).then(function(d){
    if(d.error){$('smsg').textContent=d.error;return}
    show('app');load()
  })
}
function doLogin(){
  api('/api/admin/login',{user:$('lu').value.trim(),pass:$('lp').value}).then(function(d){
    if(d.error){$('lmsg').textContent=d.error;return}
    show('app');load()
  })
}
function doLogout(){api('/api/admin/logout',{}).then(function(){show('login')})}
function esc(s){return String(s==null?'':s).replace(/[&<>"']/g,function(c){return {'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]})}
var PAGE_SIZE=40;
function segmentLabel(id){
  var s=(window._segments||[]).filter(function(x){return x.id===id})[0];
  return s?(s.cidr+(s.name?'（'+s.name+'）':'')):(id||'未知网段')
}
function updateSegmentFilterBar(){
  var bar=$('segFilterBar');
  if(!bar)return;
  var on=!!window._segFilter;
  bar.classList.toggle('hide',!on);
  if(on)$('segFilterName').textContent=segmentLabel(window._segFilter)
}
function filterBySegment(id){
  window._segFilter=id||'';window._page=1;
  updateSegmentFilterBar();
  switchTab('nodes');
  renderRows();
  window.scrollTo(0,0)
}
function clearSegmentFilter(){
  window._segFilter='';window._page=1;
  updateSegmentFilterBar();
  renderRows()
}
function gotoPage(p){
  var pages=window._pages||1;
  p=Math.max(1,Math.min(pages,parseInt(p,10)||1));
  if(p===window._page)return;
  window._page=p;renderRows()
}
function visibleRows(){
  var seg=window._segFilter||'',onlyOff=$('offlineOnly')&&$('offlineOnly').checked;
  return (window._rows||[]).filter(function(n){
    if(seg&&n.segment_id!==seg)return false;
    if(onlyOff&&!(n.hasNode&&!n.online))return false;
    return true
  })
}
// Generic three-state column sorting: 0=default(order by virtual IP), 1=ascending, 2=descending.
// stateKey maps a sortable column to the field used for comparison.
var SORT_COLS=['status','name','ip','segment','platform','version','observed','createdAt','lastSeen','relay'];
var SORT_ARROWS={status:'arrowStatus',name:'arrowName',ip:'arrowIp',segment:'arrowSegment',platform:'arrowPlatform',version:'arrowVersion',observed:'arrowObserved',createdAt:'arrowCreatedAt',lastSeen:'arrowLastSeen',relay:'arrowRelay'};
function sortValue(n,key){
  if(key==='status'){
    // Online first, then offline, then orphan leases with no node.
    return n.hasNode?(n.online?0:1):2;
  }
  if(key==='ip'){
    var x=String(n.ip||'').split('.').map(Number),y=x.length;
    return (x[0]||0)*16777216+(x[1]||0)*65536+(x[2]||0)*256+(x[3]||0);
  }
  if(key==='segment')return String(n.segment||n.segment_id||'');
  if(key==='version'){
    // Numeric-aware compare: 1.0.9 < 1.0.33.
    return String(n.version||'').split(/[.\-]/).map(function(p){
      var v=parseInt(p,10);return isNaN(v)?p:('000000'+v).slice(-6)
    }).join('.');
  }
  if(key==='relay'){
    var r=n.relay||'';
    if(r===(window._directRelayId||'0000000000000000'))return '0';
    if(r===(window._serverRelayId||'ffffffffffffffff'))return '1';
    return r?'2:'+r:'3';
  }
  return String(n[key]||'');
}
function applySort(rows){
  var key=window._sortKey||'',mode=window._sortMode||0;
  if(!key||mode===0){rows.sort(function(a,b){
    var x=a.ip.split('.').map(Number),y=b.ip.split('.').map(Number);
    for(var i=0;i<4;i++){if((x[i]||0)!==(y[i]||0))return (x[i]||0)-(y[i]||0)}
    return 0
  })}
  else{rows.sort(function(a,b){
    var x=sortValue(a,key),y=sortValue(b,key);
    if(typeof x==='number'&&typeof y==='number')return mode===1?x-y:y-x;
    var c=String(x).localeCompare(String(y),undefined,{numeric:true});
    return mode===1?c:-c;
  })}
  SORT_COLS.forEach(function(k){
    var el=$(SORT_ARROWS[k]);
    if(el)el.textContent=(k===key&&mode!==0)?(mode===1?' ▲':' ▼'):'';
  });
}
function sortBy(key){
  if(window._sortKey===key)window._sortMode=((window._sortMode||0)+1)%3;
  else{window._sortKey=key;window._sortMode=1}
  applySort(window._rows||[]);
  window._page=1;
  renderRows();
}
function toggleDefaultRelay(on){
  api('/api/admin/action',{action:'setdefaultrelay',value:on?'1':'0'}).then(function(d){
    if(d.error){alert(d.error);if($('defaultRelay'))$('defaultRelay').checked=!on;return}
  })
}
function toggleMutualRelay(on){
  api('/api/admin/action',{action:'setmutualrelay',value:on?'1':'0'}).then(function(d){
    if(d.error){alert(d.error);if($('mutualRelay'))$('mutualRelay').checked=!on;return}
    // 全局开关改变每个节点的有效相互中继状态，刷新列表让胶囊立即点亮/熄灭。
    load()
  })
}
function load(){
  var scrollY=window.scrollY||0;
  Promise.all([api('/api/admin/nodes'),api('/api/admin/leases'),api('/api/admin/segments')]).then(function(arr){
    var d=arr[0],ld=arr[1],sd=arr[2]||{};
    if(d.error){show('login');return}
    var leases=(ld&&ld.leases)||[];
    var byId={};d.nodes.forEach(function(n){byId[n.id]=n});
    window._segments=sd.segments||[];
    if(window._segFilter&&!window._segments.some(function(s){return s.id===window._segFilter}))window._segFilter='';
    var sel=$('moveSegSel');
    if(sel){
      var old=sel.value;
      sel.innerHTML='';
      window._segments.forEach(function(s){
        var o=document.createElement('option');o.value=s.id;o.textContent=s.cidr+(s.name?'（'+s.name+'）':'');sel.appendChild(o)
      });
      if(old)sel.value=old;
      if(sd.default_segment)sel.value=sd.default_segment
    }
    // 以租约为基础：在册节点显示节点详情，节点已删除的孤儿租约也保留在表中。
    var rows=[];
    leases.forEach(function(l){
      var n=byId[l.id]||{};
      rows.push({
        id:l.id,name:l.name||n.name||l.id,ip:l.ip,
        segment_id:l.segment_id||n.segment_id||'',segment:n.segment||'',
        hasNode:!!byId[l.id],online:n.online||false,banned:n.banned||false,
        platform:n.platform||'',version:n.version||'',observed:n.observed||'',relay:n.relay||'',
        mutualRelay:!!n.mutual_relay,noRelay:!!n.no_relay,
        createdAt:n.created_at||l.created_at||'',lastSeen:n.last_seen||'',ageSec:n.age_sec||0
      });
    });
    // 兼容极少数有节点但尚无租约的旧数据
    d.nodes.forEach(function(n){
      if(!leases.some(function(l){return l.id===n.id})){
        rows.push({id:n.id,name:n.name,ip:n.ip,segment_id:n.segment_id||'',segment:n.segment||'',hasNode:true,online:n.online,banned:n.banned,
          platform:n.platform,version:n.version||'',observed:n.observed,relay:n.relay||'',mutualRelay:!!n.mutual_relay,noRelay:!!n.no_relay,
          createdAt:n.created_at,lastSeen:n.last_seen,ageSec:n.age_sec||0})
      }
    });
    $('cidr').textContent='共 '+(window._segments.length||1)+' 个网段（默认 '+sd.default_segment+'） · '+d.nodes.length+' 个节点 · '+rows.length+' 条租约';
    // 最后加入的三台：按加入时间倒序取前三，名称分别红/绿/蓝高亮（与排序方式无关）。
    var colorMap={};
    var timed=rows.filter(function(n){return !!n.createdAt}).slice().sort(function(a,b){
      return String(b.createdAt).localeCompare(String(a.createdAt))
    });
    if(timed[0])colorMap[timed[0].id]='#ff5c5c';
    if(timed[1])colorMap[timed[1].id]='#2ecc71';
    if(timed[2])colorMap[timed[2].id]='#5b9cff';
    window._nameColors=colorMap;
    window._serverRelayId=d.server_relay_id||'ffffffffffffffff';
    window._directRelayId=d.direct_relay_id||'0000000000000000';
    if($('defaultRelay'))$('defaultRelay').checked=!!d.default_server_relay;
    if($('mutualRelay'))$('mutualRelay').checked=!!d.mutual_relay;
    window._mutualRelay=!!d.mutual_relay;
    applySort(rows);
    window._rows=rows;window._cidr=d.cidr;window._allNodes=d.nodes||[];
    $('offlineCount').textContent='离线 '+rows.filter(function(n){return n.hasNode&&!n.online}).length;
    renderRows();
    window.scrollTo(0,scrollY)
  })
}
function renderRows(){
    var d={cidr:window._cidr||''};
    updateSegmentFilterBar();
    var all=visibleRows(),total=all.length,pages=Math.max(1,Math.ceil(total/PAGE_SIZE));
    window._pages=pages;
    window._page=Math.max(1,Math.min(pages,window._page||1));
    if($('pager'))$('pager').classList.toggle('hide',pages<=1);
    if($('pageInfo'))$('pageInfo').textContent=total+' 台 · 第 '+window._page+'/'+pages+' 页（每页 '+PAGE_SIZE+' 台）';
    ['pageFirst','pagePrev'].forEach(function(id){var b=$(id);if(b)b.disabled=window._page<=1});
    ['pageNext','pageLast'].forEach(function(id){var b=$(id);if(b)b.disabled=window._page>=pages});
    var rows=all.slice((window._page-1)*PAGE_SIZE,window._page*PAGE_SIZE);
    var tb=$('tb');tb.innerHTML='';$('allNode').checked=false;
    rows.forEach(function(n){
      var tr=document.createElement('tr');
      var age=n.ageSec||0;
      var ageText=age<2?'刚刚':(age<60?age+' 秒前':(age<3600?Math.floor(age/60)+' 分钟前':Math.floor(age/3600)+' 小时前'));
      var state=!n.hasNode?'<span class="tag">节点已删除</span>':('<span class="dot '+(n.online?'on':'off')+'"></span>'+(n.online?'在线':'离线'));
      tr.innerHTML='<td><input type="checkbox" class="node-chk" value="'+esc(n.id)+'"></td>'+
        '<td>'+state+'</td>'+
        '<td class="name-cell"></td>'+
        '<td class="mono ip-cell"></td>'+
        '<td class="mono">'+esc((function(){var s=(window._segments||[]).filter(function(x){return x.id===n.segment_id})[0];return n.segment||(s?s.cidr:'')||'-'})())+'</td>'+
        '<td>'+esc(n.platform||'-')+'</td>'+
        '<td class="mono">'+esc(n.version||'-')+'</td>'+
        '<td class="mono">'+esc(n.observed||'-')+'</td>'+
        '<td>'+esc(n.createdAt||'-')+'</td>'+
        '<td>'+esc(n.lastSeen||'-')+(n.lastSeen?' <span class="sub">('+ageText+')</span>':'')+'</td>'+
        '<td class="relay-cell"></td>'+
        '<td class="actions"></td>';
      var relayCell=tr.querySelector('.relay-cell');
      if(n.hasNode){
        var directId=window._directRelayId||'0000000000000000';
        var srvId=window._serverRelayId||'ffffffffffffffff';
        var chosen=n.relay||'';
        if(chosen&&chosen!==directId&&chosen!==srvId&&
           !(window._allNodes||[]).some(function(m){return m.id===chosen}))chosen='';
        var pick=document.createElement('button');
        pick.type='button';
        pick.className='small ghost relay-pick';
        pick.title=relayLabel(n,chosen);
        pick.textContent=relayLabel(n,chosen)+' ▾';
        pick.onclick=function(){openRelayPicker(n,chosen)};
        relayCell.appendChild(pick);
        // 相互中继 / 不当中继两个独立开关并行显示，点击即可切换
        var flags=document.createElement('span');
        flags.className='relay-flags';
        var mut=document.createElement('span');
        mut.className='rf '+(n.mutualRelay?'mut-on':'mut-off');
        mut.textContent='相互'+(n.mutualRelay?'✓':'✗');
        mut.title='相互中继（点击切换）：'+(n.mutualRelay?'已开启':'已关闭');
        mut.onclick=function(){act('setnodemutualrelay',n.id,n.mutualRelay?'0':'1')};
        var nr=document.createElement('span');
        nr.className='rf '+(n.noRelay?'no-on':'no-off');
        nr.textContent='不当中继'+(n.noRelay?'✓':'✗');
        nr.title='不当中继（点击切换）：'+(n.noRelay?'已开启':'已关闭');
        nr.onclick=function(){act('setnorelay',n.id,n.noRelay?'0':'1')};
        flags.appendChild(mut);flags.appendChild(nr);
        relayCell.appendChild(flags)
      }else{relayCell.textContent='-'}
      var nameCell=tr.querySelector('.name-cell'),ipCell=tr.querySelector('.ip-cell');
      if(n.hasNode){
        var nameInput=document.createElement('input');
        nameInput.className='inline-edit';nameInput.value=n.name;
        nameInput.title='修改名称后按回车或离开输入框保存';
        var nc=(window._nameColors||{})[n.id];
        if(nc){nameInput.style.color=nc;nameInput.style.fontWeight='600'}
        nameInput.onchange=function(){act('rename',n.id,this.value.trim())};
        nameCell.appendChild(nameInput);
        if(n.banned)nameCell.insertAdjacentHTML('beforeend',' <span class="tag">已禁用</span>');
        var ipInput=document.createElement('input');
        ipInput.className='inline-edit mono';ipInput.value=n.ip;
        ipInput.title='修改 IP 后按回车或离开输入框保存';
        ipInput.onchange=function(){act('setip',n.id,this.value.trim())};
        ipCell.appendChild(ipInput);
      }else{
        nameCell.textContent=n.name;
        if(n.banned)nameCell.insertAdjacentHTML('beforeend',' <span class="tag">已禁用</span>');
        ipCell.textContent=n.ip;
      }
      var td=tr.lastElementChild;
      if(n.hasNode){
        td.appendChild(btn(n.banned?'启用':'禁用',function(){act('ban',n.id,n.banned?'0':'1')}));
      }
      td.appendChild(btn('释放IP',function(){
        if(!confirm('确认释放 '+(n.hasNode?'节点 ':'租约 ')+n.name+' 的 IP '+n.ip+'？释放后地址回到池子。'))return;
        api('/api/admin/action',{action:'releaseips',ids:[n.id]}).then(function(r){
          if(r.error){alert(r.error);return}
          load()
        })
      },'danger'));
      if(n.hasNode){
        td.appendChild(btn('删除',function(){
          if(!confirm('确认删除节点 '+n.name+'？删除后立即释放 IP '+n.ip+'。'))return;
          act('delete',n.id)
        },'danger'));
      }
      tb.appendChild(tr);
    });
}
function selectedIds(){
  var ids=[];document.querySelectorAll('.node-chk').forEach(function(c){if(c.checked)ids.push(c.value)});
  return ids
}
function moveSelected(){
  var ids=selectedIds(),seg=$('moveSegSel');
  if(!ids.length){alert('请先勾选要移动的客户端');return}
  if(!seg||!seg.value){alert('请先创建网段');return}
  var target=(window._segments||[]).filter(function(s){return s.id===seg.value})[0];
  if(!confirm('确认把 '+ids.length+' 个客户端移动到 '+((target&&target.cidr)||seg.value)+'？IP 后两段保持不变。'))return;
  api('/api/admin/action',{action:'movesegment',ids:ids,value:seg.value}).then(function(d){
    if(d.error){alert(d.error+(d.moved?('（已成功移动 '+d.moved+' 个）'):''));load();return}
    alert('已移动 '+d.moved+' 个客户端');load()
  })
}
function deleteSelected(){
  var ids=selectedIds();
  if(!ids.length){alert('请先勾选要删除的客户端');return}
  if(!confirm('确认删除选中的 '+ids.length+' 个客户端？它们会立即退出网段且不再允许申请网段。'))return;
  var chain=Promise.resolve();
  ids.forEach(function(id){chain=chain.then(function(){return api('/api/admin/action',{action:'delete',id:id})})});
  chain.then(function(){load()}).catch(function(e){alert('删除失败: '+e);load()})
}
function loadSegments(){
  api('/api/admin/segments').then(function(d){
    if(d.error){show('login');return}
    var tb=$('segRows');tb.innerHTML='';
    $('segCount').textContent=(d.segments||[]).length+' 个网段';
    (d.segments||[]).forEach(function(s){
      var tr=document.createElement('tr');
      tr.innerHTML='<td class="mono">'+esc(s.id)+'</td>'+
        '<td class="mono">'+esc(s.cidr)+'</td>'+
        '<td><button class="linkbtn" onclick="filterBySegment(\''+esc(s.id)+'\')" title="点击只显示该网段的主机">'+esc(s.name||'<未命名>')+'</button></td>'+
        '<td>'+esc(s.online)+'</td>'+
        '<td>'+(s.default?'<span class="tag">默认</span>':'-')+'</td>'+
        '<td class="actions"></td>';
      var td=tr.lastElementChild;
      td.appendChild(btn('改名称',function(){
        var v=prompt('新的加入名称（客户端 lynet join 需要输入）',s.name||'');if(v===null)return;
        api('/api/admin/action',{action:'renamesegment',id:s.id,value:v.trim()}).then(function(r){
          if(r.error){alert(r.error);return}loadSegments();load()
        })
      }));
      if(!s.default){
        td.appendChild(btn('设为默认',function(){
          api('/api/admin/action',{action:'setdefaultsegment',value:s.id}).then(function(r){
            if(r.error){alert(r.error);return}loadSegments();load()
          })
        }));
        td.appendChild(btn('删除',function(){
          if(!confirm('确认删除网段 '+s.cidr+'？网段内必须没有客户端和租约。'))return;
          api('/api/admin/action',{action:'deletesegment',id:s.id}).then(function(r){
            if(r.error){alert(r.error);return}loadSegments();load()
          })
        },'danger'));
      }
      tb.appendChild(tr)
    });
    var box=$('deniedRows'),list=d.denied||[];
    if($('allDenied'))$('allDenied').checked=false;
    box.innerHTML=list.length?list.map(function(x){
      return '<div class="log-line"><input type="checkbox" class="denied-chk" value="'+esc(x.id)+'"> <span class="mono">'+esc(x.id)+'</span> <span class="log-note">'+esc(x.at)+'</span> '+
        '<button class="small ghost" onclick="restoreNode(\''+esc(x.id)+'\')">恢复入网</button></div>'
    }).join(''):'暂无'
  })
}
function restoreNode(id){
  api('/api/admin/action',{action:'restore',id:id}).then(function(d){
    if(d.error){alert(d.error);return}loadSegments();load()
  })
}
function toggleDenied(checked){document.querySelectorAll('.denied-chk').forEach(function(c){c.checked=checked})}
function deleteDeniedSelected(){
  var ids=[];document.querySelectorAll('.denied-chk').forEach(function(c){if(c.checked)ids.push(c.value)});
  if(!ids.length){alert('请先勾选要删除的记录');return}
  if(!confirm('确认删除选中的 '+ids.length+' 条记录？被删除的客户端将可以重新申请网段。'))return;
  api('/api/admin/action',{action:'deletedenied',value:JSON.stringify(ids)}).then(function(d){
    if(d.error){alert(d.error);return}loadSegments()
  })
}
function createSegment(){
  var v=$('segNewName').value.trim(), raw=$('segNewMid').value.trim();
  $('segMsg').style.color='';$('segMsg').textContent='';
  if(!v){$('segMsg').textContent='请输入网段名称';return}
  var mid=-1;
  if(raw!==''){
    mid=Number(raw);
    if(!Number.isInteger(mid)||mid<0||mid>254){$('segMsg').textContent='网段号必须是 0-254 的整数';return}
  }
  api('/api/admin/action',{action:'createsegment',value:JSON.stringify({name:v,mid:mid})}).then(function(d){
    if(d.error){$('segMsg').style.color='#ff6b6b';$('segMsg').textContent=d.error;return}
    $('segNewName').value='';$('segNewMid').value='';$('segMsg').style.color='#31c48d';$('segMsg').textContent='网段已创建';
    loadSegments();load()
  })
}
function toggleAll(checked){document.querySelectorAll('.node-chk').forEach(function(c){c.checked=checked})}
function releaseSelected(){
  var ids=[];document.querySelectorAll('.node-chk').forEach(function(c){if(c.checked)ids.push(c.value)})
  if(!ids.length){alert('请先勾选要释放的租约');return}
  if(!confirm('确认批量释放 '+ids.length+' 条租约？释放后 IP 将回到随机地址池。'))return
  api('/api/admin/action',{action:'releaseips',ids:ids}).then(function(d){
    if(d.error){alert(d.error);return}
    load()
  })
}
function deleteOffline(){
  var off=visibleRows().filter(function(n){return n.hasNode&&!n.online});
  if(!off.length){alert('当前没有离线主机');return}
  var names=off.slice(0,8).map(function(n){return n.name+'('+n.ip+')'}).join('、');
  if(off.length>8)names+=' 等';
  if(!confirm('确认删除全部 '+off.length+' 台离线主机？\n'+names+'\n删除后即释放其 IP。'))return
  api('/api/admin/delete-offline',{}).then(function(d){
    if(d.error){alert(d.error);return}
    alert('已清理 '+d.removed+' 台离线主机');load()
  })
}
function purgeGhosts(){
  api('/api/admin/ghosts',{}).then(function(d){
    if(d.error){alert(d.error);return}
    var g=d.ghosts||[];
    if(!g.length){alert('当前没有幽灵节点。\n（判定：离线超过 5 分钟，且存在同名或同公网出口的在线节点）');return}
    var lines=g.slice(0,10).map(function(x){
      return (x.name||'?')+' ('+x.ip+') 离线'+Math.round(x.idle_sec/60)+'分钟 ['+(x.matched_by||'')+']';
    });
    var msg='检测到 '+g.length+' 个疑似幽灵节点（旧身份残留）：\n'+lines.join('\n');
    if(g.length>10)msg+='\n… 等共 '+g.length+' 个';
    msg+='\n\n确认清除？将删除服务端节点并下发指令，让在线客户端同步清理本地缓存。';
    if(!confirm(msg))return;
    api('/api/admin/purge-ghosts',{}).then(function(r){
      if(r.error){alert(r.error);return}
      alert('已清除 '+r.removed+' 个幽灵节点，清除指令 seq='+r.purge_seq+' 已下发客户端');load();
    });
  });
}
function openBatchRelay(){
  var ids=selectedIds();
  if(!ids.length){alert('请先勾选要设置的客户端（表格左侧复选框）');return}
  var modal=$('relayModal');if(!modal)return;
  $('relayModalTitle').textContent='批量设置中继策略（已选 '+ids.length+' 台）';
  $('relayModalHint').textContent='对选中的 '+ids.length+' 台节点统一应用以下策略；相互中继与不当中继是两个独立开关，可与中继方式叠加。';
  var box=$('relayOptions');box.innerHTML='';
  var schemes=[
    {op:'setrelay',value:'__direct__',label:'直连（禁用中继）',sub:'强制直连，永久禁用一切中继'},
    {op:'clearrelay',value:'',label:'跟随默认',sub:'移除单独设置，交给全局兜底开关决定'},
    {op:'setrelay',value:'__server__',label:'★ 服务器中继',sub:'统一由本机服务器转发'},
    {op:'setnodemutualrelay',value:'1',label:'开启相互中继',sub:'无法直连时经延迟最小的空闲节点中转'},
    {op:'setnodemutualrelay',value:'0',label:'关闭相互中继',sub:'取消上述自动中转'},
    {op:'setnorelay',value:'1',label:'开启不当中继',sub:'这些节点不再为别的节点做中转'},
    {op:'setnorelay',value:'0',label:'关闭不当中继',sub:'恢复可为别的节点做中转'},
    {op:'resetall',value:'',label:'重置全部中继设置',sub:'跟随默认 + 关闭相互中继 + 关闭不当中继'}
  ];
  var directId=window._directRelayId||'0000000000000000';
  var srvId=window._serverRelayId||'ffffffffffffffff';
  schemes.forEach(function(sc){
    var b=document.createElement('button');
    b.type='button';b.className='relay-opt small';
    b.innerHTML='<b style="color:#7df9ff">'+esc(sc.label)+'</b><br><span class="sub" style="margin:2px 0 0">'+esc(sc.sub)+'</span>';
    b.onclick=function(){
      var v=sc.value==='__direct__'?directId:(sc.value==='__server__'?srvId:sc.value);
      closeRelayPicker();
      api('/api/admin/action',{action:'batchrelay',ids:ids,value:JSON.stringify({op:sc.op,value:v})}).then(function(d){
        if(d.error){alert(d.error);return}
        alert('已更新 '+d.changed+' 台节点的中继策略');load()
      })
    };
    box.appendChild(b)
  });
  modal.classList.remove('hide')
}
function relayLabel(n,chosen){
  var directId=window._directRelayId||'0000000000000000';
  var srvId=window._serverRelayId||'ffffffffffffffff';
  if(chosen===directId)return '直连（禁用中继）';
  if(chosen===srvId)return '★ 服务器中继';
  if(!chosen)return '跟随默认';
  var peer=(window._allNodes||[]).filter(function(m){return m.id===chosen})[0];
  return peer?(peer.name+' ('+peer.ip+')'):'指定节点'
}
function openRelayPicker(n,chosen){
  var modal=$('relayModal');if(!modal)return;
  $('relayModalTitle').textContent='设置 '+n.name+' 的中继';
  var box=$('relayOptions');box.innerHTML='';
  var directId=window._directRelayId||'0000000000000000';
  var srvId=window._serverRelayId||'ffffffffffffffff';
  var opts=[
    {value:directId,label:'直连（禁用中继）'},
    {value:'',label:'跟随默认'},
    {value:srvId,label:'★ 服务器中继'}
  ];
  // 只显示与该节点确认可直连的机器：服务端心跳里的 unconnected 是客户端
  // 自己上报的未直连对端，正/反任一方向存在都说明这对节点之间无法直连。
  var blocked={};
  (n.unconnected||[]).forEach(function(id){blocked[id]=1});
  (window._allNodes||[]).forEach(function(m){
    if((m.unconnected||[]).indexOf(n.id)>=0)blocked[m.id]=1
  });
  var hidden=0;
  (window._allNodes||[]).forEach(function(m){
    if(m.id===n.id)return;
    if(blocked[m.id]){
      // 已选中的不可直连中继仍保留一项，方便直接改回跟随默认/直连
      if(m.id===chosen)opts.push({value:m.id,label:m.name+' ('+m.ip+')（当前中继 · 无法直连）'});
      else hidden++;
      return
    }
    opts.push({value:m.id,label:m.name+' ('+m.ip+')'})
  });
  $('relayModalHint').textContent='已隐藏 '+hidden+' 台与该节点无法直连的机器；下方两个开关与中继方式独立，可叠加使用。';
  // 设备级相互中继 / 不当中继：布尔开关，与上面的单选互斥项独立。
  var toggles=[
    {act:'setnodemutualrelay',on:!!n.mutualRelay,labelOn:'✓ 相互中继（已开启）',labelOff:'相互中继（已关闭）— 别处无法直连它时经延迟最小的节点中转'},
    {act:'setnorelay',on:!!n.noRelay,labelOn:'✓ 不当中继（已开启）',labelOff:'不当中继（已关闭）— 开启后本节点不给别人做中转，不影响别人为它中转'}
  ];
  toggles.forEach(function(t){
    var b=document.createElement('button');
    b.type='button';
    b.className='relay-opt small'+(t.on?' sel':'');
    b.textContent=t.labelOn||'';
    if(!t.on)b.textContent=t.labelOff;
    b.onclick=function(){
      act(t.act,n.id,t.on?'0':'1');
      // 就地更新开关外观，避免刷新弹窗打断操作
      t.on=!t.on;
      b.classList.toggle('sel',t.on);
      b.textContent=t.on?t.labelOn:t.labelOff
    };
    box.appendChild(b)
  });
  var sep=document.createElement('div');
  sep.className='sub';
  sep.style.cssText='border-top:1px solid rgba(34,211,238,.18);margin:3px 0 1px;padding-top:5px';
  sep.textContent='指定中继方式（下为单选）：';
  box.appendChild(sep);
  opts.forEach(function(o){
    var b=document.createElement('button');
    b.type='button';
    b.className='relay-opt small'+(o.value===chosen?' sel':'');
    b.textContent=o.label;
    b.onclick=function(){
      closeRelayPicker();
      if(o.value==='')act('clearrelay',n.id,'');
      else act('setrelay',n.id,o.value)
    };
    box.appendChild(b)
  });
  modal.classList.remove('hide')
}
function closeRelayPicker(){
  var modal=$('relayModal');if(modal)modal.classList.add('hide')
}
$('relayModal').addEventListener('click',function(e){
  if(e.target===this)closeRelayPicker()
});
document.addEventListener('keydown',function(e){
  if(e.key==='Escape')closeRelayPicker()
});
function btn(text,fn,cls){
  var b=document.createElement('button');
  b.className='small '+(cls||'ghost');b.textContent=text;
  b.onclick=fn;return b
}
function act(action,id,value){
  api('/api/admin/action',{action:action,id:id,value:value||''}).then(function(d){
    if(d.error){alert(d.error);return}
    load()
  })
}
boot()
// Auto refresh: node state turns offline within 30s after uninstall/disconnect.
// Never rebuild the table while the user is operating a control, otherwise an
// open relay picker or a half-finished button click is lost mid-action.
var loading=false,uiBusy=false;
function isFormControl(el){return !!(el&&/^(SELECT|INPUT|BUTTON|TEXTAREA)$/.test(el.tagName))}
document.addEventListener('mousedown',function(e){
  if(isFormControl(e.target))uiBusy=true
});
document.addEventListener('focusin',function(e){
  if(isFormControl(e.target))uiBusy=true
});
document.addEventListener('change',function(e){
  if(isFormControl(e.target))setTimeout(function(){uiBusy=false},800)
});
document.addEventListener('focusout',function(e){
  if(isFormControl(e.target))setTimeout(function(){
    uiBusy=isFormControl(document.activeElement)
  },800)
});
setInterval(function(){
  if(document.hidden||loading||uiBusy)return;
  var modal=$('relayModal');
  if(modal&&!modal.classList.contains('hide'))return;
  if(isFormControl(document.activeElement))return;
  if(!$('app')||$('app').classList.contains('hide'))return;
  loading=true;
  api('/api/admin/nodes').then(function(d){
    if(d&&d.error){show('login');loading=false;return}
    load();
    if(window._punchTab==='punch')loadPunch();
    if(window._punchTab==='segments')loadSegments();
    loading=false
  }).catch(function(){loading=false})
},5000)
</script>
</body></html>`
