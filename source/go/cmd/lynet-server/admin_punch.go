package main

import (
	"fmt"
	"sort"
	"time"
)

// punchLogEntry 是一次“服务端向某节点下发指向对端的定向打洞任务”的记录。
// 它只存在内存中，重启后清空；Web 管理端的「双向撮合」选项卡直接展示它。
type punchLogEntry struct {
	Time       string   `json:"time"`
	At         int64    `json:"at"`
	SelfID     string   `json:"self_id"`
	SelfName   string   `json:"self_name"`
	TargetID   string   `json:"target_id"`
	TargetName string   `json:"target_name"`
	Endpoints  []string `json:"endpoints"`
	Note       string   `json:"note"`
}

// maxPunchLog 是「双向撮合」日志在内存中保留的最大条数。
const maxPunchLog = 3000

// punchCleanupInterval 是后台定时清理周期。
const punchCleanupInterval = 5 * time.Minute

// punchDedupeTTL 是去重键的保留时长（秒），远大于一个会合时隙。
const punchDedupeTTL int64 = 600

// cleanupPunchLogsLocked 把日志裁剪到 maxPunchLog 条，并回收过期的去重键。
// 调用方须持有 s.mu。返回清理前后的日志条数，便于调用方按需打日志。
func (s *server) cleanupPunchLogsLocked(now int64) (before, after int) {
	before = len(s.punchLog)
	if before > maxPunchLog {
		s.punchLog = append([]punchLogEntry(nil), s.punchLog[before-maxPunchLog:]...)
	}
	after = len(s.punchLog)
	for k, v := range s.punchLogged {
		if v < now-punchDedupeTTL {
			delete(s.punchLogged, k)
		}
	}
	return before, after
}

// startPunchLogCleanup 启动后台定时清理。服务重启后日志本来就是空的，
// 这里主要保证长时间运行时内存里最多只留 maxPunchLog 条。
func (s *server) startPunchLogCleanup() {
	go func() {
		t := time.NewTicker(punchCleanupInterval)
		defer t.Stop()
		for range t.C {
			s.mu.Lock()
			before, after := s.cleanupPunchLogsLocked(time.Now().Unix())
			s.mu.Unlock()
			if s.lg != nil && before > after {
				s.lg.Printf("撮合日志定时清理：%d -> %d 条（上限 %d）", before, after, maxPunchLog)
			}
		}
	}()
}

// recordPunchLocked 记录一次 hint 下发。调用方须持有 s.mu。
// 同一个 (self,target,at) 只记一次，避免 10 秒心跳反复刷屏。
func (s *server) recordPunchLocked(self, target string, endpoints []string, at int64) {
	if s.punchLogged == nil {
		s.punchLogged = map[string]int64{}
	}
	key := self + "|" + target + "|" + fmt.Sprintf("%d", at)
	if s.punchLogged[key] == at {
		return
	}
	s.punchLogged[key] = at
	// 顺手清理过期去重键；后台 ticker 也会定期做同样的事。
	if len(s.punchLogged) > maxPunchLog {
		for k, v := range s.punchLogged {
			if v < at-punchDedupeTTL {
				delete(s.punchLogged, k)
			}
		}
	}

	selfName, targetName := self, target
	if n := s.st.Nodes[self]; n != nil && n.Name != "" {
		selfName = n.Name
	}
	if n := s.st.Nodes[target]; n != nil && n.Name != "" {
		targetName = n.Name
	}

	note := "已向双方下发定向打洞 hint"
	selfWants := s.wantPunch[self] != nil && s.wantPunch[self][target] > 0
	targetWants := s.wantPunch[target] != nil && s.wantPunch[target][self] > 0
	switch {
	case selfWants && targetWants:
		note = "双向均未直连，已互发 hint"
	case selfWants:
		note = "本机请求撮合，已通知双方"
	case targetWants:
		note = "对端请求撮合，已通知双方"
	}

	eps := summarizeEndpoints(endpoints, 6)
	e := punchLogEntry{
		Time:       time.Unix(at, 0).Format("15:04:05"),
		At:         at,
		SelfID:     self,
		SelfName:   selfName,
		TargetID:   target,
		TargetName: targetName,
		Endpoints:  eps,
		Note:       note,
	}
	s.punchLog = append(s.punchLog, e)
	if len(s.punchLog) > maxPunchLog {
		s.punchLog = append([]punchLogEntry(nil), s.punchLog[len(s.punchLog)-maxPunchLog:]...)
	}
	if s.lg != nil {
		s.lg.Printf("撮合：%s(%s) -> %s(%s)，at=%d，地址=%v，%s",
			selfName, self[:minLen(self, 8)], targetName, target[:minLen(target, 8)], at, eps, note)
	}
}

