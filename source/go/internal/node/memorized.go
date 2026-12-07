// 直连路径记忆：把最近一次真正双向可达的对端端点写入本地文件，
// 重启或 NAT 重绑定后优先作为候选重试。只影响候选列表，不改变转发优先级。
package node

import (
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"time"
)

const maxMemorizedPathsPerPeer = 4

type directPathsFile struct {
	Paths map[string][]string `json:"paths"`
}

func (n *Node) directPathsPath() string {
	dir := ""
	if n.Cfg != nil {
		dir = n.Cfg.DataDir
	}
	if dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "direct_paths.json")
}

// loadDirectPaths 在启动时加载历史直连端点。文件损坏时静默忽略，
// 绝不影响节点启动。
func (n *Node) loadDirectPaths() {
	if n.Cfg == nil || !n.Cfg.MemorizedPaths {
		return
	}
	b, err := os.ReadFile(n.directPathsPath())
	if err != nil {
		return
	}
	var f directPathsFile
	if json.Unmarshal(b, &f) != nil {
		return
	}
	n.memMu.Lock()
	defer n.memMu.Unlock()
	for id, eps := range f.Paths {
		for _, s := range eps {
			ap, err := netip.ParseAddrPort(s)
			if err != nil || !ap.IsValid() || ap.Port() == 0 {
				continue
			}
			n.memPaths[id] = append(n.memPaths[id], ap)
		}
		if len(n.memPaths[id]) > maxMemorizedPathsPerPeer {
			n.memPaths[id] = n.memPaths[id][:maxMemorizedPathsPerPeer]
		}
	}
}

// rememberDirect 记录一条已被 PONG/真实数据确认的双向可达端点。
// 热路径只加锁改内存，写盘由 directPathsLoop 每 30 秒统一完成。
func (n *Node) rememberDirect(id [8]byte, ap netip.AddrPort) {
	if n.Cfg == nil || !n.Cfg.MemorizedPaths || !ap.IsValid() || ap.Port() == 0 {
		return
	}
	key := hex.EncodeToString(id[:])
	n.memMu.Lock()
	defer n.memMu.Unlock()
	old := n.memPaths[key]
	out := make([]netip.AddrPort, 0, maxMemorizedPathsPerPeer)
	out = append(out, ap)
	for _, p := range old {
		if p == ap {
			continue
		}
		out = append(out, p)
		if len(out) >= maxMemorizedPathsPerPeer {
			break
		}
	}
	n.memPaths[key] = out
	n.memDirty = true
}

func (n *Node) memorizedEndpoints(id [8]byte) []netip.AddrPort {
	if n.Cfg == nil || !n.Cfg.MemorizedPaths {
		return nil
	}
	key := hex.EncodeToString(id[:])
	n.memMu.Lock()
	defer n.memMu.Unlock()
	src := n.memPaths[key]
	out := make([]netip.AddrPort, len(src))
	copy(out, src)
	return out
}

// applyMemorizedPaths 把记忆端点重新加入候选，使 punchAll 每轮都会向它们
// 发包重试。候选去重由 addCandidateLocked 负责，重复调用成本可忽略。
func (n *Node) applyMemorizedPaths(p *Peer) {
	eps := n.memorizedEndpoints(p.ID)
	if len(eps) == 0 {
		return
	}
	n.mu.Lock()
	for _, ap := range eps {
		n.addCandidateLocked(p, ap)
	}
	n.mu.Unlock()
}

func (n *Node) saveDirectPaths() {
	n.memMu.Lock()
	if !n.memDirty {
		n.memMu.Unlock()
		return
	}
	f := directPathsFile{Paths: make(map[string][]string, len(n.memPaths))}
	for id, eps := range n.memPaths {
		list := make([]string, 0, len(eps))
		for _, ap := range eps {
			list = append(list, ap.String())
		}
		f.Paths[id] = list
	}
	n.memDirty = false
	n.memMu.Unlock()
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return
	}
	path := n.directPathsPath()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path+".tmp", b, 0o600)
	_ = os.Rename(path+".tmp", path)
}

func (n *Node) directPathsLoop() {
	if n.Cfg == nil || !n.Cfg.MemorizedPaths {
		return
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-n.stop:
				n.saveDirectPaths()
				return
			case <-t.C:
				n.saveDirectPaths()
			}
		}
	}()
}
