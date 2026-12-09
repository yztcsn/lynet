package main

import (
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"lynet/internal/model"
)

// ghostPurgeIdleAfter 判定"幽灵"所需的最短离线时长。客户端心跳 10s、
// 在线超时 30s，取 5 分钟可彻底排除临时断线/重连中的真实节点。
const ghostPurgeIdleAfter = int64(300)

// ghostPurgeState 持久化在 state.json 的最新一次清除指令。
// Seq 单调递增，客户端据此去重（只处理比自己已应用版本更新的指令）。
type ghostPurgeState struct {
	Seq int64    `json:"seq"`
	IDs []string `json:"ids,omitempty"`
	At  int64    `json:"at,omitempty"`
}

// ghostCandidate 供管理页展示的疑似幽灵节点描述。
type ghostCandidate struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IP        string `json:"ip"`
	Observed  string `json:"observed"`
	IdleSec   int64  `json:"idle_sec"`
	MatchedBy string `json:"matched_by"` // name / observed / both
}

// observedHost 返回公网端点的 IP 部分（去掉端口），用于同出口判定。
func observedHost(obs string) string {
	if obs == "" {
		return ""
	}
	host, _, err := net.SplitHostPort(obs)
	if err == nil {
		return host
	}
	return strings.TrimSpace(obs)
}

// detectGhostsLocked 找出疑似幽灵节点：离线超过 ghostPurgeIdleAfter，
// 且存在同名的在线节点，或同公网出口 IP 的在线节点。
// 反复 init 产生的旧身份会同时满足"离线 + 同名/同出口"，而在线的真实节点
// （哪怕同名，如两台 DESKTOP-B7QAR30）永远不会被列入。调用方需持有 s.mu。
func (s *server) detectGhostsLocked() []ghostCandidate {
	now := time.Now().Unix()
	// 先收集在线节点的名称集合与公网出口集合。
	onlineNames := map[string]bool{}
	onlineHosts := map[string]bool{}
	for _, n := range s.st.Nodes {
		if !nodeOnline(n, now) {
			continue
		}
		if n.Name != "" {
			onlineNames[n.Name] = true
		}
		if h := observedHost(n.Observed); h != "" {
			onlineHosts[h] = true
		}
	}
	var out []ghostCandidate
	for id, n := range s.st.Nodes {
		if nodeOnline(n, now) {
			continue
		}
		idle := now - n.LastSeen
		if n.LastSeen <= 0 || idle < ghostPurgeIdleAfter {
			continue
		}
		byName := n.Name != "" && onlineNames[n.Name]
		byHost := false
		if h := observedHost(n.Observed); h != "" {
			byHost = onlineHosts[h]
		}
		if !byName && !byHost {
			continue
		}
		matched := "observed"
		if byName && byHost {
			matched = "both"
		} else if byName {
			matched = "name"
		}
		out = append(out, ghostCandidate{
			ID: id, Name: n.Name, IP: n.IP, Observed: n.Observed,
			IdleSec: idle, MatchedBy: matched,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// purgeForClient 返回应随心跳下发给客户端的清除指令。所有在线节点都会收到。
// 调用方需持有 s.mu。
func (s *server) purgeForClient() *model.PurgeInfo {
	p := s.st.GhostPurge
	if p == nil || p.Seq <= 0 {
		return nil
	}
	return &model.PurgeInfo{Seq: p.Seq, IDs: append([]string(nil), p.IDs...), At: p.At}
}

// adminPurgeGhosts 清除所有疑似幽灵：删节点、释放租约、清理中继，
// 并递增 Seq 把被删 ID 列表下发给所有在线客户端。调用方需持有 s.mu。
// 返回被清节点数与下发的 ID 列表。
func (s *server) adminPurgeGhostsLocked() (int, []string, error) {
	ghosts := s.detectGhostsLocked()
	if len(ghosts) == 0 {
		return 0, nil, nil
	}
	ids := make([]string, 0, len(ghosts))
	for _, g := range ghosts {
		ids = append(ids, g.ID)
		delete(s.st.Nodes, g.ID)
		s.releaseLease(g.ID)
		s.cleanupRelaysLocked(g.ID)
		s.lg.Printf("管理端：清除幽灵节点 %s (%s) 虚拟 IP %s，离线 %ds", g.Name, g.ID, g.IP, g.IdleSec)
	}
	// 累积历史 ID：客户端可能在某次清除后长期离线，重新上线时仍应按下发的
	// 全量列表清理本地缓存。列表随 Seq 增长，但幽灵数量有限，不会失控。
	prev := []string(nil)
	if s.st.GhostPurge != nil {
		prev = s.st.GhostPurge.IDs
	}
	merged := append([]string(nil), prev...)
	seen := map[string]bool{}
	for _, id := range merged {
		seen[id] = true
	}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			merged = append(merged, id)
		}
	}
	seq := int64(1)
	if s.st.GhostPurge != nil {
		seq = s.st.GhostPurge.Seq + 1
	}
	s.st.GhostPurge = &ghostPurgeState{Seq: seq, IDs: merged, At: time.Now().Unix()}
	return len(ghosts), ids, nil
}

// registerGhostPurgeRoutes 注册清除幽灵节点相关的管理端接口。
func (s *server) registerGhostPurgeRoutes(mux *http.ServeMux) {
	// 预览：仅列出疑似幽灵，不执行任何删除。供管理页展示确认清单。
	mux.HandleFunc("/api/admin/ghosts", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		s.mu.Lock()
		list := s.detectGhostsLocked()
		p := s.st.GhostPurge
		var seq int64
		if p != nil {
			seq = p.Seq
		}
		s.mu.Unlock()
		if list == nil {
			list = []ghostCandidate{}
		}
		writeJSON(w, map[string]any{"ghosts": list, "seq": seq})
	})

	// 执行：清除幽灵并把指令排队下发。安全级别与"一键删除离线主机"一致
	// （仅需登录态），破坏性相当。
	mux.HandleFunc("/api/admin/purge-ghosts", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		s.mu.Lock()
		removed, ids, err := s.adminPurgeGhostsLocked()
		var seq int64
		if s.st.GhostPurge != nil {
			seq = s.st.GhostPurge.Seq
		}
		s.mu.Unlock()
		if err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		if removed > 0 {
			s.save()
		}
		writeJSON(w, map[string]any{"ok": true, "removed": removed, "ids": ids, "purge_seq": seq})
	})
}