func minLen(s string, n int) int {
	if len(s) < n {
		return len(s)
	}
	return n
}

// summarizeEndpoints 把端口预测后的长地址列表压缩成“前 N 个 + 省略数”，
// 避免管理页日志一行塞进 33 个地址。
func summarizeEndpoints(eps []string, limit int) []string {
	if len(eps) <= limit {
		return append([]string(nil), eps...)
	}
	out := append([]string(nil), eps[:limit]...)
	return append(out, fmt.Sprintf("...(+%d)", len(eps)-limit))
}

// punchEndpointsLocked 返回服务端最近观测到的目标地址（IPv4 + IPv6）。
// 调用方须持有 s.mu。
func punchEndpointsLocked(n *nodeState, now int64) []string {
	if n == nil {
		return nil
	}
	var out []string
	if n.Observed != "" && now-n.ObservedAt < 120 {
		out = append(out, n.Observed)
	}
	if n.ObservedV6 != "" && now-n.ObservedAt < 120 {
		out = append(out, n.ObservedV6)
	}
	return out
}

type adminPunchPair struct {
	FromID     string   `json:"from_id"`
	FromName   string   `json:"from_name"`
	FromIP     string   `json:"from_ip"`
	FromOnline bool     `json:"from_online"`
	ToID       string   `json:"to_id"`
	ToName     string   `json:"to_name"`
	ToIP       string   `json:"to_ip"`
	ToOnline   bool     `json:"to_online"`
	Mutual     bool     `json:"mutual"`
	AgeSec     int64    `json:"age_sec"`
	Endpoints  []string `json:"endpoints"`
	LastHintAt int64    `json:"last_hint_at"`
}

// adminPunch 返回当前待撮合节点对与最近撮合日志。
func (s *server) adminPunch() map[string]any {
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()

	pairs := make([]adminPunchPair, 0, len(s.wantPunch))
	for from, m := range s.wantPunch {
		for to, ts := range m {
			age := now - ts
			if age > 40 {
				continue
			}
			fromNode, toNode := s.st.Nodes[from], s.st.Nodes[to]
			if fromNode == nil && toNode == nil {
				continue
			}
			p := adminPunchPair{
				FromID: from, FromName: from, ToID: to, ToName: to, AgeSec: age,
				Mutual:    s.wantPunch[to] != nil && s.wantPunch[to][from] > 0,
				Endpoints: punchEndpointsLocked(toNode, now),
			}
			if fromNode != nil {
				p.FromName = fromNode.Name
				p.FromIP = fromNode.IP
				p.FromOnline = nodeOnline(fromNode, now)
			}
			if toNode != nil {
				p.ToName = toNode.Name
				p.ToIP = toNode.IP
				p.ToOnline = nodeOnline(toNode, now)
			}
			for i := len(s.punchLog) - 1; i >= 0; i-- {
				e := s.punchLog[i]
				if (e.SelfID == from && e.TargetID == to) || (e.SelfID == to && e.TargetID == from) {
					p.LastHintAt = e.At
					break
				}
			}
			pairs = append(pairs, p)
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].Mutual != pairs[j].Mutual {
			return pairs[i].Mutual
		}
		return pairs[i].AgeSec < pairs[j].AgeSec
	})

	logs := make([]punchLogEntry, 0, minInt(len(s.punchLog), 120))
	for i := len(s.punchLog) - 1; i >= 0 && len(logs) < 120; i-- {
		logs = append(logs, s.punchLog[i])
	}
	return map[string]any{
		"ok":        true,
		"now":       now,
		"next_at":   (now/10 + 1) * 10,
		"pairs":     pairs,
		"logs":      logs,
		"log_total": len(s.punchLog),
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
